# Telescope for Laravel for Go

A debug assistant for [Laravel for Go](https://go.laravel.com), after [Laravel Telescope](https://github.com/laravel/telescope). It records the requests coming into your application, its console commands, scheduled tasks, queued jobs, exceptions, log lines, database queries, model changes, events, emails, cache operations, and outgoing HTTP requests. What happens during one request, command, job, or task is grouped into a batch, and all of it shows in Telescope's own dashboard at `/telescope`.

The tables, routes, API, commands, and the dashboard are Laravel Telescope's. The dashboard is Telescope's compiled Vue app, vendored unchanged in `dist/` (MIT, see `dist/LICENSE.md`).

## Install

```shell
go get github.com/reusserdesign/laravel-go-telescope
```

In `bootstrap/app.go`:

```go
import telescope "github.com/reusserdesign/laravel-go-telescope"

Packages: []laravel.Package{
	telescope.New(),
},
```

Then run the migrations, and open `/telescope`:

```shell
laravel migrate
laravel telescope:install
```

In the local environment, anyone may open the dashboard and every entry is stored. Elsewhere, only the users `Authorize` allows may open it (as the `viewTelescope` gate does), and only exceptions, failed requests and jobs, scheduled tasks, and entries with a monitored tag are stored (as the `TelescopeServiceProvider` stub's filter does):

```go
telescope.New(func(cfg *telescope.Config) {
	cfg.Authorize = func(r *web.Request) bool {
		user := auth.User[models.User](r)
		return user != nil && user.Email == "taylor@laravel.com"
	}
})
```

To show who made each request, by ID, name, and email, add `telescope.User` to the web group after the middleware that logs users in. Without it, a request is still tagged `Auth:<id>` once something in it logs with the user's context.

```go
m.Web.Append(telescope.User[models.User]())
```

To see each query's connection name, also set Telescope's query listener: `QueryListener: telescope.QueryListener`.

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `TELESCOPE_ENABLED` | `true` | The master switch. Off, nothing is recorded and there is no dashboard. |
| `TELESCOPE_PATH` | `telescope` | |
| `TELESCOPE_DOMAIN` | none | The host the dashboard answers on. Requests to it aren't recorded. |
| `TELESCOPE_DB_CONNECTION` | the default database | A connection from `config.Database.Connections` for the tables |
| `TELESCOPE_RESPONSE_SIZE_LIMIT` | `64` | The largest response body kept, in kilobytes |
| `TELESCOPE_CACHE_WATCHER`, `TELESCOPE_CLIENT_REQUEST_WATCHER`, `TELESCOPE_COMMAND_WATCHER`, `TELESCOPE_EVENT_WATCHER`, `TELESCOPE_EXCEPTION_WATCHER`, `TELESCOPE_JOB_WATCHER`, `TELESCOPE_LOG_WATCHER`, `TELESCOPE_MAIL_WATCHER`, `TELESCOPE_MODEL_WATCHER`, `TELESCOPE_QUERY_WATCHER`, `TELESCOPE_REQUEST_WATCHER`, `TELESCOPE_SCHEDULE_WATCHER` | `true` | Turn each watcher on or off |

The rest of `config/telescope.php` is `telescope.Config`, set in code: `OnlyPaths`, `IgnorePaths`, `IgnoreCommands`, `Middleware`, each watcher's options (`Watchers.Query.Slow`, `Watchers.Log.Level`, `Watchers.Cache.Ignore`, `Watchers.ClientRequest.IgnoreHosts`, `Watchers.Event.Ignore`, `Watchers.Request.IgnoreHTTPMethods`, ...), and what `Telescope::` methods set in PHP: `Filter`, `FilterBatch`, `Tag`, `AfterStoring`, `HiddenRequestHeaders`, `HiddenRequestParameters`, `HiddenResponseParameters`, `RecordFrameworkEvents`, and `Night`.

## Routes

Under `TELESCOPE_PATH` in the web group, behind the authorization:

| Route | |
| --- | --- |
| `GET /telescope/{view...}` | The dashboard, named `telescope` |
| `POST /telescope/telescope-api/{type}` | A list of entries, with `tag`, `before`, `take`, and `family_hash`, for `requests`, `commands`, `schedule`, `jobs`, `batches`, `cache`, `dumps`, `events`, `exceptions`, `gates`, `client-requests`, `logs`, `mail`, `models`, `notifications`, `queries`, `redis`, and `views` |
| `GET /telescope/telescope-api/{type}/{id}` | An entry and its batch |
| `PUT /telescope/telescope-api/exceptions/{id}` | Mark an exception resolved |
| `GET /telescope/telescope-api/mail/{id}/preview`, `.../download` | An email's HTML, and its `.eml` |
| `GET`, `POST /telescope/telescope-api/monitored-tags`, `POST .../monitored-tags/delete` | Monitored tags |
| `POST /telescope/telescope-api/toggle-recording` | Pause or resume recording |
| `DELETE /telescope/telescope-api/entries` | Delete every entry |

To put the dashboard behind middleware of your own, set `Config.IgnoreRoutes` and register `Telescope.Routes` yourself.

## Commands

| Command | |
| --- | --- |
| `telescope:install` | Check the tables exist, and say where the dashboard is |
| `telescope:prune [--hours=24] [--keep-exceptions]` | Delete older entries. Schedule it: `s.Command("telescope:prune", "--hours=48").Daily()` |
| `telescope:clear` | Delete every entry and monitored tag |
| `telescope:pause`, `telescope:resume` | Pause recording for up to 30 days, or resume it |
| `telescope:list [type] [--tag=] [--batch=] [--family=] [--limit=20] [--before=] [--json]` | List the latest entries |

## How it watches

Laravel for Go has no event for most of what Laravel Telescope listens to, but it logs its own activity, so Telescope watches the application's log, through a package log handler, as well as its events:

| Watcher | Source |
| --- | --- |
| Requests | Global middleware, first in the stack |
| Commands | The `command finished` log line |
| Schedule | `schedule.TaskFinished` |
| Jobs | `queue.JobProcessed` and `queue.JobFailed` from workers |
| Exceptions | Every reported error's log line, with its type, location, and a panic's stack |
| Logs | Log lines at `Watchers.Log.Level` (error) and above |
| Queries | The `query` log line, or `telescope.QueryListener` |
| Models | `model.Created`, `model.Updated`, and `model.Deleted` |
| Events | Every dispatched event but Laravel's own |
| Mail | The `mail sent` line, and the log mailer's (`MAIL_MAILER=log`) lines with the addresses, subject, and body |
| Cache | The `cache hit`, `cache missed`, `cache written`, and `cache forgotten` lines |
| HTTP Client | The line for each outgoing request |

Telescope asks for debug lines whatever `LOG_LEVEL` is, and passes on only those your log channels want. Entries are stored when their request, command, job, or task ends. Anything recorded outside those, such as by a tick, is stored by the `telescope:store` tick every few seconds.

## Differences from Laravel Telescope

- Laravel for Go has nothing for the batch, dump, gate, notification, redis, and view watchers to watch, so their pages say the watcher is off. Emails a notification sends show under Mail.
- Laravel for Go keeps secrets out of its logs, so queries have their placeholders but no bindings, cache entries have no values, outgoing requests have no headers, payloads, or response bodies, and query strings show `REDACTED`. Emails sent through a mailer other than `log` show only their mailable.
- Jobs are recorded when a worker runs them, not when they're dispatched, so a job has no pending entry, and its data isn't shown. A job run on the sync connection is part of the batch that ran it.
- Commands show their arguments when the process's command line holds them. Events show no listeners.
- Exceptions are Go errors: the class is the error's type, and the location is where the handler called `web.Fail`, or where a panic happened.
- Settings come from the environment and `telescope.Config`, so `telescope:install` publishes nothing, and there is no `telescope:publish`. `telescope:show` and the `TELESCOPE_QUEUE_*` settings (for pending job updates) aren't ported.

## Testing this package

```shell
go test ./...
```

The tests use SQLite in memory. To run them on PostgreSQL or MySQL, name a database in `TELESCOPE_TEST_DATABASE_URL`, and they run in copies beside it, such as `telescope_test_1`, which they create and wipe:

```shell
TELESCOPE_TEST_DATABASE_URL=postgres://postgres@127.0.0.1/telescope go test ./...
```
