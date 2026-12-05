package telescope

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/schedule"
)

// unrecordedCommands are the commands whose work laravel/telescope never
// records.
var unrecordedCommands = []string{
	"migrate:rollback", "migrate:fresh", "migrate:reset", "migrate:install",
	"package:discover", "queue:listen", "queue:work",
	"horizon", "horizon:work", "horizon:supervisor",
	"telescope:list", "telescope:show",
}

// unwatchedCommands are the commands the command watcher skips.
var unwatchedCommands = []string{"schedule:run", "schedule:finish", "package:discover"}

// finishCommand records the command that finished, and stores its batch.
// Laravel logs "command finished" when each command but a long-running one,
// such as serve or queue:work, ends.
func (in *instance) finishCommand(ctx context.Context, l line, at time.Time) {
	name := workOf(ctx).command
	if name == "" {
		return
	}
	key := "command:" + name
	if slices.Contains(unrecordedCommands, name) || slices.Contains(in.cfg.IgnoreCommands, name) {
		in.take(key)
		return
	}
	watcher := in.cfg.Watchers.Command
	if watcher.Enabled && !slices.Contains(unwatchedCommands, name) && !slices.Contains(watcher.Ignore, name) {
		arguments, options := commandLine(name, os.Args)
		in.record(ctx, newEntry(TypeCommand, map[string]any{
			"command":   name,
			"exit_code": int(l.float("exit_code")),
			"arguments": arguments,
			"options":   options,
		}, at))
	}
	in.store(ctx, in.take(key))
}

// commandLine reads the arguments and options given to the command name
// from args, the process's command line, when it ran name.
func commandLine(name string, args []string) (map[string]any, map[string]any) {
	arguments, options := map[string]any{"command": name}, map[string]any{}
	at := slices.Index(args, name)
	if at < 0 {
		return arguments, options
	}
	position := 0
	for _, arg := range args[at+1:] {
		if option, ok := strings.CutPrefix(arg, "-"); ok {
			option = strings.TrimPrefix(option, "-")
			key, value, given := strings.Cut(option, "=")
			if given {
				options[key] = value
			} else {
				options[key] = true
			}
			continue
		}
		arguments[fmt.Sprint(position)] = arg
		position++
	}

	return arguments, options
}

// observeEvent is a listener of every event the application dispatches. It
// records jobs from the worker's events, scheduled tasks from the
// scheduler's, model changes from the model events, and the application's
// own events. It never fails the dispatch.
func (in *instance) observeEvent(ctx context.Context, event any) error {
	if event == nil || isOwn(ctx) {
		return nil
	}
	defer func() { _ = recover() }()
	at := now(ctx)
	w := &in.cfg.Watchers

	switch e := event.(type) {
	case queue.JobFailed:
		if w.Job.Enabled {
			in.jobFailed(ctx, e, at)
		}
		return nil
	case queue.JobProcessed:
		in.jobProcessed(ctx, e, at)
		return nil
	case schedule.TaskFinished:
		in.taskFinished(ctx, e, at)
		return nil
	case schedule.TaskSkipped:
		in.take("task:" + e.Task.Name)
		return nil
	}

	if entry, ok := modelEntry(event, at); ok {
		if w.Model.Enabled {
			in.record(ctx, entry)
		}
		return nil
	}
	if w.Event.Enabled {
		if entry := in.eventEntry(event, at); entry != nil {
			in.record(ctx, entry)
		}
	}

	return nil
}

func (in *instance) jobFailed(ctx context.Context, e queue.JobFailed, at time.Time) {
	b := in.batchFor(ctx)
	b.mu.Lock()
	if b.failedJobs == nil {
		b.failedJobs = map[string]bool{}
	}
	b.failedJobs[string(e.Job.ID)] = true
	b.mu.Unlock()
	message := ""
	if e.Err != nil {
		message = e.Err.Error()
	}
	entry := jobEntry(e.Job, "failed", at)
	entry.Content["exception"] = map[string]any{
		"message":      message,
		"trace":        []any{},
		"line":         0,
		"line_preview": map[string]any{},
	}
	entry.AddTags("failed")
	b.noteUser(ctx)
	b.add(entry)
}

