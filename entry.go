package telescope

import (
	"os"
	"slices"
	"time"

	"go.laravel.com/str"
)

// EntryType is the kind of an entry, as laravel/telescope's EntryType names
// it. It is stored in telescope_entries.type.
type EntryType string

// The entry types. Laravel for Go has nothing for the batch, dump, gate,
// notification, redis, and view watchers to watch, so no entries of those
// types are recorded, and the dashboard shows those watchers as off.
const (
	TypeBatch         EntryType = "batch"
	TypeCache         EntryType = "cache"
	TypeClientRequest EntryType = "client_request"
	TypeCommand       EntryType = "command"
	TypeDump          EntryType = "dump"
	TypeEvent         EntryType = "event"
	TypeException     EntryType = "exception"
	TypeGate          EntryType = "gate"
	TypeJob           EntryType = "job"
	TypeLog           EntryType = "log"
	TypeMail          EntryType = "mail"
	TypeModel         EntryType = "model"
	TypeNotification  EntryType = "notification"
	TypeQuery         EntryType = "query"
	TypeRedis         EntryType = "redis"
	TypeRequest       EntryType = "request"
	TypeScheduledTask EntryType = "schedule"
	TypeView          EntryType = "view"
)

// EntryTypes returns every entry type.
func EntryTypes() []EntryType {
	return []EntryType{
		TypeBatch, TypeCache, TypeClientRequest, TypeCommand, TypeDump, TypeEvent,
		TypeException, TypeGate, TypeJob, TypeLog, TypeMail, TypeModel,
		TypeNotification, TypeQuery, TypeRedis, TypeRequest, TypeScheduledTask, TypeView,
	}
}

// Entry is one thing a watcher recorded, such as a request or a query,
// before it's stored. Filters and taggers receive it, as they receive
// IncomingEntry in laravel/telescope.
type Entry struct {
	// UUID identifies the entry: an ordered UUID, so later entries sort
	// after earlier ones.
	UUID string
	// BatchID groups the entries recorded during one request, command,
	// job, or scheduled task. It's set when the batch is stored.
	BatchID string
	// Type is the entry's type.
	Type EntryType
	// FamilyHash groups entries of one kind, such as occurrences of the same
	// exception, or runs of the same query.
	FamilyHash string
	// Content is what the dashboard shows. Its keys are laravel/telescope's.
	Content map[string]any
	// Tags are searchable labels, such as Auth:1 or slow.
	Tags []string
	// RecordedAt is when the entry was recorded.
	RecordedAt time.Time

	// reportable marks an exception entry for a reported error.
	reportable bool
	// monitored is set before the filters run, when a tag of the entry is
	// monitored.
	monitored bool
}

var hostname = func() string {
	name, err := os.Hostname()
	if err != nil {
		return "localhost"
	}

	return name
}()

// newEntry returns an entry of type t with content, recorded at now.
func newEntry(t EntryType, content map[string]any, now time.Time) *Entry {
	content["hostname"] = hostname

	return &Entry{UUID: str.UUID7(), Type: t, Content: content, RecordedAt: now}
}

// AddTags adds tags to the entry, skipping those it has.
func (e *Entry) AddTags(tags ...string) {
	for _, tag := range tags {
		if tag != "" && !slices.Contains(e.Tags, tag) {
			e.Tags = append(e.Tags, tag)
		}
	}
}

// IsRequest reports whether the entry is a request.
func (e *Entry) IsRequest() bool { return e.Type == TypeRequest }

// IsFailedRequest reports whether the entry is a request that answered
// with a 5xx status.
func (e *Entry) IsFailedRequest() bool {
	status, _ := e.Content["response_status"].(int)

	return e.Type == TypeRequest && status >= 500
}

// IsQuery reports whether the entry is a query.
func (e *Entry) IsQuery() bool { return e.Type == TypeQuery }

// IsSlowQuery reports whether the entry is a query that ran longer than
// the query watcher's Slow.
func (e *Entry) IsSlowQuery() bool {
	slow, _ := e.Content["slow"].(bool)

	return e.Type == TypeQuery && slow
}

// IsEvent reports whether the entry is an event.
func (e *Entry) IsEvent() bool { return e.Type == TypeEvent }

// IsCache reports whether the entry is a cache operation.
func (e *Entry) IsCache() bool { return e.Type == TypeCache }

// IsFailedJob reports whether the entry is a job that failed.
func (e *Entry) IsFailedJob() bool {
	return e.Type == TypeJob && e.Content["status"] == "failed"
}

// IsException reports whether the entry is an exception.
func (e *Entry) IsException() bool { return e.Type == TypeException }

// IsReportableException reports whether the entry is an exception that the
// application reported.
func (e *Entry) IsReportableException() bool { return e.Type == TypeException && e.reportable }

// IsLog reports whether the entry is a log line.
func (e *Entry) IsLog() bool { return e.Type == TypeLog }

// IsScheduledTask reports whether the entry is a scheduled task.
func (e *Entry) IsScheduledTask() bool { return e.Type == TypeScheduledTask }

// IsClientRequest reports whether the entry is an outgoing HTTP request.
func (e *Entry) IsClientRequest() bool { return e.Type == TypeClientRequest }

// HasMonitoredTag reports whether one of the entry's tags is monitored from
// the dashboard.
func (e *Entry) HasMonitoredTag() bool { return e.monitored }
