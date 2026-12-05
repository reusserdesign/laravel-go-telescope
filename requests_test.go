package telescope_test

import (
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

func TestARequestIsRecordedWithWhatItRanInOneBatch(t *testing.T) {
	client := newApp(t)
	order := Order{Total: 1200}
	if err := model.Create(client.Context(), &order); err != nil {
		t.Fatal(err)
	}

	uri := "/orders/" + itoa(order.ID) + "?expand=items"
	client.WithHeader("Authorization", "Bearer token").Get(uri).AssertOK()

	request := only(t, client, telescope.TypeRequest)
	c := request.Content
	if c["method"] != "GET" || c["uri"] != uri || c["response_status"] != float64(200) {
		t.Errorf("request = %v %v %v", c["method"], c["uri"], c["response_status"])
	}
	if c["controller_action"] == nil {
		t.Error("the request has no controller action")
	}
	headers := c["headers"].(map[string]any)
	if headers["authorization"] != "********" {
		t.Errorf("authorization header = %v, want it hidden", headers["authorization"])
	}
	response, ok := c["response"].(map[string]any)
	if !ok || response["secret"] != "s3cret" {
		t.Errorf("response = %v, want the JSON body", c["response"])
	}
	if c["hostname"] == "" || c["ip_address"] == nil {
		t.Errorf("hostname = %v, ip_address = %v", c["hostname"], c["ip_address"])
	}

	batch := entries(t, client, telescope.Query{BatchID: request.BatchID, Limit: -1})
	types := map[telescope.EntryType]int{}
	for _, entry := range batch {
		types[entry.Type]++
	}
	if types[telescope.TypeQuery] < 2 {
		t.Errorf("the batch has %d queries, want the find and the sum: %v", types[telescope.TypeQuery], types)
	}
	if types[telescope.TypeCache] != 2 {
		t.Errorf("the batch has %d cache entries, want a miss and a write: %v", types[telescope.TypeCache], types)
	}
}

func TestTheDashboardsOwnRequestsAndIgnoredPathsArentRecorded(t *testing.T) {
	client := newApp(t)

	client.Get("/telescope").AssertOK()
	client.Post("/telescope/telescope-api/requests", nil).AssertOK()
	client.Get("/livewire/update").AssertOK()

	if found := entries(t, client, telescope.Query{Limit: -1}); len(found) != 0 {
		t.Fatalf("got %d entries, want none: %+v", len(found), found)
	}
}

func TestOnlyPathsLimitsTheRecordedRequests(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.OnlyPaths = []string{"orders*"}
	}))

	client.Get("/health-check").AssertOK()
	client.Get("/orders/7").AssertNotFound()

	request := only(t, client, telescope.TypeRequest)
	if request.Content["uri"] != "/orders/7" || request.Content["response_status"] != float64(404) {
		t.Errorf("request = %v", request.Content)
	}
}

func TestARedirectIsDescribed(t *testing.T) {
	client := newApp(t)

	client.WithoutRedirects().Get("/redirect").AssertRedirect("/orders/1")

	if got := only(t, client, telescope.TypeRequest).Content["response"]; got != "Redirected to /orders/1" {
		t.Errorf("response = %v", got)
	}
}

func TestIgnoredStatusesAndMethodsArentRecorded(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.Watchers.Request.IgnoreStatusCodes = []int{404}
		cfg.Watchers.Request.IgnoreHTTPMethods = []string{"post"}
	}))

	client.Get("/orders/7").AssertNotFound()
	client.PostJSON("/orders", map[string]any{"total": 5}).AssertCreated()

	if found := entries(t, client, telescope.Query{Type: telescope.TypeRequest}); len(found) != 0 {
		t.Fatalf("got %d requests, want none", len(found))
	}
}

func TestTheRequestPayloadHidesPasswords(t *testing.T) {
	client := newApp(t)

	client.PostJSON("/orders", map[string]any{"total": 5, "password": "hunter2", "card": map[string]any{"number": "4242"}}).AssertCreated()

	payload := only(t, client, telescope.TypeRequest).Content["payload"].(map[string]any)
	if payload["password"] != "********" || payload["total"] != float64(5) {
		t.Errorf("payload = %v", payload)
	}
}

func TestTheRequestWatcherCanBeTurnedOff(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"TELESCOPE_REQUEST_WATCHER": "false"}))

	client.Get("/orders/7").AssertNotFound()

	if found := entries(t, client, telescope.Query{Type: telescope.TypeRequest}); len(found) != 0 {
		t.Fatalf("got %d requests, want none", len(found))
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeQuery}); len(found) == 0 {
		t.Fatal("the request's query wasn't recorded")
	}
}
