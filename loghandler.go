package telescope

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// logHandler sees every log record of the application before its own
// handler does. Laravel for Go logs its own activity, such as each query,
// cache operation, outgoing request, and email, at the debug level, and
// each reported error at the error level, so the handler turns those lines
// into entries, as laravel/telescope's watchers turn Laravel's events into
// entries. It asks for debug records whatever LOG_LEVEL is, and passes on
// only those the application's handler wants.
type logHandler struct {
	next   slog.Handler
	in     *instance
	attrs  []slog.Attr
	groups []string
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return !isOwn(ctx) || h.next.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	if !isOwn(ctx) {
		h.observe(ctx, r)
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}

	return h.next.Handle(ctx, r)
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.next = h.next.WithAttrs(attrs)
	prefix := strings.Join(h.groups, ".")
	clone.attrs = append([]slog.Attr(nil), h.attrs...)
	for _, a := range attrs {
		if prefix != "" {
			a.Key = prefix + "." + a.Key
		}
		clone.attrs = append(clone.attrs, a)
	}

	return &clone
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	clone := *h
	clone.next = h.next.WithGroup(name)
	clone.groups = append(append([]string(nil), h.groups...), name)

	return &clone
}

// line is a log record's message, level, and attributes.
type line struct {
	message string
	level   slog.Level
	attrs   map[string]slog.Value
	order   []string
}

func (l line) has(keys ...string) bool {
	for _, key := range keys {
		if _, ok := l.attrs[key]; !ok {
			return false
		}
	}

	return true
}

func (l line) string(key string) string {
	v, ok := l.attrs[key]
	if !ok {
		return ""
	}

	return v.Resolve().String()
}

func (l line) float(key string) float64 {
	v, ok := l.attrs[key]
	if !ok {
		return 0
	}
	switch v = v.Resolve(); v.Kind() {
	case slog.KindFloat64:
		return v.Float64()
	case slog.KindInt64:
		return float64(v.Int64())
	case slog.KindUint64:
		return float64(v.Uint64())
	case slog.KindDuration:
		return float64(v.Duration().Microseconds()) / 1000
	}
	f, _ := strconv.ParseFloat(v.String(), 64)

	return f
}

// context returns the line's attributes as the log entry's context.
func (l line) context() map[string]any {
	context := make(map[string]any, len(l.order))
	for _, key := range l.order {
		context[key] = valueOf(l.attrs[key])
	}

	return context
}

func valueOf(v slog.Value) any {
	switch v = v.Resolve(); v.Kind() {
	case slog.KindGroup:
		group := map[string]any{}
		for _, a := range v.Group() {
			group[a.Key] = valueOf(a.Value)
		}

		return group
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return err.Error()
		}
		if s, ok := v.Any().(fmt.Stringer); ok {
			return s.String()
		}

		return v.Any()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339Nano)
	case slog.KindDuration:
		return v.Duration().String()
	}

	return v.Any()
}

func (h *logHandler) readLine(r slog.Record) line {
	l := line{message: r.Message, level: r.Level, attrs: map[string]slog.Value{}}
	add := func(key string, v slog.Value) {
		if _, seen := l.attrs[key]; !seen {
			l.order = append(l.order, key)
		}
		l.attrs[key] = v
	}
	for _, a := range h.attrs {
		add(a.Key, a.Value)
	}
	prefix := strings.Join(h.groups, ".")
	r.Attrs(func(a slog.Attr) bool {
		key := a.Key
		if prefix != "" {
			key = prefix + "." + key
		}
		add(key, a.Value)

		return true
	})

	return l
}

// clientLine matches the line Laravel logs for each outgoing request, such
// as "GET https://api.example.com/rates 200", or "... failed".
var clientLine = regexp.MustCompile(`^([A-Z]+) (https?://\S+) (\d{3}|failed)$`)

// observe records the entry that the record stands for, if any. A watcher
// must never break the application's logging, so a panic is dropped.
func (h *logHandler) observe(ctx context.Context, r slog.Record) {
	in := h.in
	defer func() { _ = recover() }()
	l := h.readLine(r)
	at := now(ctx)
	w := &in.cfg.Watchers

	switch {
	case l.message == "query" && l.has("sql", "duration_ms"):
		if w.Query.Enabled && !in.listening.Load() {
			in.record(ctx, queryEntry(l.string("sql"), l.float("duration_ms"), l.string("dialect"), "", w.Query.Slow, at))
		}
	case strings.HasPrefix(l.message, "cache ") && l.has("store"):
		if w.Cache.Enabled {
			if e := in.cacheEntry(l, at); e != nil {
				in.record(ctx, e)
			}
		}
	case l.message == "mail sent" && l.has("mailer", "id"),
		l.message == "mail logged" && l.has("id", "subject"),
		l.message == "mail logged html" && l.has("id", "html"):
		if w.Mail.Enabled {
			in.recordMail(ctx, l, at)
		}
	case l.message == "command finished" && l.has("exit_code"):
		in.finishCommand(ctx, l, at)
	case l.level >= slog.LevelError && l.has("type"):
		if w.Exception.Enabled {
			in.record(ctx, exceptionEntry(l, at))
		}
	case clientLine.MatchString(l.message) && l.has("duration_ms"):
		if w.ClientRequest.Enabled {
			if e := in.clientRequestEntry(l, at); e != nil {
				in.record(ctx, e)
			}
		}
	case isRequestLine(l):
		// The request watcher's middleware records requests.
	case w.Log.Enabled && l.level >= w.Log.Level:
		in.record(ctx, newEntry(TypeLog, map[string]any{
			"level":   levelName(l.level),
			"message": l.message,
			"context": l.context(),
		}, at))
	}
}

