package telescope

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"go.laravel.com/config"
)

// newInstance returns Telescope's state for an application in env, without
// the application, whose entries stay in its loose batch.
func newInstance(env map[string]string) *instance {
	in := &instance{cfg: configFromEnv(config.NewEnv(env), true), local: true}
	in.recorder.pending = map[string]*batch{}

	return in
}

// recorded returns the entries the instance recorded outside any work.
func recorded(in *instance) []*Entry {
	if in.recorder.loose == nil {
		return nil
	}

	return in.recorder.loose.entries
}

// levelHandler is the application's handler: it keeps the records at or
// above its level.
type levelHandler struct {
	level   slog.Level
	handled *[]slog.Record
}

func (h levelHandler) Enabled(_ context.Context, level slog.Level) bool { return level >= h.level }
func (h levelHandler) Handle(_ context.Context, r slog.Record) error {
	*h.handled = append(*h.handled, r)
	return nil
}
func (h levelHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h levelHandler) WithGroup(string) slog.Handler      { return h }

func newLogger(in *instance, level slog.Level) (*slog.Logger, *[]slog.Record) {
	var handled []slog.Record

	return slog.New(&logHandler{next: levelHandler{level: level, handled: &handled}, in: in}), &handled
}

func TestTheLogHandlerSeesDebugLinesButPassesOnOnlyWhatTheApplicationWants(t *testing.T) {
	in := newInstance(nil)
	logger, handled := newLogger(in, slog.LevelInfo)
	ctx := context.Background()

	if !logger.Enabled(ctx, slog.LevelDebug) {
		t.Fatal("the handler doesn't ask for debug lines")
	}
	if logger.Enabled(own(ctx), slog.LevelDebug) {
		t.Fatal("the handler asks for debug lines of Telescope's own work")
	}
	logger.DebugContext(ctx, "query", "sql", "select * from users where id = ?", "duration_ms", 150.5, "dialect", "sqlite")
	logger.DebugContext(own(ctx), "query", "sql", "insert into telescope_entries", "duration_ms", 1.0, "dialect", "sqlite")

	if len(*handled) != 0 {
		t.Errorf("the application's handler got %d debug lines", len(*handled))
	}
	entries := recorded(in)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want the application's query", len(entries))
	}
	query := entries[0]
	if query.Type != TypeQuery || query.Content["sql"] != "select * from users where id = ?" || query.Content["time"] != "150.50" {
		t.Errorf("query = %v", query.Content)
	}
	if query.Content["slow"] != true || len(query.Tags) != 1 || query.Tags[0] != "slow" {
		t.Errorf("the 150ms query isn't slow: %v %v", query.Content["slow"], query.Tags)
	}
	if query.Content["driver"] != "sqlite" || query.FamilyHash == "" {
		t.Errorf("driver = %v, family = %q", query.Content["driver"], query.FamilyHash)
	}
}

func TestTheQueryListenerReplacesTheQueryLines(t *testing.T) {
	in := newInstance(nil)
	in.listening.Store(true)
	logger, _ := newLogger(in, slog.LevelInfo)

	logger.Debug("query", "sql", "select 1", "duration_ms", 1.0)

	if len(recorded(in)) != 0 {
		t.Fatal("a query line was recorded while the listener records queries")
	}
}

func TestLogLinesAtTheWatchersLevelAreRecorded(t *testing.T) {
	in := newInstance(nil)
	logger, handled := newLogger(in, slog.LevelDebug)

	logger.Info("Order placed.", "order", 1042)
	logger.With("tenant", "acme").WithGroup("payment").Error("The card was declined.", "code", "card_declined")
	logger.Warn("The mail provider is slow.")

	if len(*handled) != 3 {
		t.Errorf("the application's handler got %d lines, want 3", len(*handled))
	}
	entries := recorded(in)
	if len(entries) != 1 {
		t.Fatalf("got %d log entries, want the error", len(entries))
	}
	c := entries[0].Content
	context, _ := c["context"].(map[string]any)
	if c["level"] != "error" || c["message"] != "The card was declined." || context["tenant"] != "acme" || context["payment.code"] != "card_declined" {
		t.Errorf("log = %v", c)
	}

	in = newInstance(nil)
	in.cfg.Watchers.Log.Level = slog.LevelInfo
	logger, _ = newLogger(in, slog.LevelDebug)
	logger.Info("Order placed.", "order", 1042)
	logger.Warn("The mail provider is slow.")
	if entries := recorded(in); len(entries) != 2 || entries[1].Content["level"] != "warning" {
		t.Errorf("got %d entries at info", len(entries))
	}
}

func TestAReportedErrorIsAnExceptionNotALogLine(t *testing.T) {
	in := newInstance(nil)
	logger, _ := newLogger(in, slog.LevelDebug)

	stack := "goroutine 34 [running]:\nmain.handler()\n\t/srv/app/handlers/reports.go:27 +0x1d\nnet/http.HandlerFunc.ServeHTTP()\n\t/usr/local/go/src/net/http/server.go:2294 +0x29\n"
	logger.Error("panic: index out of range", "method", "GET", "path", "/reports", "location", "/srv/app/handlers/reports.go:27", "type", "*web.PanicError", "stack", stack)

	entries := recorded(in)
	if len(entries) != 1 || entries[0].Type != TypeException {
		t.Fatalf("entries = %v", entries)
	}
	c := entries[0].Content
	if c["file"] != "/srv/app/handlers/reports.go" || c["line"] != 27 || c["class"] != "*web.PanicError" {
		t.Errorf("exception = %v", c)
	}
	if trace := c["trace"].([]map[string]any); len(trace) != 2 || trace[0]["line"] != 27 {
		t.Errorf("trace = %v", trace)
	}
	if context := c["context"].(map[string]any); context["path"] != "/reports" || context["stack"] != nil {
		t.Errorf("context = %v", context)
	}
	if !entries[0].IsReportableException() {
		t.Error("the exception isn't reportable")
	}
}

