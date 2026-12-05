package telescope

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/cache"
	"go.laravel.com/date"
	"go.laravel.com/str"
	"go.laravel.com/web"
)

// pauseKey is the cache key that pauses recording, as in laravel/telescope.
const pauseKey = "telescope:pause-recording"

// idleAfter is how long a batch whose work never said it finished, such as
// a job that a long-running command ran without a worker, waits before the
// telescope:store tick stores it.
const idleAfter = 30 * time.Second

// batch is what one request, command, job, or scheduled task recorded,
// which Telescope stores together under one batch ID, as laravel/telescope
// stores the entries of each request when it terminates.
type batch struct {
	mu      sync.Mutex
	entries []*Entry
	userID  string
	user    map[string]any
	touched time.Time
	stored  bool
	// mails are the batch's mail entries by email ID, which several log
	// lines fill in.
	mails map[string]*Entry
	// failedJobs are the jobs whose failure the batch recorded.
	failedJobs map[string]bool
}

func (b *batch) add(e *Entry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = append(b.entries, e)
	b.touched = time.Now()
}

func (b *batch) isStored() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.stored
}

// noteUser keeps the ID of the user ctx is logged in as, the first time
// the batch sees one.
func (b *batch) noteUser(ctx context.Context) {
	b.mu.Lock()
	known := b.userID != ""
	b.mu.Unlock()
	if known {
		return
	}
	// A guard may query for the user: those lines are Telescope's own.
	id := auth.ID(own(ctx))
	if id == "" {
		return
	}
	b.mu.Lock()
	if b.userID == "" {
		b.userID = id
	}
	b.mu.Unlock()
}

// setUser sets the user the batch shows, from User.
func (b *batch) setUser(user map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.user = user
	if id, ok := user["id"].(string); ok {
		b.userID = id
	}
}

// recorder holds the batches that are being recorded.
type recorder struct {
	mu sync.Mutex
	// pending are the batches of commands, jobs, and scheduled tasks, by
	// the work they're for.
	pending map[string]*batch
	// loose is what was recorded outside any request, command, job, or
	// task, such as by a tick, which the telescope:store tick stores.
	loose *batch
}

type batchKey struct{}

type ownKey struct{}

// withBatch returns ctx carrying b, the batch of the request ctx serves.
func withBatch(ctx context.Context, b *batch) context.Context {
	return context.WithValue(ctx, batchKey{}, b)
}

// own returns ctx marked as Telescope's own work, such as storing entries
// or serving the dashboard, which isn't recorded.
func own(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownKey{}, true)
}

func isOwn(ctx context.Context) bool {
	marked, _ := ctx.Value(ownKey{}).(bool)

	return marked
}

// work is what ctx runs for, from the attributes Laravel adds to its log
// lines.
type work struct {
	requestID, command, task, job, jobID, tick string
}

// key identifies the batch of the work. A scheduled task's lines and a
// command's are its own, even when they run a job on the sync connection,
// which ends without an event.
func (w work) key() string {
	switch {
	case w.task != "":
		return "task:" + w.task
	case w.command != "":
		return "command:" + w.command
	case w.jobID != "":
		return "job:" + w.jobID
	}

	return ""
}

// workOf reads the work ctx runs for. Laravel keeps it in the context for
// its log lines, so workOf asks web.LogHandler, which adds it to each
// line, without a span, so no span event is added.
func workOf(ctx context.Context) work {
	c := &capture{values: map[string]string{}}
	record := slog.NewRecord(time.Time{}, slog.LevelDebug, "", 0)
	_ = web.LogHandler(c).Handle(trace.ContextWithSpanContext(ctx, trace.SpanContext{}), record)
	v := c.values

	return work{requestID: v["request_id"], command: v["command"], task: v["task"], job: v["job"], jobID: v["job_id"], tick: v["tick"]}
}

// capture is a handler that keeps the first value of each attribute of
// the record it handles.
type capture struct{ values map[string]string }

func (*capture) Enabled(context.Context, slog.Level) bool { return true }

func (c *capture) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if _, seen := c.values[a.Key]; !seen {
			c.values[a.Key] = a.Value.String()
		}

		return true
	})

	return nil
}

func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

