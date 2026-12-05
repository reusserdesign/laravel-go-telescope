package telescope_test

import (
	"strings"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

func TestAReportedErrorIsAnExceptionWithItsOccurrences(t *testing.T) {
	client := newApp(t)

	client.Get("/fail").AssertStatus(500)
	client.Get("/fail").AssertStatus(500)

	exception := only(t, client, telescope.TypeException)
	c := exception.Content
	if c["message"] != "the payment gateway timed out" || c["class"] != "*errors.errorString" {
		t.Errorf("exception = %v: %v", c["class"], c["message"])
	}
	if !strings.HasSuffix(c["file"].(string), "helpers_test.go") || c["line"].(float64) == 0 {
		t.Errorf("location = %v:%v", c["file"], c["line"])
	}
	if c["occurrences"] != float64(2) {
		t.Errorf("occurrences = %v, want 2", c["occurrences"])
	}
	preview, ok := c["line_preview"].(map[string]any)
	if !ok || len(preview) == 0 {
		t.Errorf("line_preview = %v, want the lines of the test file", c["line_preview"])
	}
	family := entries(t, client, telescope.Query{Type: telescope.TypeException, FamilyHash: *exception.FamilyHash})
	if len(family) != 2 {
		t.Errorf("the family has %d occurrences, want 2", len(family))
	}
	failed := entries(t, client, telescope.Query{Type: telescope.TypeRequest})
	if len(failed) != 2 || failed[0].BatchID != exception.BatchID {
		t.Errorf("the exception isn't in its request's batch")
	}
}

func TestAPanicIsAnExceptionWithItsStack(t *testing.T) {
	client := newApp(t)

	client.Get("/panic").AssertStatus(500)

	exception := only(t, client, telescope.TypeException)
	if exception.Content["message"] != "panic: the cart is empty" {
		t.Errorf("message = %v", exception.Content["message"])
	}
	trace, _ := exception.Content["trace"].([]any)
	if len(trace) == 0 {
		t.Error("the panic has no trace")
	}
}

func TestModelChangesAndEventsAreRecorded(t *testing.T) {
	client := newApp(t)

	order := client.PostJSON("/orders", map[string]any{"total": 10}).AssertCreated().JSON[Order]()
	formatted := "telescope_test.Order:" + itoa(order.ID)

	models := entries(t, client, telescope.Query{Type: telescope.TypeModel})
	if len(models) != 2 {
		t.Fatalf("got %d model entries, want created and updated", len(models))
	}
	updated, created := models[0].Content, models[1].Content
	if created["action"] != "created" || created["model"] != formatted {
		t.Errorf("created = %v", created)
	}
	changes, _ := updated["changes"].(map[string]any)
	if updated["action"] != "updated" || changes["total"] != float64(11) {
		t.Errorf("updated = %v", updated)
	}
	if !contains(tagsOf(t, client, models[0]), formatted) {
		t.Errorf("tags = %v", models[0].Tags)
	}

	event := only(t, client, telescope.TypeEvent)
	payload, _ := event.Content["payload"].(map[string]any)
	if event.Content["name"] != "telescope_test.OrderPlaced" || payload["order_id"] != float64(order.ID) {
		t.Errorf("event = %v", event.Content)
	}
	tagged := entries(t, client, telescope.Query{Tag: "order:placed"})
	if len(tagged) != 1 || tagged[0].ID != event.ID {
		t.Errorf("the event isn't found by its tag: %v", tagged)
	}
}

func TestTheModelAndEventWatchersCanBeTurnedOff(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"TELESCOPE_MODEL_WATCHER": "false", "TELESCOPE_EVENT_WATCHER": "off"}))

	client.PostJSON("/orders", map[string]any{"total": 10}).AssertCreated()

	if found := entries(t, client, telescope.Query{Type: telescope.TypeModel}); len(found) != 0 {
		t.Errorf("got %d model entries", len(found))
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeEvent}); len(found) != 0 {
		t.Errorf("got %d events", len(found))
	}
}

