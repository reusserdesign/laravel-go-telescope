package telescope_test

import (
	"net/url"
	"strings"
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/queue"
	"go.laravel.com/web"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

func dispatch(client *laraveltest.Client, job any) (queue.JobID, error) {
	return queue.Dispatch(client.Context(), job)
}

func monitor(t testing.TB, client *laraveltest.Client, tag string) {
	t.Helper()
	client.PostJSON("/telescope/telescope-api/monitored-tags", map[string]any{"tag": tag}).AssertSuccessful()
}

func TestTheDashboardServesTheSinglePageApplication(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"APP_NAME": "Shop"}))

	for _, path := range []string{"/telescope", "/telescope/requests", "/telescope/requests/abc"} {
		res := client.Get(path).AssertOK()
		res.AssertSee("<title>Telescope - Shop</title>").
			AssertSee(`window.Telescope = {"path":"telescope","timezone":"UTC","recording":true};`).
			AssertSee(`<div id="telescope" v-cloak>`).
			AssertHeader("Cache-Control", "no-store")
	}
	if url := client.Route("telescope"); url == "" {
		t.Error("the dashboard's route isn't named telescope")
	}
}

func TestTheDashboardFollowsThePathAndTheNightTheme(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) { cfg.Night = true }),
		laraveltest.Env(map[string]string{"TELESCOPE_PATH": "/debug/"}))

	client.Get("/debug").AssertOK().AssertSee(`"path":"debug"`)
	client.Get("/telescope").AssertNotFound()
	client.PostJSON("/debug/telescope-api/requests", nil).AssertOK()
}

func TestOnlyTheLocalEnvironmentMayOpenTheDashboardByDefault(t *testing.T) {
	testing := newAppWith(t, telescope.New())
	testing.Get("/telescope").AssertForbidden()
	testing.PostJSON("/telescope/telescope-api/requests", nil).AssertForbidden()

	local := newAppWith(t, telescope.New(), laraveltest.Env(map[string]string{"APP_ENV": "local"}))
	local.Get("/telescope").AssertOK()

	allowed := newAppWith(t, telescope.New(func(cfg *telescope.Config) {
		cfg.Authorize = func(r *web.Request) bool { return r.Header.Get("X-Admin") == "yes" }
	}))
	allowed.Get("/telescope").AssertForbidden()
	allowed.WithHeader("X-Admin", "yes").Get("/telescope").AssertOK()
}

func TestADisabledTelescopeRecordsNothingAndHasNoDashboard(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"TELESCOPE_ENABLED": "false"}))

	client.Get("/health-check").AssertOK()
	client.Get("/telescope").AssertNotFound()

	if found := entries(t, client, telescope.Query{Limit: -1}); len(found) != 0 {
		t.Fatalf("got %d entries", len(found))
	}
}

func TestTheListAndShowEndpoints(t *testing.T) {
	client := newApp(t)
	for range 3 {
		client.Get("/orders/9").AssertNotFound()
	}

	res := client.PostJSON("/telescope/telescope-api/requests?tag=&before=&take=2&family_hash=", nil).AssertOK()
	res.AssertJSONPath("status", "enabled").AssertJSONCount("entries", 2)
	list := res.JSON[struct {
		Entries []telescope.StoredEntry `json:"entries"`
	}]().Entries
	if *list[0].Sequence <= *list[1].Sequence {
		t.Error("the latest entry isn't first")
	}

	older := client.PostJSON("/telescope/telescope-api/requests?take=50&before="+itoa(*list[1].Sequence), nil).AssertOK()
	older.AssertJSONCount("entries", 1)

	pending := client.PostJSON("/telescope/telescope-api/requests", map[string]any{"uuids": []string{list[0].ID}}).AssertOK()
	pending.AssertJSONCount("entries", 1).AssertJSONPath("entries.0.id", list[0].ID)

	show := client.Get("/telescope/telescope-api/requests/" + list[0].ID).AssertOK()
	show.AssertJSONPath("entry.id", list[0].ID).AssertJSONPath("entry.type", "request")
	if batch := show.JSON[map[string]any]()["batch"].([]any); len(batch) < 2 {
		t.Errorf("the batch has %d entries, want the request and its query", len(batch))
	}

	client.Get("/telescope/telescope-api/requests/"+list[0].ID[:8]).AssertOK().AssertJSONPath("entry.id", list[0].ID)
	client.Get("/telescope/telescope-api/queries/" + list[0].ID).AssertNotFound()
	client.Get("/telescope/telescope-api/requests/00000000-0000-0000-0000-000000000000").AssertNotFound()
}