// isRequestLine reports whether l is the line Laravel logs for each request
// it answers, such as "GET /users/7 200".
func isRequestLine(l line) bool {
	if !l.has("status", "duration_ms") {
		return false
	}
	method, rest, _ := strings.Cut(l.message, " ")

	return method != "" && strings.ToUpper(method) == method && strings.HasPrefix(rest, "/")
}

// levelName is the PSR-3 name of level, which the dashboard shows.
func levelName(level slog.Level) string {
	switch {
	case level >= slog.LevelError+4:
		return "critical"
	case level >= slog.LevelError:
		return "error"
	case level >= slog.LevelWarn:
		return "warning"
	case level >= slog.LevelInfo:
		return "info"
	}

	return "debug"
}

// queryEntry records a query that took ms milliseconds, as
// laravel/telescope's query watcher does. Laravel for Go keeps bound values
// out of what it logs and tells listeners, so the SQL has its placeholders.
func queryEntry(sql string, ms float64, driver, connection string, slow time.Duration, at time.Time) *Entry {
	isSlow := slow > 0 && ms >= float64(slow.Microseconds())/1000
	sum := md5.Sum([]byte(sql))
	if connection == "" {
		connection = "default"
	}
	e := newEntry(TypeQuery, map[string]any{
		"connection": connection,
		"driver":     driver,
		"bindings":   []any{},
		"sql":        sql,
		"time":       strconv.FormatFloat(ms, 'f', 2, 64),
		"slow":       isSlow,
		"file":       nil,
		"line":       nil,
		"hash":       hex.EncodeToString(sum[:]),
	}, at)
	e.FamilyHash = hex.EncodeToString(sum[:])
	if isSlow {
		e.AddTags("slow")
	}

	return e
}

// ignoredCacheKeys are the keys laravel/telescope never records, and those
// Laravel for Go keeps for itself.
var ignoredCacheKeys = []string{"illuminate:queue:restart", "framework/schedule*", "laravel:reverb:restart", "telescope:*", "laravel:*"}

func (in *instance) cacheEntry(l line, at time.Time) *Entry {
	key := l.string("key")
	if key == "" || matchesAny(ignoredCacheKeys, key) || matchesAny(in.cfg.Watchers.Cache.Ignore, key) {
		return nil
	}
	kind := map[string]string{
		"cache hit":       "hit",
		"cache missed":    "missed",
		"cache written":   "set",
		"cache forgotten": "forget",
	}[l.message]
	if kind == "" {
		return nil
	}

	// Laravel for Go keeps cached values out of its logs, so the entry has
	// none.
	return newEntry(TypeCache, map[string]any{"type": kind, "key": key}, at)
}

func (in *instance) clientRequestEntry(l line, at time.Time) *Entry {
	parts := clientLine.FindStringSubmatch(l.message)
	u, err := url.Parse(parts[2])
	if err != nil {
		return nil
	}
	for _, host := range in.cfg.Watchers.ClientRequest.IgnoreHosts {
		if u.Hostname() == host {
			return nil
		}
	}
	content := map[string]any{
		"method":   parts[1],
		"uri":      parts[2],
		"headers":  map[string]any{},
		"payload":  map[string]any{},
		"duration": math.Floor(l.float("duration_ms")),
	}
	if parts[3] != "failed" {
		status, _ := strconv.Atoi(parts[3])
		content["response_status"] = status
		content["response_headers"] = map[string]any{}
		// Laravel for Go keeps response bodies out of its logs.
		content["response"] = "HTML Response"
	} else if reason := l.string("error"); reason != "" {
		content["error"] = reason
	}
	e := newEntry(TypeClientRequest, content, at)
	e.AddTags(u.Hostname())

	return e
}