func TestOutgoingRequestsAreRecorded(t *testing.T) {
	client := newApp(t)
	httpclienttest.New(client).Respond("api.example.com/*", httpclienttest.JSON(map[string]any{"usd": 1}))

	client.Get("/rates").AssertOK()

	request := only(t, client, telescope.TypeClientRequest)
	c := request.Content
	if c["method"] != "GET" || c["response_status"] != float64(200) {
		t.Errorf("client request = %v", c)
	}
	if uri := c["uri"].(string); !strings.HasPrefix(uri, "https://api.example.com/rates") || strings.Contains(uri, "secret") {
		t.Errorf("uri = %v, want the URL without the key's value", uri)
	}
	if !contains(tagsOf(t, client, request), "api.example.com") {
		t.Errorf("tags = %v", request.Tags)
	}
}

func TestIgnoredHostsArentRecorded(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.Watchers.ClientRequest.IgnoreHosts = []string{"api.example.com"}
	}))
	httpclienttest.New(client)

	client.Get("/rates").AssertOK()

	if found := entries(t, client, telescope.Query{Type: telescope.TypeClientRequest}); len(found) != 0 {
		t.Fatalf("got %d client requests", len(found))
	}
}

func TestEmailsTheLogMailerSendsAreRecorded(t *testing.T) {
	client := newApp(t)

	client.Get("/mail").AssertOK()

	email := only(t, client, telescope.TypeMail)
	c := email.Content
	if c["subject"] != "Your receipt" || c["html"] != "<p>Thanks for your order.</p>" {
		t.Errorf("mail = %v", c)
	}
	to, _ := c["to"].(map[string]any)
	if to["taylor@example.com"] != "Taylor" || len(to) != 2 {
		t.Errorf("to = %v", c["to"])
	}
	from, _ := c["from"].(map[string]any)
	if from["shop@example.com"] != "Shop" {
		t.Errorf("from = %v", c["from"])
	}
	if !contains(tagsOf(t, client, email), "abigail@example.com") {
		t.Errorf("tags = %v", email.Tags)
	}
	if raw := c["raw"].(string); !strings.Contains(raw, "Subject: Your receipt") {
		t.Errorf("raw = %q", raw)
	}
}

func TestACommandIsRecordedWithItsQueries(t *testing.T) {
	client := newApp(t)

	client.Command("orders:report").AssertSuccessful()

	command := only(t, client, telescope.TypeCommand)
	if command.Content["command"] != "orders:report" || command.Content["exit_code"] != float64(0) {
		t.Errorf("command = %v", command.Content)
	}
	batch := entries(t, client, telescope.Query{BatchID: command.BatchID, Type: telescope.TypeQuery})
	if len(batch) == 0 {
		t.Error("the command's query isn't in its batch")
	}
}

func TestIgnoredCommandsArentRecorded(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.IgnoreCommands = []string{"orders:report"}
	}))

	client.Command("orders:report").AssertSuccessful()

	if found := entries(t, client, telescope.Query{Limit: -1}); len(found) != 0 {
		t.Fatalf("got %d entries, want none", len(found))
	}
}

func TestAScheduledTaskIsRecordedWithItsBatch(t *testing.T) {
	client := newApp(t)

	client.Command("schedule:run").AssertSuccessful()

	task := only(t, client, telescope.TypeScheduledTask)
	if task.Content["command"] != "count orders" || task.Content["expression"] != "* * * * *" {
		t.Errorf("task = %v", task.Content)
	}
	if found := entries(t, client, telescope.Query{BatchID: task.BatchID, Type: telescope.TypeQuery}); len(found) == 0 {
		t.Error("the task's query isn't in its batch")
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeCommand}); len(found) != 0 {
		t.Errorf("schedule:run was recorded as a command: %v", found)
	}
}

