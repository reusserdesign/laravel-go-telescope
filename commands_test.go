package telescope_test

import (
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"

	telescope "github.com/reusserdesign/laravel-go-telescope"
)

func TestPruneDeletesOldEntries(t *testing.T) {
	client := newApp(t)
	client.Get("/fail").AssertStatus(500)
	client.Travel(48 * time.Hour)
	client.Get("/health-check").AssertOK()

	client.Command("telescope:prune --keep-exceptions").AssertSuccessful().AssertErrorOutputContains("1 entries pruned.")
	if found := entries(t, client, telescope.Query{Type: telescope.TypeException}); len(found) != 1 {
		t.Errorf("got %d exceptions, want the kept one", len(found))
	}

	client.Command("telescope:prune --hours=1").AssertSuccessful().AssertErrorOutputContains("1 entries pruned.")
	found := entries(t, client, telescope.Query{Type: telescope.TypeRequest})
	if len(found) != 1 || found[0].Content["uri"] != "/health-check" {
		t.Errorf("got %v, want only the recent request", found)
	}
	if found := entries(t, client, telescope.Query{Type: telescope.TypeException}); len(found) != 0 {
		t.Errorf("got %d exceptions, want none", len(found))
	}
}

func TestClearDeletesEverything(t *testing.T) {
	client := newApp(t)
	client.Get("/health-check").AssertOK()
	if err := db.Table("telescope_monitoring").Insert(client.Context(), db.Values{"tag": "slow"}); err != nil {
		t.Fatal(err)
	}

	client.Command("telescope:clear").AssertSuccessful().AssertErrorOutputContains("Telescope entries cleared!")

	// Only the command itself is recorded, after it cleared the rest.
	command := only(t, client, telescope.TypeCommand)
	if command.Content["command"] != "telescope:clear" {
		t.Errorf("command = %v", command.Content)
	}
	client.AssertDatabaseCount("telescope_entries", 1)
	client.AssertDatabaseEmpty("telescope_monitoring")
}

func TestPauseAndResume(t *testing.T) {
	client := newApp(t)

	client.Command("telescope:pause").AssertSuccessful().AssertErrorOutputContains("Telescope watchers paused successfully.")
	client.Get("/health-check").AssertOK()
	if found := entries(t, client, telescope.Query{Type: telescope.TypeRequest}); len(found) != 0 {
		t.Fatalf("got %d requests while paused", len(found))
	}

	client.Command("telescope:resume").AssertSuccessful().AssertErrorOutputContains("Telescope watchers resumed successfully.")
	client.Get("/health-check").AssertOK()
	only(t, client, telescope.TypeRequest)
}

func TestListShowsTheLatestEntries(t *testing.T) {
	client := newApp(t)
	client.Get("/health-check").AssertOK()
	client.Get("/fail").AssertStatus(500)

	client.Command("telescope:list request").AssertSuccessful().
		AssertOutputContains("GET /fail 500").
		AssertOutputContains("GET /health-check 200").
		AssertErrorOutputContains("Showing 2 entries - No more entries")
	client.Command("telescope:list --json exception").AssertSuccessful().AssertOutputContains(`"class": "*errors.errorString"`)
	client.Command("telescope:list redis").AssertSuccessful().AssertErrorOutputContains("No entries found.")
	client.Command("telescope:list nonsense").AssertFailed()
	client.Command("telescope:list --limit=1").AssertSuccessful().AssertErrorOutputContains("Use --before=")
}

func TestInstallChecksTheTables(t *testing.T) {
	client := newApp(t)

	client.Command("telescope:install").AssertSuccessful().
		AssertErrorOutputContains("Telescope scaffolding installed successfully.").
		AssertErrorOutputContains("http://localhost/telescope")
}

func TestInstallSaysToMigrateWithoutTheTables(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{telescope.New()},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}))

	client.Command("telescope:install").AssertSuccessful().AssertErrorOutputContains("laravel migrate")
}
