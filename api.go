package telescope

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/web"
)

// status is what the dashboard says about a watcher: disabled, paused,
// off, or enabled, as laravel/telescope's EntryController says.
func (in *instance) status(r *web.Request, t EntryType) string {
	switch {
	case !in.cfg.Enabled:
		return "disabled"
	case paused(r):
		return "paused"
	case !in.cfg.Watchers.enabled(t):
		return "off"
	}

	return "enabled"
}

// queryOf reads the dashboard's list parameters: tag, before, take,
// family_hash, and batch_id from the query string, and uuids from the body.
func queryOf(r *web.Request, t EntryType) Query {
	values := r.URL.Query()
	q := Query{
		Type:       t,
		Tag:        blankUndefined(values.Get("tag")),
		FamilyHash: blankUndefined(values.Get("family_hash")),
		BatchID:    blankUndefined(values.Get("batch_id")),
	}
	q.Before, _ = strconv.ParseInt(values.Get("before"), 10, 64)
	if take, err := strconv.Atoi(values.Get("take")); err == nil && take != 0 {
		q.Limit = take
	}
	if body, err := r.JSON[struct {
		UUIDs []string `json:"uuids"`
	}](); err == nil {
		q.UUIDs = body.UUIDs
	}

	return q
}

// blankUndefined treats the text JavaScript sends for a missing value as
// none.
func blankUndefined(s string) string {
	if s == "undefined" || s == "null" {
		return ""
	}

	return s
}

// index answers the dashboard's list of entries of type t.
func index(t EntryType) web.Handler {
	return func(r *web.Request) *web.Response {
		in := from(r)
		entries := []StoredEntry{}
		if in.cfg.Watchers.enabled(t) {
			found, err := repo(r).get(r, queryOf(r, t))
			if err != nil {
				return web.Fail(err)
			}
			entries = found
		}

		return web.JSON(map[string]any{"entries": entries, "status": in.status(r, t)})
	}
}

// show answers an entry of type t, with the other entries of its batch.
func show(t EntryType) web.Handler {
	return func(r *web.Request) *web.Response {
		entry, batch, err := entryWithBatch(r, r.PathValue("telescopeEntryId"), "")
		if err != nil {
			return failure(err)
		}
		if entry.Type != t {
			return web.Abort(http.StatusNotFound)
		}

		return web.JSON(map[string]any{"entry": withAvatar(entry), "batch": batch})
	}
}

// showJob answers a job, with the entries of the batch it ran in, or null.
func showJob(r *web.Request) *web.Response {
	entry, err := repo(r).find(r, r.PathValue("telescopeEntryId"))
	if err != nil {
		return failure(err)
	}
	if entry.Type != TypeJob {
		return web.Abort(http.StatusNotFound)
	}
	var batch any
	if id, ok := entry.Content["updated_batch_id"].(string); ok && id != "" {
		entries, err := repo(r).get(r, Query{BatchID: id, Limit: -1})
		if err != nil {
			return web.Fail(err)
		}
		batch = entries
	}

	return web.JSON(map[string]any{"entry": entry, "batch": batch})
}

// entryWithBatch returns the entry with id and the entries of its batch.
func entryWithBatch(r *web.Request, id, _ string) (StoredEntry, []StoredEntry, error) {
	entry, err := repo(r).find(r, id)
	if err != nil {
		return StoredEntry{}, nil, err
	}
	batch, err := repo(r).get(r, Query{BatchID: entry.BatchID, Limit: -1})

	return entry, batch, err
}

// failure answers err, a missing entry with a 404.
func failure(err error) *web.Response {
	if errors.Is(err, ErrEntryNotFound) {
		return web.Abort(http.StatusNotFound)
	}

	return web.Fail(err)
}