func TestJobsAreRecordedWhenAWorkerRunsThem(t *testing.T) {
	client := newApp(t, laraveltest.Queue("database"))

	client.Get("/receipt").AssertOK()
	client.Command("queue:work --stop-when-empty").AssertSuccessful()

	job := only(t, client, telescope.TypeJob)
	c := job.Content
	if c["status"] != "processed" || !strings.HasSuffix(c["name"].(string), ".SendReceipt") || c["connection"] != "database" {
		t.Errorf("job = %v", c)
	}
	if c["updated_batch_id"] != job.BatchID {
		t.Errorf("updated_batch_id = %v, want the batch it ran in", c["updated_batch_id"])
	}
	if found := entries(t, client, telescope.Query{BatchID: job.BatchID, Type: telescope.TypeQuery}); len(found) == 0 {
		t.Error("the job's query isn't in its batch")
	}

	res := client.Get("/telescope/telescope-api/jobs/" + job.ID).AssertOK()
	body := res.JSON[map[string]any]()
	if batch, ok := body["batch"].([]any); !ok || len(batch) == 0 {
		t.Errorf("batch = %v", body["batch"])
	}
}

func TestAFailedJobIsRecordedAsFailed(t *testing.T) {
	client := newApp(t, laraveltest.Queue("database"))

	if _, err := dispatch(client, ChargeCard{}); err != nil {
		t.Fatal(err)
	}
	client.Command("queue:work --stop-when-empty").AssertSuccessful()

	job := only(t, client, telescope.TypeJob)
	exception, _ := job.Content["exception"].(map[string]any)
	if job.Content["status"] != "failed" || exception["message"] != "the card was declined" {
		t.Errorf("job = %v", job.Content)
	}
	if !contains(tagsOf(t, client, job), "failed") {
		t.Errorf("tags = %v", job.Tags)
	}
}

func TestTheDefaultFilterKeepsOnlyFailuresOutsideTheLocalEnvironment(t *testing.T) {
	client := newAppWith(t, telescope.New())

	client.Get("/health-check").AssertOK()
	client.Get("/fail").AssertStatus(500)

	requests := entries(t, client, telescope.Query{Type: telescope.TypeRequest})
	if len(requests) != 1 || requests[0].Content["uri"] != "/fail" {
		t.Errorf("got %v, want only the failed request", requests)
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeException}); len(found) != 1 {
		t.Errorf("got %d exceptions, want 1", len(found))
	}
}

func TestTheDefaultFilterKeepsEverythingLocally(t *testing.T) {
	client := newAppWith(t, telescope.New(), laraveltest.Env(map[string]string{"APP_ENV": "local"}))

	client.Get("/health-check").AssertOK()

	only(t, client, telescope.TypeRequest)
}

func TestTheDefaultFilterKeepsMonitoredTags(t *testing.T) {
	client := newAppWith(t, telescope.New())
	if err := db.Table("telescope_monitoring").Insert(client.Context(), db.Values{"tag": "order:placed"}); err != nil {
		t.Fatal(err)
	}

	client.PostJSON("/orders", map[string]any{"total": 10}).AssertCreated()

	only(t, client, telescope.TypeEvent)
	if found := entries(t, client, telescope.Query{Type: telescope.TypeModel}); len(found) != 0 {
		t.Fatalf("got %d model entries, want none", len(found))
	}
}

func TestTagAndFilterBatchCallbacks(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.Tag = func(e *telescope.Entry) []string {
			if e.IsRequest() {
				return []string{"status:" + strings.Repeat("x", 1)}
			}
			return nil
		}
		cfg.FilterBatch = func(entries []*telescope.Entry) bool {
			for _, e := range entries {
				if e.IsException() {
					return false
				}
			}
			return true
		}
	}))

	client.Get("/health-check").AssertOK()
	client.Get("/fail").AssertStatus(500)

	request := only(t, client, telescope.TypeRequest)
	if !contains(tagsOf(t, client, request), "status:x") {
		t.Errorf("tags = %v", request.Tags)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}

	return false
}
