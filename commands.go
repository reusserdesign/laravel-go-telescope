package telescope

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/schema"
	"go.laravel.com/str"
)

// commands are Telescope's console commands, which take laravel/telescope's
// names.
func commands() []laravel.Command {
	return []laravel.Command{&Install{}, &Prune{}, &Clear{}, &Pause{}, &Resume{}, &List{}}
}

// Install is telescope:install. Laravel Telescope's publishes its service
// provider, configuration, and migrations; Telescope for Go reads its
// settings from the environment and registers its migrations, so Install
// checks that the tables exist and says where the dashboard is.
type Install struct{}

func (*Install) Name() string        { return "telescope:install" }
func (*Install) Description() string { return "Install all of the Telescope resources" }

func (*Install) Run(ctx context.Context, out *console.Console) error {
	in := from(ctx)
	ctx = own(repository{connection: in.cfg.Connection}.on(ctx))
	for _, table := range []string{entriesTable, tagsTable, monitoringTable} {
		exists, err := schema.HasTable(ctx, table)
		if err != nil {
			return err
		}
		if !exists {
			out.Warn("Telescope's tables don't exist yet. Run the migrations to create them: laravel migrate")

			return nil
		}
	}
	out.Success("Telescope scaffolding installed successfully.")
	url := strings.TrimRight(config.From(ctx).App.URL, "/") + "/" + in.cfg.Path
	out.Note("Dashboard", url)
	if !in.local {
		out.Info("Outside the local environment, only the users Config.Authorize allows may open it.")
	}

	return nil
}

// Prune is telescope:prune, which deletes the entries older than --hours,
// 24 unless set. Schedule it to keep the tables small:
//
//	s.Command("telescope:prune", "--hours=48").Daily()
type Prune struct {
	hours          int
	keepExceptions bool
}

func (*Prune) Name() string { return "telescope:prune" }
func (*Prune) Description() string {
	return "Prune stale entries from the Telescope database"
}

func (c *Prune) Flags(f *flag.FlagSet) {
	f.IntVar(&c.hours, "hours", 24, "The number of hours to retain Telescope data")
	f.BoolVar(&c.keepExceptions, "keep-exceptions", false, "Retain exception data")
}

func (c *Prune) Run(ctx context.Context, out *console.Console) error {
	before := now(ctx).Add(-time.Duration(c.hours) * time.Hour)
	pruned, err := repo(ctx).prune(own(ctx), before, c.keepExceptions)
	if err != nil {
		return err
	}
	out.Info(strconv.FormatInt(pruned, 10) + " entries pruned.")

	return nil
}

// Clear is telescope:clear, which deletes every entry and monitored tag.
type Clear struct{}

func (*Clear) Name() string        { return "telescope:clear" }
func (*Clear) Description() string { return "Delete all Telescope data from storage" }

func (*Clear) Run(ctx context.Context, out *console.Console) error {
	if err := repo(ctx).clear(own(ctx)); err != nil {
		return err
	}
	out.Info("Telescope entries cleared!")

	return nil
}

// Pause is telescope:pause, which pauses recording for 30 days at most, as
// the dashboard's pause button does.
type Pause struct{}

func (*Pause) Name() string        { return "telescope:pause" }
func (*Pause) Description() string { return "Pause all Telescope watchers" }

func (*Pause) Run(ctx context.Context, out *console.Console) error {
	if !paused(own(ctx)) {
		if err := setPaused(own(ctx), true); err != nil {
			return err
		}
	}
	out.Info("Telescope watchers paused successfully.")

	return nil
}

// Resume is telescope:resume, which resumes recording.
type Resume struct{}

func (*Resume) Name() string        { return "telescope:resume" }
func (*Resume) Description() string { return "Unpause all Telescope watchers" }

func (*Resume) Run(ctx context.Context, out *console.Console) error {
	if paused(own(ctx)) {
		if err := setPaused(own(ctx), false); err != nil {
			return err
		}
	}
	out.Info("Telescope watchers resumed successfully.")

	return nil
}

