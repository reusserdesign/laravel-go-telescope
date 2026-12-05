// Package migrations creates Telescope's tables, which take Laravel
// Telescope's names and columns: telescope_entries, telescope_entries_tags,
// and telescope_monitoring.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All are Telescope's migrations on the default database.
var All = On("")

// On returns Telescope's migrations, which create the tables on the named
// database connection, or the default database when connection is "", as
// TELESCOPE_DB_CONNECTION chooses. Register adds them to the application's.
func On(connection string) []db.Migration {
	return []db.Migration{
		{
			Name: "2026_12_04_000001_create_telescope_entries_table",
			Run: func(ctx context.Context) error {
				if connection != "" {
					ctx = db.Connection(ctx, connection)
				}

				return createEntriesTables(ctx)
			},
		},
	}
}

func createEntriesTables(ctx context.Context) error {
	err := schema.Create(ctx, "telescope_entries", func(table *schema.Blueprint) {
		table.BigIncrements("sequence")
		table.UUID("uuid")
		table.UUID("batch_id")
		table.String("family_hash").Nullable()
		table.Boolean("should_display_on_index").Default(true)
		table.String("type").Length(20)
		table.LongText("content")
		table.DateTime("created_at").Nullable()

		table.Unique("uuid")
		table.Index("batch_id")
		table.Index("family_hash")
		table.Index("created_at")
		table.Index("type", "should_display_on_index")
	})
	if err != nil {
		return err
	}

	err = schema.Create(ctx, "telescope_entries_tags", func(table *schema.Blueprint) {
		table.UUID("entry_uuid")
		table.String("tag")

		table.Primary("entry_uuid", "tag")
		table.Index("tag")

		table.Foreign("entry_uuid").References("telescope_entries", "uuid").CascadeOnDelete()
	})
	if err != nil {
		return err
	}

	return schema.Create(ctx, "telescope_monitoring", func(table *schema.Blueprint) {
		table.String("tag").Primary()
	})
}