// recordMail fills in the mail entry of the email the line is about. The
// log mailer, MAIL_MAILER=log, logs each email's addresses, subject, and
// bodies, and every mailer logs the mailable it sent.
func (in *instance) recordMail(ctx context.Context, l line, at time.Time) {
	id := l.string("id")
	b := in.batchFor(ctx)
	b.mu.Lock()
	if b.mails == nil {
		b.mails = map[string]*Entry{}
	}
	e, known := b.mails[id]
	if !known {
		e = newEntry(TypeMail, map[string]any{
			"mailable": "",
			"queued":   false,
			"from":     map[string]any{},
			"replyTo":  nil,
			"to":       map[string]any{},
			"cc":       nil,
			"bcc":      nil,
			"subject":  "",
			"html":     "",
			"raw":      "",
		}, at)
		b.mails[id] = e
	}
	c := e.Content
	switch l.message {
	case "mail sent":
		c["mailable"] = l.string("mailable")
		c["mailer"] = l.string("mailer")
	case "mail logged":
		c["from"] = addresses(l.string("from"))
		c["to"] = addresses(l.string("to"))
		c["cc"] = nilIfEmpty(addresses(l.string("cc")))
		c["bcc"] = nilIfEmpty(addresses(l.string("bcc")))
		c["subject"] = l.string("subject")
		if c["html"] == "" {
			c["html"] = l.string("text")
		}
		for _, field := range []string{"to", "cc", "bcc"} {
			if list, ok := c[field].(map[string]any); ok {
				for address := range list {
					e.AddTags(address)
				}
			}
		}
	case "mail logged html":
		c["html"] = l.string("html")
	}
	c["raw"] = rawEmail(c)
	b.mu.Unlock()
	if !known {
		b.noteUser(ctx)
		b.add(e)
	}
}

// addresses parses a list of addresses, such as `"Taylor" <t@example.com>,
// b@example.com`, into a map of address to name, as laravel/telescope
// stores them.
func addresses(list string) map[string]any {
	parsed := map[string]any{}
	for part := range strings.SplitSeq(list, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, address := "", part
		if open := strings.LastIndex(part, "<"); open >= 0 && strings.HasSuffix(part, ">") {
			name = strings.Trim(strings.TrimSpace(part[:open]), `"`)
			address = part[open+1 : len(part)-1]
		}
		if name == "" {
			parsed[address] = nil
		} else {
			parsed[address] = name
		}
	}

	return parsed
}

func nilIfEmpty(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}

	return m
}

// rawEmail writes the email the entry records as a message, for the
// dashboard's .eml download.
func rawEmail(c map[string]any) string {
	var b strings.Builder
	header := func(name string, list any) {
		m, ok := list.(map[string]any)
		if !ok || len(m) == 0 {
			return
		}
		var parts []string
		for address, name := range m {
			if name == nil {
				parts = append(parts, address)
			} else {
				parts = append(parts, fmt.Sprintf("%q <%s>", name, address))
			}
		}
		b.WriteString(name + ": " + strings.Join(parts, ", ") + "\r\n")
	}
	header("From", c["from"])
	header("To", c["to"])
	header("Cc", c["cc"])
	header("Bcc", c["bcc"])
	fmt.Fprintf(&b, "Subject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n%s", c["subject"], c["html"])

	return b.String()
}

// locationLine splits a location, such as /srv/app/handlers/orders.go:42.
var locationLine = regexp.MustCompile(`^(.*):(\d+)$`)

// stackLine matches the file lines of a goroutine's stack.
var stackLine = regexp.MustCompile(`^\s+(\S+\.go):(\d+)`)

// exceptionEntry records a reported error. Laravel logs each one with the
// error's Go type, the file and line that failed, and a panic's stack.
func exceptionEntry(l line, at time.Time) *Entry {
	file, lineNumber := "", 0
	if parts := locationLine.FindStringSubmatch(l.string("location")); parts != nil {
		file = parts[1]
		lineNumber, _ = strconv.Atoi(parts[2])
	}
	trace := []map[string]any{}
	if stack := l.string("stack"); stack != "" {
		for frame := range strings.SplitSeq(stack, "\n") {
			if parts := stackLine.FindStringSubmatch(frame); parts != nil {
				n, _ := strconv.Atoi(parts[2])
				trace = append(trace, map[string]any{"file": parts[1], "line": n})
			}
		}
	}
	context := l.context()
	for _, key := range []string{"type", "location", "stack"} {
		delete(context, key)
	}
	var shown any = context
	if len(context) == 0 {
		shown = nil
	}
	e := newEntry(TypeException, map[string]any{
		"class":        l.string("type"),
		"file":         file,
		"line":         lineNumber,
		"message":      l.message,
		"context":      shown,
		"trace":        trace,
		"line_preview": linePreview(file, lineNumber),
	}, at)
	e.reportable = true
	sum := md5.Sum([]byte(file + strconv.Itoa(lineNumber)))
	e.FamilyHash = hex.EncodeToString(sum[:])

	return e
}

// linePreview returns the lines around line of file, by line number, as
// laravel/telescope's ExceptionContext does, or none when the file isn't on
// this machine.
func linePreview(file string, line int) map[string]string {
	preview := map[string]string{}
	if file == "" || line <= 0 {
		return preview
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return preview
	}
	lines := strings.Split(string(data), "\n")
	for i := max(line-10, 0); i < min(line+10, len(lines)); i++ {
		preview[strconv.Itoa(i+1)] = lines[i]
	}

	return preview
}
