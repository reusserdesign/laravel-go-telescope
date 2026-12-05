package telescope

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	"go.laravel.com/db"
)

// The tables, which take laravel/telescope's names.
const (
	entriesTable    = "telescope_entries"
	tagsTable       = "telescope_entries_tags"
	monitoringTable = "telescope_monitoring"
)

// ErrEntryNotFound is returned for an entry that isn't stored.
var ErrEntryNotFound = errors.New("telescope: the entry isn't stored")

// StoredEntry is an entry as it's stored, which the dashboard's API returns,
// as laravel/telescope's EntryResult does.
type StoredEntry struct {
	ID         string         `json:"id"`
	Sequence   *int64         `json:"sequence"`
	BatchID    string         `json:"batch_id"`
	Type       EntryType      `json:"type"`
	Content    map[string]any `json:"content"`
	Tags       []string       `json:"tags"`
	FamilyHash *string        `json:"family_hash"`
	CreatedAt  string         `json:"created_at"`
}

// Query selects stored entries, as laravel/telescope's EntryQueryOptions do.
type Query struct {
	// Type selects entries of one type, or every type when empty.
	Type EntryType
	// BatchID selects the entries of one batch.
	BatchID string
	// Tag selects entries with any of these comma-separated tags.
	Tag string
	// FamilyHash selects entries of one family, such as an exception's
	// occurrences.
	FamilyHash string
	// Before selects entries stored before the entry with this sequence.
	Before int64
	// UUIDs selects the entries with these IDs.
	UUIDs []string
	// Limit is how many entries are returned at most: 50 unless set, and
	// every one when negative.
	Limit int
}

// row is a row of telescope_entries.
type row struct {
	Sequence   int64
	UUID       string
	BatchID    string
	FamilyHash *string
	Type       string
	Content    string
	CreatedAt  *time.Time
}

func (r row) result(tags []string, withSequence bool) StoredEntry {
	var content map[string]any
	_ = json.Unmarshal([]byte(r.Content), &content)
	if content == nil {
		content = map[string]any{}
	}
	if tags == nil {
		tags = []string{}
	}
	entry := StoredEntry{
		ID:         r.UUID,
		BatchID:    r.BatchID,
		Type:       EntryType(r.Type),
		Content:    content,
		Tags:       tags,
		FamilyHash: r.FamilyHash,
	}
	if withSequence {
		sequence := r.Sequence
		entry.Sequence = &sequence
	}
	if r.CreatedAt != nil {
		entry.CreatedAt = r.CreatedAt.UTC().Format(time.DateTime)
	}

	return entry
}

// repository reads and writes the entries, as laravel/telescope's
// DatabaseEntriesRepository does.
type repository struct {
	connection string
	chunk      int
}

// repo returns the repository of ctx's application.
func repo(ctx context.Context) repository {
	in := from(ctx)

	return repository{connection: in.cfg.Connection, chunk: in.cfg.Chunk}
}

func (r repository) on(ctx context.Context) context.Context {
	if r.connection != "" {
		return db.Connection(ctx, r.connection)
	}

	return ctx
}

func (r repository) table(name string) *db.Query {
	return db.Table(name)
}

// store inserts entries and their tags. An exception hides its earlier
// occurrences from the index and counts them.
func (r repository) store(ctx context.Context, entries []*Entry) error {
	ctx = r.on(ctx)
	var rows []db.Values
	for _, e := range entries {
		if e.Type == TypeException {
			if err := r.prepareException(ctx, e); err != nil {
				return err
			}
		}
		content, err := json.Marshal(e.Content)
		if err != nil {
			return err
		}
		var family any
		if e.FamilyHash != "" {
			family = e.FamilyHash
		}
		rows = append(rows, db.Values{
			"uuid":                    e.UUID,
			"batch_id":                e.BatchID,
			"family_hash":             family,
			"should_display_on_index": true,
			"type":                    string(e.Type),
			"content":                 string(content),
			"created_at":              e.RecordedAt.UTC(),
		})
		if len(rows) >= r.chunk {
			if err := r.table(entriesTable).Insert(ctx, rows...); err != nil {
				return err
			}
			rows = nil
		}
	}
	if len(rows) > 0 {
		if err := r.table(entriesTable).Insert(ctx, rows...); err != nil {
			return err
		}
	}

	var tags []db.Values
	for _, e := range entries {
		for _, tag := range e.Tags {
			tags = append(tags, db.Values{"entry_uuid": e.UUID, "tag": tag})
			if len(tags) >= r.chunk {
				if _, err := r.table(tagsTable).InsertOrIgnore(ctx, tags...); err != nil {
					return err
				}
				tags = nil
			}
		}
	}
	if len(tags) > 0 {
		if _, err := r.table(tagsTable).InsertOrIgnore(ctx, tags...); err != nil {
			return err
		}
	}

	return nil
}

