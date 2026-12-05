// Package telescope is a debug assistant for Laravel for Go applications,
// after Laravel Telescope. It records the requests coming into the
// application, its console commands, scheduled tasks, queued jobs,
// exceptions, log lines, database queries, model changes, events, emails,
// cache operations, and outgoing HTTP requests, groups what happened during
// each request, command, job, or task into a batch, and shows all of it in
// Telescope's dashboard at /telescope.
//
// Install it in bootstrap/app.go, then run "laravel migrate":
//
//	Packages: []laravel.Package{telescope.New()},
//
// Outside the local environment, only the users Config.Authorize allows may
// open the dashboard.
package telescope

import (
	"cmp"
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/reusserdesign/laravel-go-telescope/migrations"
)

// Telescope is the package. Install it with laravel.Options.Packages.
type Telescope struct {
	configure []func(cfg *Config)

	// mu guards routes, the route settings of the latest Register, which
	// Routes reads.
	mu     sync.Mutex
	routes routeSettings
}

// routeSettings are where the dashboard's routes go.
type routeSettings struct {
	path, domain string
	middleware   []web.Middleware
}

// New returns the package. Each configure function changes the settings
// read from the environment.
func New(configure ...func(cfg *Config)) *Telescope {
	return &Telescope{configure: configure}
}

// instance is Telescope in one application. Register makes one for each
// application, and registers it as a service, so applications in one
// process, such as parallel tests, don't share their state.
type instance struct {
	cfg   Config
	local bool

	recorder recorder

	// listening is set once QueryListener sees a query, from then on the
	// only source of query entries, since it names each query's connection.
	listening atomic.Bool

	// reported keeps a storage failure from being reported on every
	// request, such as before the migrations have run.
	reported sync.Once
}

// from returns the instance of the application that ctx carries.
func from(ctx context.Context) *instance {
	return laravel.ServicesOf[*instance](ctx)
}

// Register installs the package in an application. Its routes, under
// Config.Path in the web group, are laravel/telescope's: the dashboard, named
// telescope, and its JSON API under telescope-api.
func (t *Telescope) Register(app *laravel.Registrar) error {
	local := app.Config().App.Env == config.Local
	cfg := configFromEnv(app.Env(), local)
	for _, change := range t.configure {
		change(&cfg)
	}
	cfg.Path = strings.Trim(cmp.Or(cfg.Path, "telescope"), "/")
	cfg.Chunk = cmp.Or(cfg.Chunk, 1000)

	in := &instance{cfg: cfg, local: local}
	in.recorder.pending = map[string]*batch{}

	app.Services(in)
	app.Migrations(migrations.On(cfg.Connection)...)
	app.Commands(commands()...)

	t.mu.Lock()
	t.routes = routeSettings{path: cfg.Path, domain: cfg.Domain, middleware: cfg.Middleware}
	t.mu.Unlock()

	if !cfg.Enabled {
		return nil
	}
	if !cfg.IgnoreRoutes {
		app.Web(func(route *routing.Router, _ *config.Config) {
			t.Routes(route)
		})
	}

	app.Middleware(func(m *laravel.Middleware) {
		m.Global.Prepend(watchRequests{})
	})
	app.LogHandler(func(next slog.Handler) slog.Handler {
		return &logHandler{next: next, in: in}
	})
	app.Listeners(laravel.ListenAtDispatch(in.observeEvent))
	app.Ticks(laravel.Tick{
		Name:          "telescope:store",
		Every:         5 * time.Second,
		RunOnShutdown: true,
		Run:           in.storeIdle,
	})

	return nil
}

var _ laravel.Package = (*Telescope)(nil)
