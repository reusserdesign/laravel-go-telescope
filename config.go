package telescope

import (
	"log/slog"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/web"
)

// Config is Telescope's settings, after laravel/telescope's
// config/telescope.php. Register reads them from the environment, then hands
// them to each function given to [New]:
//
//	telescope.New(func(cfg *telescope.Config) {
//		cfg.Authorize = func(r *web.Request) bool {
//			user := auth.User[models.User](r)
//			return user != nil && user.Email == "taylor@laravel.com"
//		}
//	})
type Config struct {
	// Enabled is the master switch. When off, no watcher records, and the
	// dashboard shows that Telescope is disabled. TELESCOPE_ENABLED sets it,
	// and it is on unless set.
	Enabled bool
	// Domain is the host the dashboard answers on, or "" for every host.
	// Requests to it are never recorded. TELESCOPE_DOMAIN sets it.
	Domain string
	// Path is where the dashboard lives: telescope unless TELESCOPE_PATH
	// sets it.
	Path string
	// Connection names the database connection, from
	// config.Database.Connections, that stores the entries, or "" for the
	// default database. TELESCOPE_DB_CONNECTION sets it.
	Connection string
	// Chunk is how many rows each insert and delete writes at most: 1000
	// unless set.
	Chunk int
	// Middleware runs on the dashboard and its API, after the web group and
	// Telescope's own authorization.
	Middleware []web.Middleware
	// Authorize decides who may open the dashboard outside the local
	// environment, as the viewTelescope gate does in Laravel. Without it,
	// only APP_ENV=local may.
	Authorize func(r *web.Request) bool
	// IgnoreRoutes skips registering the dashboard's routes, so the
	// application may register them itself with [Telescope.Routes].
	IgnoreRoutes bool

	// OnlyPaths, when not empty, limits the requests that are recorded to
	// those whose path matches one of these patterns, such as api/*.
	OnlyPaths []string
	// IgnorePaths are request path patterns that are never recorded. The
	// dashboard's own paths and Horizon's are always ignored.
	IgnorePaths []string
	// IgnoreCommands are console commands that are never recorded.
	IgnoreCommands []string

	// Watchers turns each watcher on or off and holds its options.
	Watchers Watchers

	// Filter decides which entries are stored. Without it, every entry is
	// stored in the local environment and, elsewhere, only exceptions,
	// failed requests and jobs, scheduled tasks, and entries with a
	// monitored tag, as the TelescopeServiceProvider that telescope:install
	// publishes does.
	Filter func(entry *Entry) bool
	// FilterBatch decides whether a whole batch, such as every entry of a
	// request, is stored.
	FilterBatch func(entries []*Entry) bool
	// Tag returns extra tags for an entry, as Telescope::tag does.
	Tag func(entry *Entry) []string
	// AfterStoring runs after each batch is stored, with its entries and
	// batch ID.
	AfterStoring func(entries []*Entry, batchID string)

	// HiddenRequestHeaders are replaced by ******** in recorded requests:
	// authorization and php-auth-pw, and outside the local environment
	// cookie, set-cookie, x-csrf-token, and x-xsrf-token too.
	HiddenRequestHeaders []string
	// HiddenRequestParameters are replaced by ******** in recorded request
	// payloads: password and password_confirmation, and outside the local
	// environment _token too.
	HiddenRequestParameters []string
	// HiddenResponseParameters are replaced by ******** in recorded JSON
	// responses.
	HiddenResponseParameters []string
	// RecordFrameworkEvents records the events Laravel dispatches itself,
	// such as queue.JobProcessed, which the event watcher skips otherwise.
	RecordFrameworkEvents bool
	// Night shows the dashboard in its dark theme, as Telescope::night does.
	Night bool
}

// Watchers are Telescope's watchers. Each watcher's TELESCOPE_*_WATCHER
// variable turns it on or off, and every watcher is on unless set.
type Watchers struct {
	Cache         CacheWatcher
	ClientRequest ClientRequestWatcher
	Command       CommandWatcher
	Event         EventWatcher
	Exception     Watcher
	Job           Watcher
	Log           LogWatcher
	Mail          Watcher
	Model         Watcher
	Query         QueryWatcher
	Request       RequestWatcher
	Schedule      Watcher
}

// Watcher is a watcher without options.
type Watcher struct {
	Enabled bool
}

// CacheWatcher records cache hits, misses, writes, and removals.
// TELESCOPE_CACHE_WATCHER turns it on or off.
type CacheWatcher struct {
	Enabled bool
	// Ignore are key patterns that aren't recorded.
	Ignore []string
}

// ClientRequestWatcher records the application's outgoing HTTP requests.
// TELESCOPE_CLIENT_REQUEST_WATCHER turns it on or off.
type ClientRequestWatcher struct {
	Enabled bool
	// IgnoreHosts are hosts whose requests aren't recorded.
	IgnoreHosts []string
}

// CommandWatcher records console commands. TELESCOPE_COMMAND_WATCHER turns
// it on or off.
type CommandWatcher struct {
	Enabled bool
	// Ignore are commands that aren't recorded.
	Ignore []string
}

// EventWatcher records dispatched events. TELESCOPE_EVENT_WATCHER turns it
// on or off.
type EventWatcher struct {
	Enabled bool
	// Ignore are event type patterns, such as events.Order*, that aren't
	// recorded.
	Ignore []string
}