// withAvatar adds the Gravatar of the entry's user, as laravel/telescope's
// Avatar does.
func withAvatar(entry StoredEntry) StoredEntry {
	user, ok := entry.Content["user"].(map[string]any)
	if !ok {
		return entry
	}
	email, _ := user["email"].(string)
	if email == "" {
		return entry
	}
	sum := md5.Sum([]byte(strings.ToLower(email)))
	user["avatar"] = "https://www.gravatar.com/avatar/" + hex.EncodeToString(sum[:]) + "?s=200"

	return entry
}

// resolveException marks an exception resolved when the body's resolved_at
// is now.
func resolveException(r *web.Request) *web.Response {
	id := r.PathValue("telescopeEntryId")
	entry, err := repo(r).find(r, id)
	if err != nil {
		return failure(err)
	}
	if entry.Type != TypeException {
		return web.Abort(http.StatusNotFound)
	}
	body, _ := r.JSON[struct {
		ResolvedAt string `json:"resolved_at"`
	}]()
	if body.ResolvedAt == "now" {
		resolved := now(r).Format(time.DateTime)
		if err := repo(r).update(r, entry.ID, map[string]any{"resolved_at": resolved}); err != nil {
			return web.Fail(err)
		}
	}
	entry, batch, err := entryWithBatch(r, entry.ID, "")
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]any{"entry": entry, "batch": batch})
}

// mailPreview answers an email's HTML, sandboxed.
func mailPreview(r *web.Request) *web.Response {
	entry, err := repo(r).find(r, r.PathValue("telescopeEntryId"))
	if err != nil {
		return failure(err)
	}
	html, _ := entry.Content["html"].(string)

	return web.HTML(html).
		WithHeader("Content-Type", "text/html; charset=UTF-8").
		WithHeader("Content-Security-Policy", "sandbox allow-popups allow-popups-to-escape-sandbox").
		WithHeader("X-Content-Type-Options", "nosniff")
}

// mailDownload answers an email as an .eml file.
func mailDownload(r *web.Request) *web.Response {
	id := r.PathValue("telescopeEntryId")
	entry, err := repo(r).find(r, id)
	if err != nil {
		return failure(err)
	}
	raw, _ := entry.Content["raw"].(string)

	return web.Text(raw).
		WithHeader("Content-Type", "message/rfc822").
		WithHeader("Content-Disposition", `attachment; filename="mail-`+entry.ID+`.eml"`)
}

// monitoredTags answers the monitored tags.
func monitoredTags(r *web.Request) *web.Response {
	tags, err := monitoring(r, from(r).cfg.Connection)
	if err != nil {
		return web.Fail(err)
	}
	if tags == nil {
		tags = []string{}
	}

	return web.JSON(map[string]any{"tags": tags})
}

type tagInput struct {
	Tag string `json:"tag"`
}

// monitorTag starts monitoring the body's tag.
func monitorTag(r *web.Request) *web.Response {
	input, err := r.Bind[tagInput]()
	if err != nil {
		return web.Fail(err)
	}
	if err := repo(r).monitor(r, input.Tag); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

// stopMonitoringTag stops monitoring the body's tag.
func stopMonitoringTag(r *web.Request) *web.Response {
	input, err := r.Bind[tagInput]()
	if err != nil {
		return web.Fail(err)
	}
	if err := repo(r).stopMonitoring(r, input.Tag); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

// toggleRecording pauses recording, or resumes it, for 30 days at most.
func toggleRecording(r *web.Request) *web.Response {
	if err := setPaused(r, !paused(r)); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

// clearEntries deletes every entry.
func clearEntries(r *web.Request) *web.Response {
	if err := repo(r).clear(r); err != nil {
		return web.Fail(err)
	}

	return web.NoContent()
}

// setPaused pauses recording, or resumes it.
func setPaused(ctx context.Context, pause bool) error {
	if pause {
		return cache.Put(ctx, pauseKey, true, 30*24*time.Hour)
	}

	return cache.Forget(ctx, pauseKey)
}
