package telescope_test

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/event"
	"go.laravel.com/httpclient"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

// Order is the host application's model.
type Order struct {
	ID        int64     `json:"id"`
	Total     int64     `json:"total"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// OrderPlaced is the host application's event.
type OrderPlaced struct {
	OrderID int64 `json:"order_id"`
}

func (e OrderPlaced) Tags() []string { return []string{"order:placed"} }

// SendReceipt is a job that queries the orders.
type SendReceipt struct {
	OrderID int64 `json:"order_id"`
}

func (j SendReceipt) Handle(ctx context.Context) error {
	_, err := db.Table("orders").Count(ctx)

	return err
}

// ChargeCard is a job that always fails, once.
type ChargeCard struct{}

func (ChargeCard) Handle(context.Context) error { return errors.New("the card was declined") }

func (ChargeCard) JobOptions() queue.Options { return queue.Options{Tries: 1} }

// Report is a command that queries the orders.
type Report struct{}

func (*Report) Name() string        { return "orders:report" }
func (*Report) Description() string { return "Count the orders" }

func (*Report) Run(ctx context.Context, out *console.Console) error {
	count, err := db.Table("orders").Count(ctx)
	out.Infof("%d orders", count)

	return err
}

func createOrdersTable(ctx context.Context) error {
	return schema.Create(ctx, "orders", func(table *schema.Blueprint) {
		table.ID()
		table.BigInteger("total")
		table.Timestamps()
	})
}

// allowAll records every entry and lets every request open the dashboard,
// as the local environment does.
func allowAll(cfg *telescope.Config) {
	cfg.Filter = func(*telescope.Entry) bool { return true }
	cfg.Authorize = func(*web.Request) bool { return true }
}

// newApp builds a host application with Telescope, recording everything.
func newApp(t testing.TB, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	return newAppWith(t, telescope.New(allowAll), with...)
}

// newAppWith builds the host application around the Telescope the test set
// up.
func newAppWith(t testing.TB, pkg *telescope.Telescope, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{
		// TELESCOPE_TEST_DATABASE_URL runs the tests on another database, such
		// as a Postgres or MySQL database kept for them, which they wipe.
		laraveltest.Env(map[string]string{"DATABASE_URL": cmp.Or(os.Getenv("TELESCOPE_TEST_DATABASE_URL"), "sqlite::memory:")}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
		Packages: []laravel.Package{pkg},
		Migrations: []db.Migration{
			{Name: "0001_01_01_000000_create_orders_table", Run: createOrdersTable},
			{Name: "0001_01_01_000001_create_jobs_table", Run: queue.CreateTables},
		},
		Commands: []laravel.Command{&Report{}},
		// The test database doesn't log its queries, so the listener records
		// them.
		QueryListener: telescope.QueryListener,
		Jobs:          []any{SendReceipt{}, ChargeCard{}},
		Schedule: func(_ context.Context, s *schedule.Schedule) {
			s.Call("count orders", func(ctx context.Context) error {
				_, err := db.Table("orders").Count(ctx)
				return err
			}).EveryMinute()
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/orders/{order}", showOrder).Name("orders.show")
				route.Post("/orders", placeOrder)
				route.Get("/fail", func(*web.Request) *web.Response {
					return web.Fail(errors.New("the payment gateway timed out"))
				})
				route.Get("/panic", func(*web.Request) *web.Response { panic("the cart is empty") })
				route.Get("/rates", rates)
				route.Get("/mail", sendMail)
				route.Get("/receipt", func(r *web.Request) *web.Response {
					if _, err := queue.Dispatch(r, SendReceipt{OrderID: 1}); err != nil {
						return web.Fail(err)
					}
					return web.Text("queued")
				})
				route.Get("/redirect", func(*web.Request) *web.Response { return web.Redirect("/orders/1") })
				route.Get("/health-check", func(*web.Request) *web.Response { return web.Text("ok") })
				route.Get("/livewire/update", func(*web.Request) *web.Response { return web.Text("ignored") })
			},
		},
	}, with...)
}

func showOrder(r *web.Request) *web.Response {
	id, err := r.PathInt("order")
	if err != nil {
		return web.Fail(err)
	}
	order, err := model.Find[Order](r, id)
	if err != nil {
		return web.Fail(err)
	}
	total, err := cache.Remember(r, "orders.total", time.Minute, func(ctx context.Context) (int64, error) {
		return db.Table("orders").Sum[int64](ctx, "total")
	})
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"order": order, "total": total, "secret": "s3cret"})
}

func placeOrder(r *web.Request) *web.Response {
	input, err := r.JSON[struct {
		Total int64 `json:"total"`
	}]()
	if err != nil {
		return web.Fail(err)
	}
	order := Order{Total: input.Total}
	if err := model.Create(r, &order); err != nil {
		return web.Fail(err)
	}
	order.Total++
	if err := model.Save(r, &order); err != nil {
		return web.Fail(err)
	}
	if err := event.Dispatch(r, OrderPlaced{OrderID: order.ID}); err != nil {
		return web.Fail(err)
	}

	return web.JSON(order).WithStatus(http.StatusCreated)
}

func rates(r *web.Request) *web.Response {
	res, err := httpclient.Get(r, "https://api.example.com/rates?key=secret")
	if err != nil {
		return web.Fail(err)
	}

	return web.Text(res.Text())
}

func sendMail(r *web.Request) *web.Response {
	email := &mail.Email{
		From:    mail.Addr("shop@example.com", "Shop"),
		To:      []mail.Address{mail.Addr("taylor@example.com", "Taylor"), mail.Addr("abigail@example.com")},
		Subject: "Your receipt",
		HTML:    "<p>Thanks for your order.</p>",
		Text:    "Thanks for your order.",
	}
	if err := mail.Use("").SendEmail(r, email); err != nil {
		return web.Fail(err)
	}

	return web.Text("sent")
}

// entries returns the stored entries of type t.
func entries(t testing.TB, client *laraveltest.Client, query telescope.Query) []telescope.StoredEntry {
	t.Helper()
	found, err := telescope.Entries(client.Context(), query)
	if err != nil {
		t.Fatal(err)
	}

	return found
}

// tagsOf returns the tags of the stored entry.
func tagsOf(t testing.TB, client *laraveltest.Client, entry telescope.StoredEntry) []string {
	t.Helper()
	found, err := telescope.Find(client.Context(), entry.ID)
	if err != nil {
		t.Fatal(err)
	}

	return found.Tags
}

// only returns the single stored entry of type et, failing otherwise.
func only(t testing.TB, client *laraveltest.Client, et telescope.EntryType) telescope.StoredEntry {
	t.Helper()
	found := entries(t, client, telescope.Query{Type: et})
	if len(found) != 1 {
		t.Fatalf("got %d %s entries, want 1: %+v", len(found), et, found)
	}

	return found[0]
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