// LogWatcher records log lines. TELESCOPE_LOG_WATCHER turns it on or off.
type LogWatcher struct {
	Enabled bool
	// Level is the lowest level recorded: error unless set.
	Level slog.Level
}

// QueryWatcher records database queries. TELESCOPE_QUERY_WATCHER turns it
// on or off.
type QueryWatcher struct {
	Enabled bool
	// Slow is how long a query runs before it's tagged slow: 100ms unless
	// set.
	Slow time.Duration
}

// RequestWatcher records incoming HTTP requests. TELESCOPE_REQUEST_WATCHER
// turns it on or off.
type RequestWatcher struct {
	Enabled bool
	// SizeLimit is the largest response, in kilobytes, whose body is kept:
	// 64 unless TELESCOPE_RESPONSE_SIZE_LIMIT sets it.
	SizeLimit int
	// IgnoreHTTPMethods are methods whose requests aren't recorded.
	IgnoreHTTPMethods []string
	// IgnoreStatusCodes are response statuses that aren't recorded.
	IgnoreStatusCodes []int
}

// configFromEnv reads the settings from env, with laravel/telescope's
// defaults.
func configFromEnv(env *config.Env, local bool) Config {
	headers := []string{"authorization", "php-auth-pw"}
	parameters := []string{"password", "password_confirmation"}
	if !local {
		headers = append(headers, "cookie", "set-cookie", "x-csrf-token", "x-xsrf-token")
		parameters = append(parameters, "_token")
	}
	on := func(name string) bool { return env.Bool(name, true) }

	return Config{
		Enabled:                 on("TELESCOPE_ENABLED"),
		Domain:                  env.String("TELESCOPE_DOMAIN", ""),
		Path:                    env.String("TELESCOPE_PATH", "telescope"),
		Connection:              env.String("TELESCOPE_DB_CONNECTION", ""),
		Chunk:                   1000,
		IgnorePaths:             []string{"livewire*", "nova-api*", "pulse*", "_boost*", ".well-known*"},
		HiddenRequestHeaders:    headers,
		HiddenRequestParameters: parameters,
		Watchers: Watchers{
			Cache:         CacheWatcher{Enabled: on("TELESCOPE_CACHE_WATCHER")},
			ClientRequest: ClientRequestWatcher{Enabled: on("TELESCOPE_CLIENT_REQUEST_WATCHER")},
			Command:       CommandWatcher{Enabled: on("TELESCOPE_COMMAND_WATCHER")},
			Event:         EventWatcher{Enabled: on("TELESCOPE_EVENT_WATCHER")},
			Exception:     Watcher{Enabled: on("TELESCOPE_EXCEPTION_WATCHER")},
			Job:           Watcher{Enabled: on("TELESCOPE_JOB_WATCHER")},
			Log:           LogWatcher{Enabled: on("TELESCOPE_LOG_WATCHER"), Level: slog.LevelError},
			Mail:          Watcher{Enabled: on("TELESCOPE_MAIL_WATCHER")},
			Model:         Watcher{Enabled: on("TELESCOPE_MODEL_WATCHER")},
			Query:         QueryWatcher{Enabled: on("TELESCOPE_QUERY_WATCHER"), Slow: 100 * time.Millisecond},
			Request: RequestWatcher{
				Enabled:   on("TELESCOPE_REQUEST_WATCHER"),
				SizeLimit: env.Int("TELESCOPE_RESPONSE_SIZE_LIMIT", 64),
			},
			Schedule: Watcher{Enabled: on("TELESCOPE_SCHEDULE_WATCHER")},
		},
	}
}

// enabled reports whether the watcher of entries of type t is on.
func (w *Watchers) enabled(t EntryType) bool {
	switch t {
	case TypeCache:
		return w.Cache.Enabled
	case TypeClientRequest:
		return w.ClientRequest.Enabled
	case TypeCommand:
		return w.Command.Enabled
	case TypeEvent:
		return w.Event.Enabled
	case TypeException:
		return w.Exception.Enabled
	case TypeJob:
		return w.Job.Enabled
	case TypeLog:
		return w.Log.Enabled
	case TypeMail:
		return w.Mail.Enabled
	case TypeModel:
		return w.Model.Enabled
	case TypeQuery:
		return w.Query.Enabled
	case TypeRequest:
		return w.Request.Enabled
	case TypeScheduledTask:
		return w.Schedule.Enabled
	}

	// The batch, dump, gate, notification, redis, and view watchers have
	// nothing in Laravel for Go to watch.
	return false
}

// matches reports whether value matches pattern, in which * stands for any
// run of characters, as Laravel's Str::is does.
func matches(pattern, value string) bool {
	if pattern == value {
		return true
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return false
	}
	if !strings.HasPrefix(value, parts[0]) {
		return false
	}
	value = value[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(value, part)
		if i < 0 {
			return false
		}
		value = value[i+len(part):]
	}

	return strings.HasSuffix(value, last)
}

// matchesAny reports whether value matches any of patterns.
func matchesAny(patterns []string, value string) bool {
	for _, pattern := range patterns {
		if matches(pattern, value) {
			return true
		}
	}

	return false
}