// batchFor returns the batch of the work ctx runs for.
func (in *instance) batchFor(ctx context.Context) *batch {
	if b, ok := ctx.Value(batchKey{}).(*batch); ok && !b.isStored() {
		return b
	}
	key := workOf(ctx).key()
	r := &in.recorder
	r.mu.Lock()
	defer r.mu.Unlock()
	if key == "" {
		if r.loose == nil {
			r.loose = &batch{touched: time.Now()}
		}

		return r.loose
	}
	b := r.pending[key]
	if b == nil {
		b = &batch{touched: time.Now()}
		r.pending[key] = b
	}

	return b
}

// record adds e to the batch of the work ctx runs for.
func (in *instance) record(ctx context.Context, e *Entry) {
	b := in.batchFor(ctx)
	b.noteUser(ctx)
	b.add(e)
}

// take removes the batch of work from those being recorded.
func (in *instance) take(key string) *batch {
	r := &in.recorder
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.pending[key]
	delete(r.pending, key)

	return b
}

// storeIdle is the telescope:store tick. It stores what was recorded
// outside any work, and the batches of work that has been idle for a
// while, and everything when the process shuts down.
func (in *instance) storeIdle(ctx context.Context) error {
	r := &in.recorder
	var ready []*batch
	r.mu.Lock()
	if r.loose != nil {
		ready = append(ready, r.loose)
		r.loose = nil
	}
	shuttingDown := ctx.Err() != nil
	for key, b := range r.pending {
		b.mu.Lock()
		idle := time.Since(b.touched) > idleAfter
		b.mu.Unlock()
		if idle || shuttingDown {
			ready = append(ready, b)
			delete(r.pending, key)
		}
	}
	r.mu.Unlock()

	for _, b := range ready {
		in.store(ctx, b)
	}

	return nil
}

// store stores the entries of b that pass the filters, under one batch ID,
// unless recording is paused. A failure is reported once.
func (in *instance) store(ctx context.Context, b *batch) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.stored {
		b.mu.Unlock()
		return
	}
	b.stored = true
	entries, userID, user := slices.Clone(b.entries), b.userID, b.user
	b.mu.Unlock()
	if len(entries) == 0 {
		return
	}

	ctx = own(context.WithoutCancel(ctx))
	if paused(ctx) {
		return
	}
	monitored, err := monitoring(ctx, in.cfg.Connection)
	if err != nil {
		in.report(ctx, err)
		return
	}
	if user == nil && userID != "" {
		user = map[string]any{"id": userID, "name": nil, "email": nil}
	}

	filter := in.cfg.Filter
	if filter == nil {
		filter = in.defaultFilter
	}
	kept := make([]*Entry, 0, len(entries))
	for _, e := range entries {
		if user != nil {
			e.Content["user"] = user
			e.AddTags("Auth:" + userID)
		}
		if in.cfg.Tag != nil {
			e.AddTags(in.cfg.Tag(e)...)
		}
		e.monitored = slices.ContainsFunc(e.Tags, func(tag string) bool { return slices.Contains(monitored, tag) })
		if filter(e) {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 || in.cfg.FilterBatch != nil && !in.cfg.FilterBatch(kept) {
		return
	}

	batchID := str.UUID7()
	for _, e := range kept {
		e.BatchID = batchID
		if e.Type == TypeJob {
			// The dashboard shows the batch of the job's run beside it.
			e.Content["updated_batch_id"] = batchID
		}
	}
	if err := (repository{connection: in.cfg.Connection, chunk: in.cfg.Chunk}).store(ctx, kept); err != nil {
		in.report(ctx, err)
		return
	}
	if in.cfg.AfterStoring != nil {
		in.cfg.AfterStoring(kept, batchID)
	}
}

// defaultFilter keeps every entry in the local environment, and elsewhere
// only those the TelescopeServiceProvider stub keeps.
func (in *instance) defaultFilter(e *Entry) bool {
	return in.local ||
		e.IsReportableException() ||
		e.IsFailedRequest() ||
		e.IsFailedJob() ||
		e.IsScheduledTask() ||
		e.HasMonitoredTag()
}

// report reports a failure to store entries, the first time.
func (in *instance) report(ctx context.Context, err error) {
	in.reported.Do(func() {
		laravel.Report(ctx, err)
	})
}

// paused reports whether recording is paused from the dashboard or with
// telescope:pause.
func paused(ctx context.Context) bool {
	stopped, _, err := cache.Get[bool](ctx, pauseKey)

	return err == nil && stopped
}

// now returns the application's time, which a test may have moved, or the
// clock's for a context without the application.
func now(ctx context.Context) (at time.Time) {
	defer func() {
		if recover() != nil {
			at = time.Now().UTC()
		}
	}()

	return date.Now(ctx).UTC()
}
