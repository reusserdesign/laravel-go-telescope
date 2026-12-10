package telescope_test

import (
	"strconv"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/event"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

// Member is a user of the host application.
type Member struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

func (m Member) AuthIdentifier() string {
	return strconv.FormatInt(m.ID, 10)
}

func (m Member) AuthPassword() string {
	return ""
}

func (m Member) AuthRememberToken() string {
	return ""
}

func TestUserShowsWhoMadeTheRequest(t *testing.T) {
	client := newApp(t, laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
		options.Middleware = func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(telescope.User[Member]())
		}
	}))
	member := &Member{ID: 7, Name: "Taylor", Email: "Taylor@Example.com"}

	client.ActingAs(member).Get("/orders/1").AssertNotFound()

	request := only(t, client, telescope.TypeRequest)
	user, _ := request.Content["user"].(map[string]any)
	if user["id"] != "7" || user["name"] != "Taylor" || user["email"] != "Taylor@Example.com" {
		t.Errorf("user = %v", request.Content["user"])
	}
	if !contains(tagsOf(t, client, request), "Auth:7") {
		t.Errorf("tags = %v", tagsOf(t, client, request))
	}
	show := client.Get("/telescope/telescope-api/requests/" + request.ID).AssertOK()
	show.AssertJSONPath("entry.content.user.avatar", "https://www.gravatar.com/avatar/0bd0c0de98bbb821d4e38c972606a195?s=200")
}

func TestWithoutUserTheRequestIsTaggedWithTheUsersID(t *testing.T) {
	client := newApp(t)

	client.ActingAs(&Member{ID: 3}).PostJSON("/orders", map[string]any{"total": 1}).AssertCreated()

	request := only(t, client, telescope.TypeRequest)
	if !contains(tagsOf(t, client, request), "Auth:3") {
		t.Errorf("tags = %v", tagsOf(t, client, request))
	}
}

func TestTheStoreTickStoresWhatWasRecordedOutsideAnyWork(t *testing.T) {
	client := newApp(t)

	if err := event.Dispatch(client.Context(), OrderPlaced{OrderID: 5}); err != nil {
		t.Fatal(err)
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeEvent}); len(found) != 0 {
		t.Fatalf("the event was stored before the tick: %v", found)
	}
	if err := client.Tick("telescope:store"); err != nil {
		t.Fatal(err)
	}

	only(t, client, telescope.TypeEvent)
}

func TestQueriesNameTheirConnection(t *testing.T) {
	client := newApp(t)

	client.Get("/orders/1").AssertNotFound()

	query := entries(t, client, telescope.Query{Type: telescope.TypeQuery})[0]
	if query.Content["connection"] == "" || query.Content["sql"] == "" || query.Content["driver"] == "" {
		t.Errorf("query = %v", query.Content)
	}
	if query.FamilyHash == nil || *query.FamilyHash != query.Content["hash"] {
		t.Errorf("family hash = %v, hash = %v", query.FamilyHash, query.Content["hash"])
	}
}

func TestTheSlowQueryThresholdTagsQueries(t *testing.T) {
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.Watchers.Query.Slow = 1 // a nanosecond: every query is slow
	}))

	client.Get("/orders/1").AssertNotFound()

	slow := entries(t, client, telescope.Query{Tag: "slow"})
	if len(slow) == 0 || slow[0].Content["slow"] != true {
		t.Fatalf("got %v, want slow queries", slow)
	}
}

func TestIgnoreRoutesLetsTheApplicationRegisterTheDashboard(t *testing.T) {
	pkg := telescope.New(allowAll, func(cfg *telescope.Config) { cfg.IgnoreRoutes = true })
	client := newAppWith(t, pkg, laraveltest.OptionFunc(func(_ testing.TB, options *laravel.Options) {
		options.Routes.Web = func(route *routing.Router, _ *config.Config) {
			route.Prefix("/admin").Group(pkg.Routes)
		}
	}))

	client.Get("/telescope").AssertNotFound()
	client.Get("/admin/telescope").AssertOK()
}

func TestRequestsToTheDashboardsDomainArentRecorded(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"TELESCOPE_DOMAIN": "telescope.example.com"}))

	client.Get("http://telescope.example.com/health-check").AssertOK()
	client.Get("/health-check").AssertOK()

	only(t, client, telescope.TypeRequest)
}

func TestApplicationsDontShareTheirEntries(t *testing.T) {
	t.Parallel()
	first, second := newApp(t), newApp(t)

	first.Get("/health-check").AssertOK()

	only(t, first, telescope.TypeRequest)
	if found := entries(t, second, telescope.Query{Limit: -1}); len(found) != 0 {
		t.Fatalf("the second application has %d entries", len(found))
	}
}

func TestAfterStoringSeesEachBatch(t *testing.T) {
	var stored []string
	client := newAppWith(t, telescope.New(allowAll, func(cfg *telescope.Config) {
		cfg.AfterStoring = func(entries []*telescope.Entry, batchID string) {
			stored = append(stored, batchID)
			for _, e := range entries {
				if e.BatchID != batchID {
					t.Errorf("an entry of batch %s has batch ID %s", batchID, e.BatchID)
				}
			}
		}
	}))

	client.Get("/health-check").AssertOK()

	if len(stored) != 1 || stored[0] != only(t, client, telescope.TypeRequest).BatchID {
		t.Errorf("stored = %v", stored)
	}
}