// prepareException counts the earlier occurrences of the exception e, and
// hides them from the index, so it shows only the latest.
func (r repository) prepareException(ctx context.Context, e *Entry) error {
	if e.FamilyHash == "" {
		sum := md5.Sum([]byte(e.UUID))
		e.FamilyHash = hex.EncodeToString(sum[:])
	}
	family := r.table(entriesTable).WhereEq("type", string(TypeException)).WhereEq("family_hash", e.FamilyHash)
	occurrences, err := family.Count(ctx)
	if err != nil {
		return err
	}
	_, err = r.table(entriesTable).
		WhereEq("type", string(TypeException)).
		WhereEq("family_hash", e.FamilyHash).
		WhereEq("should_display_on_index", true).
		Update(ctx, db.Values{"should_display_on_index": false})
	e.Content["occurrences"] = occurrences + 1

	return err
}

// find returns the entry with id, or the latest whose ID starts with id
// when id is a shorter hexadecimal prefix, with its tags.
func (r repository) find(ctx context.Context, id string) (StoredEntry, error) {
	ctx = r.on(ctx)
	q := r.table(entriesTable)
	if len(id) < 36 && isHex(id) && id != "" {
		q = q.WhereLike("uuid", id+"%", true).OrderByDesc("sequence")
	} else {
		q = q.WhereEq("uuid", id)
	}
	found, err := q.First[row](ctx)
	if db.IsNotFound(err) {
		return StoredEntry{}, ErrEntryNotFound
	}
	if err != nil {
		return StoredEntry{}, err
	}
	tags, err := r.table(tagsTable).WhereEq("entry_uuid", found.UUID).OrderBy("tag").Pluck[string](ctx, "tag")
	if err != nil {
		return StoredEntry{}, err
	}

	return found.result(tags, false), nil
}