func TestWatchersWithNothingToWatchAreOff(t *testing.T) {
	client := newApp(t)

	for _, resource := range []string{"redis", "gates", "views", "dumps", "notifications", "batches"} {
		client.PostJSON("/telescope/telescope-api/"+resource, nil).AssertOK().
			AssertJSONPath("status", "off").AssertJSONCount("entries", 0)
	}
}

func TestATurnedOffWatcherIsOff(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"TELESCOPE_CACHE_WATCHER": "false"}))

	client.PostJSON("/telescope/telescope-api/cache", nil).AssertOK().AssertJSONPath("status", "off")
}

func TestPausingRecording(t *testing.T) {
	client := newApp(t)

	client.PostJSON("/telescope/telescope-api/toggle-recording", nil).AssertNoContent()
	client.Get("/health-check").AssertOK()
	client.PostJSON("/telescope/telescope-api/requests", nil).AssertJSONPath("status", "paused").AssertJSONCount("entries", 0)
	client.Get("/telescope").AssertSee(`"recording":false`)

	client.PostJSON("/telescope/telescope-api/toggle-recording", nil).AssertNoContent()
	client.Get("/health-check").AssertOK()
	client.PostJSON("/telescope/telescope-api/requests", nil).AssertJSONPath("status", "enabled").AssertJSONCount("entries", 1)
}

func TestMonitoredTags(t *testing.T) {
	client := newApp(t)

	monitor(t, client, "Auth:1")
	monitor(t, client, "Auth:1")
	monitor(t, client, "slow")
	client.Get("/telescope/telescope-api/monitored-tags").AssertOK().AssertJSON(map[string]any{"tags": []any{"Auth:1", "slow"}})

	client.PostJSON("/telescope/telescope-api/monitored-tags/delete", map[string]any{"tag": "slow"}).AssertSuccessful()
	client.Get("/telescope/telescope-api/monitored-tags").AssertJSON(map[string]any{"tags": []any{"Auth:1"}})
}

func TestClearingEntries(t *testing.T) {
	client := newApp(t)
	client.Get("/health-check").AssertOK()
	monitor(t, client, "slow")

	client.DeleteJSON("/telescope/telescope-api/entries").AssertNoContent()

	if found := entries(t, client, telescope.Query{Limit: -1}); len(found) != 0 {
		t.Fatalf("got %d entries", len(found))
	}
	client.AssertDatabaseEmpty("telescope_entries_tags")
	client.AssertDatabaseEmpty("telescope_monitoring")
}

func TestResolvingAnException(t *testing.T) {
	client := newApp(t)
	client.Get("/fail").AssertStatus(500)
	exception := only(t, client, telescope.TypeException)

	res := client.PutJSON("/telescope/telescope-api/exceptions/"+exception.ID, map[string]any{"resolved_at": "now"}).AssertOK()
	if resolved, _ := res.JSON[map[string]any]()["entry"].(map[string]any)["content"].(map[string]any)["resolved_at"].(string); resolved == "" {
		t.Error("the exception isn't resolved")
	}
	client.Get("/telescope/telescope-api/exceptions/" + exception.ID).AssertJSONPathWhere[string]("entry.content.resolved_at", func(s string) bool { return s != "" })
}

func TestTheMailPreviewAndDownload(t *testing.T) {
	client := newApp(t)
	client.Get("/mail").AssertOK()
	email := only(t, client, telescope.TypeMail)

	client.Get("/telescope/telescope-api/mail/"+email.ID+"/preview").AssertOK().
		AssertSee("<p>Thanks for your order.</p>").
		AssertHeader("Content-Security-Policy", "sandbox allow-popups allow-popups-to-escape-sandbox")
	client.Get("/telescope/telescope-api/mail/"+email.ID+"/download").AssertOK().
		AssertHeader("Content-Type", "message/rfc822").
		AssertHeaderContains("Content-Disposition", "mail-"+email.ID+".eml").
		AssertSee("Subject: Your receipt")
	client.Get("/telescope/telescope-api/mail/"+email.ID).AssertOK().AssertJSONPath("entry.content.subject", "Your receipt")
}

func TestTheEntriesTagFilterAcceptsSeveralTags(t *testing.T) {
	client := newApp(t)
	client.PostJSON("/orders", map[string]any{"total": 1}).AssertCreated()

	tags := url.QueryEscape("order:placed, telescope_test.Order:0")
	res := client.PostJSON("/telescope/telescope-api/events?tag="+tags, nil).AssertOK()
	res.AssertJSONCount("entries", 1)
	if !strings.Contains(res.Body, "OrderPlaced") {
		t.Errorf("body = %s", res.Body)
	}
}