func TestCacheLinesSkipTheIgnoredKeys(t *testing.T) {
	in := newInstance(nil)
	in.cfg.Watchers.Cache.Ignore = []string{"sessions:*"}
	logger, _ := newLogger(in, slog.LevelInfo)

	logger.Debug("cache hit", "store", "memory", "key", "users.1")
	logger.Debug("cache written", "store", "memory", "key", "telescope:pause-recording")
	logger.Debug("cache missed", "store", "memory", "key", "sessions:abc")
	logger.Debug("cache forgotten", "store", "memory", "key", "users.1")
	logger.Debug("cache flushed", "store", "memory")

	entries := recorded(in)
	if len(entries) != 2 || entries[0].Content["type"] != "hit" || entries[1].Content["type"] != "forget" {
		t.Fatalf("entries = %v", entries)
	}
}

func TestFrameworkLinesArentLogEntries(t *testing.T) {
	in := newInstance(nil)
	in.cfg.Watchers.Log.Level = slog.LevelDebug
	logger, _ := newLogger(in, slog.LevelInfo)

	logger.Info("GET /users/7 200", "status", 200, "duration_ms", 1.5)
	logger.Debug("GET https://api.example.com/rates?key=REDACTED 503", "status", 503, "duration_ms", 12.25)
	logger.Debug("POST https://api.example.com/charges failed", "error", errors.New("timeout"), "duration_ms", 5000.0)

	entries := recorded(in)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want the two client requests", len(entries))
	}
	if entries[0].Content["response_status"] != 503 || entries[0].Content["duration"] != 12.0 {
		t.Errorf("client request = %v", entries[0].Content)
	}
	if entries[1].Content["error"] != "timeout" || entries[1].Content["response_status"] != nil {
		t.Errorf("failed client request = %v", entries[1].Content)
	}
}

func TestTheWatchersCanBeTurnedOffFromTheEnvironment(t *testing.T) {
	in := newInstance(map[string]string{"TELESCOPE_QUERY_WATCHER": "false", "TELESCOPE_CACHE_WATCHER": "0", "TELESCOPE_LOG_WATCHER": "off"})
	logger, _ := newLogger(in, slog.LevelInfo)

	logger.Debug("query", "sql", "select 1", "duration_ms", 1.0)
	logger.Debug("cache hit", "store", "memory", "key", "users.1")
	logger.Error("boom")

	if entries := recorded(in); len(entries) != 0 {
		t.Fatalf("entries = %v", entries)
	}
}

func TestEnvironmentSettings(t *testing.T) {
	cfg := configFromEnv(config.NewEnv(map[string]string{
		"TELESCOPE_PATH":                "debug",
		"TELESCOPE_DOMAIN":              "telescope.example.com",
		"TELESCOPE_DB_CONNECTION":       "telescope",
		"TELESCOPE_RESPONSE_SIZE_LIMIT": "128",
	}), false)

	if cfg.Path != "debug" || cfg.Domain != "telescope.example.com" || cfg.Connection != "telescope" || cfg.Watchers.Request.SizeLimit != 128 {
		t.Errorf("cfg = %+v", cfg)
	}
	if !cfg.Enabled || cfg.Watchers.Query.Slow != 100*time.Millisecond || cfg.Watchers.Log.Level != slog.LevelError {
		t.Errorf("defaults = %+v", cfg)
	}
	if len(cfg.HiddenRequestHeaders) != 6 || len(cfg.HiddenRequestParameters) != 3 {
		t.Errorf("outside the local environment, cookies and tokens aren't hidden: %v %v", cfg.HiddenRequestHeaders, cfg.HiddenRequestParameters)
	}
}

func TestMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, value string
		want           bool
	}{
		{"api/*", "api/users", true},
		{"api/*", "web/api/users", false},
		{"livewire*", "livewire/update", true},
		{"*.json", "data/x.json", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXcYb", false},
		{"a*a", "a", false},
		{"exact", "exact", true},
		{"exact", "exactly", false},
	} {
		if got := matches(c.pattern, c.value); got != c.want {
			t.Errorf("matches(%q, %q) = %v, want %v", c.pattern, c.value, got, c.want)
		}
	}
}

func TestCommandLine(t *testing.T) {
	arguments, options := commandLine("orders:export", []string{"/bin/app", "orders:export", "march", "--format=csv", "-v", "--force"})

	if arguments["command"] != "orders:export" || arguments["0"] != "march" {
		t.Errorf("arguments = %v", arguments)
	}
	if options["format"] != "csv" || options["force"] != true || options["v"] != true {
		t.Errorf("options = %v", options)
	}

	arguments, options = commandLine("orders:export", []string{"/tmp/telescope.test"})
	if len(arguments) != 1 || len(options) != 0 {
		t.Errorf("without the command on the line: %v %v", arguments, options)
	}
}

func TestAddresses(t *testing.T) {
	got := addresses(`"Taylor Otwell" <taylor@example.com>, abigail@example.com`)
	if got["taylor@example.com"] != "Taylor Otwell" || got["abigail@example.com"] != nil || len(got) != 2 {
		t.Errorf("addresses = %v", got)
	}
}
