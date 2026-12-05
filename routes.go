package telescope

import (
	"net/http"

	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Routes registers the dashboard and its API on route, under Config.Path
// and on Config.Domain. Register calls it on the web group, unless
// Config.IgnoreRoutes is set, in which case call it yourself, such as
// inside a group of your own:
//
//	route.Middleware(admin.Only{}).Group(Telescope.Routes)
//
// The routes and their paths are laravel/telescope's.
func (t *Telescope) Routes(route *routing.Router) {
	t.mu.Lock()
	settings := t.routes
	t.mu.Unlock()
	if settings.path == "" {
		settings.path = "telescope"
	}
	if settings.domain != "" {
		route = route.Domain(settings.domain)
	}

	route = route.Prefix("/" + settings.path).Middleware(authorize{})
	if len(settings.middleware) > 0 {
		route = route.Middleware(settings.middleware...)
	}

	route.Group(func(route *routing.Router) {
		route.Prefix("/telescope-api").Group(func(route *routing.Router) {
			// Mail entries...
			route.Post("/mail", index(TypeMail))
			route.Get("/mail/{telescopeEntryId}", show(TypeMail))
			route.Get("/mail/{telescopeEntryId}/preview", mailPreview)
			route.Get("/mail/{telescopeEntryId}/download", mailDownload)

			// Exception entries...
			route.Post("/exceptions", index(TypeException))
			route.Get("/exceptions/{telescopeEntryId}", show(TypeException))
			route.Put("/exceptions/{telescopeEntryId}", resolveException)

			// Dump entries...
			route.Post("/dumps", index(TypeDump))

			// Log entries...
			route.Post("/logs", index(TypeLog))
			route.Get("/logs/{telescopeEntryId}", show(TypeLog))

			// Notifications entries...
			route.Post("/notifications", index(TypeNotification))
			route.Get("/notifications/{telescopeEntryId}", show(TypeNotification))

			// Queue entries...
			route.Post("/jobs", index(TypeJob))
			route.Get("/jobs/{telescopeEntryId}", showJob)

			// Queue Batches entries...
			route.Post("/batches", index(TypeBatch))
			route.Get("/batches/{telescopeEntryId}", show(TypeBatch))

			// Events entries...
			route.Post("/events", index(TypeEvent))
			route.Get("/events/{telescopeEntryId}", show(TypeEvent))

			// Gates entries...
			route.Post("/gates", index(TypeGate))
			route.Get("/gates/{telescopeEntryId}", show(TypeGate))

			// Cache entries...
			route.Post("/cache", index(TypeCache))
			route.Get("/cache/{telescopeEntryId}", show(TypeCache))

			// Queries entries...
			route.Post("/queries", index(TypeQuery))
			route.Get("/queries/{telescopeEntryId}", show(TypeQuery))

			// Eloquent entries...
			route.Post("/models", index(TypeModel))
			route.Get("/models/{telescopeEntryId}", show(TypeModel))

			// Requests entries...
			route.Post("/requests", index(TypeRequest))
			route.Get("/requests/{telescopeEntryId}", show(TypeRequest))

			// View entries...
			route.Post("/views", index(TypeView))
			route.Get("/views/{telescopeEntryId}", show(TypeView))

			// Artisan Commands entries...
			route.Post("/commands", index(TypeCommand))
			route.Get("/commands/{telescopeEntryId}", show(TypeCommand))

			// Scheduled Commands entries...
			route.Post("/schedule", index(TypeScheduledTask))
			route.Get("/schedule/{telescopeEntryId}", show(TypeScheduledTask))

			// Redis Commands entries...
			route.Post("/redis", index(TypeRedis))
			route.Get("/redis/{telescopeEntryId}", show(TypeRedis))

			// Client Requests entries...
			route.Post("/client-requests", index(TypeClientRequest))
			route.Get("/client-requests/{telescopeEntryId}", show(TypeClientRequest))

			// Monitored Tags...
			route.Get("/monitored-tags", monitoredTags)
			route.Post("/monitored-tags", monitorTag)
			route.Post("/monitored-tags/delete", stopMonitoringTag)

			// Toggle Recording...
			route.Post("/toggle-recording", toggleRecording)

			// Clear Entries...
			route.Delete("/entries", clearEntries)
		})

		route.Get("/", home).Name("telescope")
		route.Get("/{view...}", home)
	})
}

// authorize lets only the local environment, and the requests that
// Config.Authorize allows, reach the dashboard, as laravel/telescope's
// Authorize middleware and viewTelescope gate do. Each request it lets
// through is Telescope's own, which isn't recorded.
type authorize struct{}

func (authorize) Handle(r *web.Request, next web.Next) *web.Response {
	in := from(r)
	allowed := in.local || in.cfg.Authorize != nil && in.cfg.Authorize(r)
	if !allowed {
		return web.Abort(http.StatusForbidden)
	}
	return next(r.WithContext(own(r)))
}