// List is telescope:list, which lists the latest entries, of one type
// when given one.
type List struct {
	tag, batch, family string
	limit              int
	before             int64
	json               bool
}

func (*List) Name() string        { return "telescope:list" }
func (*List) Description() string { return "List Telescope entries" }

func (*List) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "type", Description: "Entry type (omit or pass an invalid type to list the valid ones)"}}
}

func (c *List) Flags(f *flag.FlagSet) {
	f.StringVar(&c.tag, "tag", "", "Filter by tag")
	f.StringVar(&c.batch, "batch", "", "Filter by batch ID")
	f.StringVar(&c.family, "family", "", "Filter by family hash")
	f.IntVar(&c.limit, "limit", 20, "Max entries to show")
	f.Int64Var(&c.before, "before", 0, "Pagination cursor (sequence ID)")
	f.BoolVar(&c.json, "json", false, "Output entries as JSON")
}

func (c *List) Run(ctx context.Context, out *console.Console) error {
	var t EntryType
	if len(out.Args) > 0 {
		t = EntryType(out.Args[0])
		if !slices.Contains(EntryTypes(), t) {
			names := make([]string, 0, len(EntryTypes()))
			for _, valid := range EntryTypes() {
				names = append(names, string(valid))
			}

			return fmt.Errorf("invalid entry type %q: use one of %s", t, strings.Join(names, ", "))
		}
	}
	if c.limit < 1 {
		return errors.New("the --limit option must be a positive integer")
	}
	entries, err := repo(ctx).get(own(ctx), Query{Type: t, Tag: c.tag, BatchID: c.batch, FamilyHash: c.family, Before: c.before, Limit: c.limit})
	if err != nil {
		return err
	}
	if c.json {
		data, err := json.Marshal(entries, jsontext.WithIndent("    "))
		if err != nil {
			return err
		}
		out.Line(string(data))

		return nil
	}
	if len(entries) == 0 {
		out.Warn("No entries found.")

		return nil
	}
	rows := make([][]string, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, []string{entry.ID[:min(8, len(entry.ID))], string(entry.Type), summary(entry), entry.CreatedAt})
	}
	out.Table([]string{"UUID", "Type", "Summary", "Created"}, rows)
	next := "No more entries"
	if len(entries) >= c.limit && entries[len(entries)-1].Sequence != nil {
		next = fmt.Sprintf("Use --before=%d for next page", *entries[len(entries)-1].Sequence)
	}
	out.Info(fmt.Sprintf("Showing %d %s - %s", len(entries), str.Plural("entry", len(entries)), next))

	return nil
}

// summary describes an entry in a line.
func summary(entry StoredEntry) string {
	c := entry.Content
	text := func(key string) string {
		if v, ok := c[key]; ok && v != nil {
			return fmt.Sprint(v)
		}

		return ""
	}
	var line string
	switch entry.Type {
	case TypeRequest:
		line = text("method") + " " + text("uri") + " " + text("response_status")
	case TypeClientRequest:
		line = text("method") + " " + text("uri") + " " + text("response_status")
	case TypeQuery:
		line = text("sql") + " (" + text("time") + "ms)"
	case TypeException:
		line = text("class") + ": " + text("message")
	case TypeLog:
		line = text("level") + ": " + text("message")
	case TypeCommand:
		line = text("command") + " (exit " + text("exit_code") + ")"
	case TypeScheduledTask:
		line = text("command") + " " + text("expression")
	case TypeJob:
		line = text("name") + " " + text("status")
	case TypeCache:
		line = text("type") + " " + text("key")
	case TypeEvent:
		line = text("name")
	case TypeMail:
		line = text("subject")
	case TypeModel:
		line = text("action") + " " + text("model")
	}

	return str.Limit(strings.TrimSpace(line), 60)
}