func (in *instance) jobProcessed(ctx context.Context, e queue.JobProcessed, at time.Time) {
	if in.cfg.Watchers.Job.Enabled {
		b := in.batchFor(ctx)
		b.mu.Lock()
		failed := b.failedJobs[string(e.Job.ID)]
		b.mu.Unlock()
		if !failed {
			status := "processed"
			switch e.Outcome {
			case queue.Failed:
				status = "failed"
			case queue.Released, queue.Retrying:
				status = "pending"
			}
			entry := jobEntry(e.Job, status, at)
			if status == "failed" {
				entry.AddTags("failed")
			}
			b.noteUser(ctx)
			b.add(entry)
		}
	}
	in.store(ctx, in.take("job:"+string(e.Job.ID)))
}

func jobEntry(job queue.JobInfo, status string, at time.Time) *Entry {
	return newEntry(TypeJob, map[string]any{
		"status":     status,
		"connection": job.Connection,
		"queue":      job.Queue,
		"name":       job.Name,
		"tries":      job.Attempt,
		"timeout":    nil,
		"data":       map[string]any{},
	}, at)
}

func (in *instance) taskFinished(ctx context.Context, e schedule.TaskFinished, at time.Time) {
	task := e.Result.Task
	if in.cfg.Watchers.Schedule.Enabled {
		command := task.CommandLine("")
		description := ""
		if task.Name != command {
			description = task.Name
		}
		output := ""
		if e.Result.Output != "" {
			if data, err := os.ReadFile(e.Result.Output); err == nil {
				output = strings.TrimSpace(string(data))
			}
		}
		in.record(ctx, newEntry(TypeScheduledTask, map[string]any{
			"command":     command,
			"description": description,
			"expression":  task.Expression,
			"timezone":    "UTC",
			"user":        nil,
			"output":      output,
		}, at))
	}
	in.store(ctx, in.take("task:"+task.Name))
}

// modelEntry records the model event e, which model.Create, model.Update,
// and model.Delete dispatch, as laravel/telescope's model watcher records
// Eloquent's events.
func modelEntry(e any, at time.Time) (*Entry, bool) {
	t := reflect.TypeOf(e)
	if t.Kind() != reflect.Struct || t.PkgPath() != "go.laravel.com/model" {
		return nil, false
	}
	name, _, _ := strings.Cut(t.Name(), "[")
	action := map[string]string{"Created": "created", "Updated": "updated", "Deleted": "deleted"}[name]
	if action == "" {
		return nil, false
	}
	v := reflect.ValueOf(e)
	m := v.FieldByName("Model")
	if !m.IsValid() {
		return nil, false
	}
	formatted := formatModel(m)
	content := map[string]any{"action": action, "model": formatted}
	if updated := v.FieldByName("Changes"); updated.IsValid() {
		if changes, ok := updated.Interface().([]model.Change); ok && len(changes) > 0 {
			shown := map[string]any{}
			for _, change := range changes {
				shown[change.Column] = change.New
			}
			content["changes"] = shown
		}
	}
	entry := newEntry(TypeModel, content, at)
	entry.AddTags(formatted)

	return entry, true
}

// formatModel names a model by its type and key, such as models.User:1, as
// laravel/telescope's FormatModel does.
func formatModel(m reflect.Value) string {
	for m.Kind() == reflect.Pointer {
		if m.IsNil() {
			return m.Type().Elem().String()
		}
		m = m.Elem()
	}
	name := m.Type().String()
	if m.Kind() != reflect.Struct {
		return name
	}
	field, err := model.KeyField(m.Type())
	if err != nil {
		return name
	}

	return fmt.Sprintf("%s:%v", name, m.FieldByIndex(field.Index).Interface())
}

// eventEntry records an event the application dispatched, unless it's one
// of Laravel's own or one the watcher ignores.
func (in *instance) eventEntry(e any, at time.Time) *Entry {
	t := reflect.TypeOf(e)
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	name := base.String()
	if matchesAny(in.cfg.Watchers.Event.Ignore, name) {
		return nil
	}
	if !in.cfg.RecordFrameworkEvents && (strings.HasPrefix(base.PkgPath(), "go.laravel.com") || base.PkgPath() == reflect.TypeFor[instance]().PkgPath()) {
		return nil
	}
	var payload any
	if data, err := json.Marshal(e); err == nil {
		var decoded any
		if json.Unmarshal(data, &decoded) == nil {
			if m, ok := decoded.(map[string]any); !ok || len(m) > 0 {
				payload = decoded
			}
		}
	}
	_, broadcast := e.(interface{ BroadcastOn() []string })
	entry := newEntry(TypeEvent, map[string]any{
		"name":      name,
		"payload":   payload,
		"listeners": []any{},
		"broadcast": broadcast,
	}, at)
	if tagged, ok := e.(interface{ Tags() []string }); ok {
		entry.AddTags(tagged.Tags()...)
	}

	return entry
}