func isHex(s string) bool {
	return strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

// get returns the entries query selects, latest first.
func (r repository) get(ctx context.Context, query Query) ([]StoredEntry, error) {
	ctx = r.on(ctx)
	q := r.table(entriesTable).Select("sequence", "uuid", "batch_id", "family_hash", "type", "content", "created_at")
	if query.Type != "" {
		q = q.WhereEq("type", string(query.Type))
	}
	if query.BatchID != "" {
		q = q.WhereEq("batch_id", query.BatchID)
	}
	if query.Tag != "" {
		var tags []string
		for tag := range strings.SplitSeq(query.Tag, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				tags = append(tags, tag)
			}
		}
		if len(tags) > 0 {
			q = q.WhereIn("uuid", r.table(tagsTable).Select("entry_uuid").WhereIn("tag", tags))
		}
	}
	if query.FamilyHash != "" {
		q = q.WhereEq("family_hash", query.FamilyHash)
	}
	if query.Before > 0 {
		q = q.WhereLt("sequence", query.Before)
	}
	if len(query.UUIDs) > 0 {
		q = q.WhereIn("uuid", query.UUIDs)
	}
	if query.FamilyHash == "" && query.Tag == "" && query.BatchID == "" {
		q = q.WhereEq("should_display_on_index", true)
	}
	limit := query.Limit
	if limit == 0 {
		limit = 50
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	rows, err := q.OrderByDesc("sequence").Get[row](ctx)
	if err != nil {
		return nil, err
	}
	entries := make([]StoredEntry, 0, len(rows))
	for _, found := range rows {
		entries = append(entries, found.result(nil, true))
	}

	return entries, nil
}

// update merges changes into the content of the entry with id.
func (r repository) update(ctx context.Context, id string, changes map[string]any) error {
	ctx = r.on(ctx)
	found, err := r.table(entriesTable).WhereEq("uuid", id).First[row](ctx)
	if err != nil {
		return err
	}
	var content map[string]any
	_ = json.Unmarshal([]byte(found.Content), &content)
	if content == nil {
		content = map[string]any{}
	}
	for key, value := range changes {
		content[key] = value
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return err
	}
	_, err = r.table(entriesTable).WhereEq("uuid", id).Update(ctx, db.Values{"content": string(encoded)})

	return err
}

// monitoring returns the monitored tags.
func monitoring(ctx context.Context, connection string) ([]string, error) {
	r := repository{connection: connection}

	return r.table(monitoringTable).OrderBy("tag").Pluck[string](r.on(ctx), "tag")
}

// monitor starts monitoring tags.
func (r repository) monitor(ctx context.Context, tags ...string) error {
	rows := make([]db.Values, 0, len(tags))
	for _, tag := range tags {
		if tag = strings.TrimSpace(tag); tag != "" {
			rows = append(rows, db.Values{"tag": tag})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	_, err := r.table(monitoringTable).InsertOrIgnore(r.on(ctx), rows...)

	return err
}

// stopMonitoring stops monitoring tags.
func (r repository) stopMonitoring(ctx context.Context, tags ...string) error {
	_, err := r.table(monitoringTable).WhereIn("tag", tags).Delete(r.on(ctx))

	return err
}

// prune deletes the entries stored before before, but exceptions when
// keepExceptions is set, a chunk at a time, and returns how many it deleted.
func (r repository) prune(ctx context.Context, before time.Time, keepExceptions bool) (int64, error) {
	return r.deleteEntries(ctx, func(q *db.Query) *db.Query {
		q = q.WhereLt("created_at", before.UTC())
		if keepExceptions {
			q = q.WhereNe("type", string(TypeException))
		}

		return q
	})
}

// clear deletes every entry and monitored tag.
func (r repository) clear(ctx context.Context) error {
	if _, err := r.deleteEntries(ctx, func(q *db.Query) *db.Query { return q }); err != nil {
		return err
	}
	_, err := r.table(monitoringTable).WhereNotNull("tag").Delete(r.on(ctx))

	return err
}

// deleteEntries deletes the entries scope selects, and their tags, a chunk
// at a time.
func (r repository) deleteEntries(ctx context.Context, scope func(q *db.Query) *db.Query) (int64, error) {
	ctx = r.on(ctx)
	var total int64
	for {
		uuids, err := scope(r.table(entriesTable)).OrderBy("sequence").Limit(r.chunk).Pluck[string](ctx, "uuid")
		if err != nil || len(uuids) == 0 {
			return total, err
		}
		if _, err := r.table(tagsTable).WhereIn("entry_uuid", uuids).Delete(ctx); err != nil {
			return total, err
		}
		deleted, err := r.table(entriesTable).WhereIn("uuid", uuids).Delete(ctx)
		if err != nil {
			return total, err
		}
		total += deleted
		if len(uuids) < r.chunk {
			return total, nil
		}
	}
}

// Entries returns the stored entries query selects, latest first, from the
// application ctx carries, as the dashboard lists them.
func Entries(ctx context.Context, query Query) ([]StoredEntry, error) {
	return repo(ctx).get(own(ctx), query)
}

// Find returns the stored entry with id, with its tags.
func Find(ctx context.Context, id string) (StoredEntry, error) {
	return repo(ctx).find(own(ctx), id)
}

// Monitoring returns the tags monitored from the dashboard.
func Monitoring(ctx context.Context) ([]string, error) {
	return monitoring(own(ctx), from(ctx).cfg.Connection)
}
