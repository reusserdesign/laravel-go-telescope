package telescope

import (
	"context"

	laravel "go.laravel.com"
	"go.laravel.com/db"
)

// QueryListener records each query that completes, with the name of its
// connection. Telescope records queries from Laravel's debug log lines
// without it; set it as the application's query listener to see each
// query's connection too:
//
//	QueryListener: telescope.QueryListener,
//
// Once it has seen a query, the query watcher records queries only from it.
// It does nothing for a context without the application, such as one from a
// database opened with db.Open.
func QueryListener(ctx context.Context, q db.ExecutedQuery) {
	if isOwn(ctx) {
		return
	}
	in, ok := lookup(ctx)
	if !ok || !in.cfg.Enabled {
		return
	}
	in.listening.Store(true)
	if !in.cfg.Watchers.Query.Enabled {
		return
	}
	ms := float64(q.Duration.Microseconds()) / 1000
	in.record(ctx, queryEntry(q.SQL, ms, q.Dialect.String(), q.Connection, in.cfg.Watchers.Query.Slow, now(ctx)))
}

// lookup returns the instance of the application that ctx carries, if it
// carries one with Telescope installed.
func lookup(ctx context.Context) (in *instance, ok bool) {
	defer func() {
		if recover() != nil {
			in, ok = nil, false
		}
	}()

	return laravel.ServicesOf[*instance](ctx), true
}

var _ db.Listener = QueryListener
