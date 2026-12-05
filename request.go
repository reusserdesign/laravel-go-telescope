package telescope

import (
	"encoding/json/v2"
	"math"
	"mime"
	"net/http"
	"net/url"
	"runtime/metrics"
	"slices"
	"strings"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/web"
)

// hidden replaces the values Telescope keeps out of what it records.
const hidden = "********"

// bodyPeek is how much of a request's body the request watcher reads.
const bodyPeek = 64 << 10

// watchRequests is the request watcher's middleware, first in the global
// stack. It records each request with what it answered, and gives the
// request a batch, which every entry recorded while it's served joins, and
// which is stored when it's answered.
type watchRequests struct{}

func (watchRequests) Handle(r *web.Request, next web.Next) *web.Response {
	in := from(r)
	if !in.approved(r) {
		return next(r.WithContext(own(r)))
	}

	started := time.Now()
	var raw []byte
	if peekable(r.Header.Get("Content-Type")) {
		raw, _ = r.PeekBody(bodyPeek)
	}
	b := &batch{touched: started}
	res := next(r.WithContext(withBatch(r, b)))

	if in.cfg.Watchers.Request.Enabled && res != nil {
		if e := in.requestEntry(r, res, raw, started); e != nil {
			b.add(e)
		}
	}
	in.store(r, b)

	return res
}

// approved reports whether r is a request Telescope records: not one to
// the dashboard, its domain, or an ignored path.
func (in *instance) approved(r *web.Request) bool {
	if in.cfg.Domain != "" && r.Hostname() == in.cfg.Domain {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	if len(in.cfg.OnlyPaths) > 0 {
		return matchesAny(in.cfg.OnlyPaths, path)
	}
	ignored := append([]string{
		in.cfg.Path + "*", "telescope-api*", "vendor/telescope*", "horizon*", "vendor/horizon*",
	}, in.cfg.IgnorePaths...)

	return !matchesAny(ignored, path)
}

func peekable(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)

	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/x-www-form-urlencoded" || mediaType == "text/plain"
}

// requestEntry records r and res, as laravel/telescope's request watcher
// records each RequestHandled event.
func (in *instance) requestEntry(r *web.Request, res *web.Response, raw []byte, started time.Time) *Entry {
	watcher := in.cfg.Watchers.Request
	status := res.Status
	if status == 0 {
		status = http.StatusOK
	}
	if slices.ContainsFunc(watcher.IgnoreHTTPMethods, func(method string) bool { return strings.EqualFold(method, r.Method) }) ||
		slices.Contains(watcher.IgnoreStatusCodes, status) {
		return nil
	}

	uri := r.URL.RequestURI()
	if uri == "" {
		uri = "/"
	}
	route := r.Route()
	session := map[string]any{}
	if r.HasSession() {
		session = in.hideParameters(r.Session().All(), in.cfg.HiddenRequestParameters)
	}

	return newEntry(TypeRequest, map[string]any{
		"ip_address":        r.IP(),
		"uri":               uri,
		"method":            r.Method,
		"controller_action": nilIfBlank(route.Handler),
		"middleware":        nonNil(route.Middleware),
		"headers":           in.headers(r.Header),
		"payload":           in.payload(r.Header.Get("Content-Type"), raw),
		"session":           session,
		"response_headers":  in.headers(res.Header),
		"response_status":   status,
		"response":          in.response(r, res, status),
		"duration":          math.Floor(float64(time.Since(started).Microseconds()) / 1000),
		"memory":            memory(),
	}, now(r))
}

func nilIfBlank(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}

	return list
}

// headers returns h with each header's values joined, and the hidden
// headers' values replaced.
func (in *instance) headers(h http.Header) map[string]any {
	shown := make(map[string]any, len(h))
	for name, values := range h {
		shown[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	for _, name := range in.cfg.HiddenRequestHeaders {
		if _, ok := shown[strings.ToLower(name)]; ok {
			shown[strings.ToLower(name)] = hidden
		}
	}

	return shown
}

// payload decodes the request body that raw begins, with the hidden
// parameters' values replaced. A plain-text body is kept as it is.
func (in *instance) payload(contentType string, raw []byte) any {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch {
	case len(raw) == 0:
		return map[string]any{}
	case mediaType == "text/plain":
		return string(raw)
	case mediaType == "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(raw))
		if err != nil {
			return map[string]any{}
		}
		form := map[string]any{}
		for key, list := range values {
			if len(list) == 1 {
				form[key] = list[0]
			} else {
				form[key] = list
			}
		}

		return in.hideParameters(form, in.cfg.HiddenRequestParameters)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return map[string]any{}
	}
	if object, ok := decoded.(map[string]any); ok {
		return in.hideParameters(object, in.cfg.HiddenRequestParameters)
	}

	return decoded
}

// hideParameters replaces the value of each of the parameters in data that
// has one, where a parameter may be a dotted path such as card.number.
func (in *instance) hideParameters(data map[string]any, parameters []string) map[string]any {
	for _, parameter := range parameters {
		hideParameter(data, strings.Split(parameter, "."))
	}

	return data
}

func hideParameter(data map[string]any, path []string) {
	value, ok := data[path[0]]
	if !ok {
		return
	}
	if len(path) == 1 {
		if value != nil && value != "" {
			data[path[0]] = hidden
		}
		return
	}
	if nested, ok := value.(map[string]any); ok {
		hideParameter(nested, path[1:])
	}
}

// response describes what res answered, as laravel/telescope does: a JSON
// or plain-text body within the size limit, a redirect, the view that
// rendered, or "HTML Response".
func (in *instance) response(r *web.Request, res *web.Response, status int) any {
	limit := in.cfg.Watchers.Request.SizeLimit
	within := func(body []byte) bool { return len(body)/1000 <= limit }
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	body := res.Body

	if len(body) > 0 {
		var decoded any
		if (strings.HasSuffix(mediaType, "json") || body[0] == '{' || body[0] == '[') && json.Unmarshal(body, &decoded) == nil {
			switch decoded.(type) {
			case map[string]any, []any:
				if !within(body) {
					return "Purged By Telescope"
				}
				if object, ok := decoded.(map[string]any); ok {
					return in.hideParameters(object, in.cfg.HiddenResponseParameters)
				}
				return decoded
			}
		}
		if mediaType == "text/plain" {
			if !within(body) {
				return "Purged By Telescope"
			}
			return string(body)
		}
	}
	if status >= 300 && status < 400 && res.Header.Get("Location") != "" {
		return "Redirected to " + res.Header.Get("Location")
	}
	if name, data, ok := r.RenderedView(); ok {
		return map[string]any{"view": name, "data": viewData(data)}
	}
	if len(body) == 0 && res.Cause() == nil && mediaType == "" {
		return "Empty Response"
	}

	return "HTML Response"
}

// viewData returns data as JSON would show it.
func viewData(data any) any {
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return nil
	}

	return decoded
}

// memory returns the Go heap in use, in megabytes, which the dashboard shows
// as the request's memory usage.
func memory() float64 {
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}

	return math.Round(float64(sample[0].Value.Uint64())/1024/1024*10) / 10
}

// User returns middleware that shows who made each request, by their ID,
// name, and email, and tags its entries Auth:<id>. Add it to the web or API
// group after the middleware that logs users in, such as auth.Session:
//
//	m.Web.Append(auth.Session[models.User]{}, telescope.User[models.User]())
//
// Without it, Telescope still tags each request with the ID of its user,
// once something in the request logs with the user's context.
func User[U any]() web.Middleware {
	return userMiddleware[U]{}
}

type userMiddleware[U any] struct{}

func (userMiddleware[U]) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	b, ok := r.Value(batchKey{}).(*batch)
	if !ok || auth.ID(own(r)) == "" {
		return res
	}
	user := auth.User[U](own(r))
	if user == nil {
		return res
	}
	b.setUser(describeUser(auth.ID(own(r)), user))

	return res
}

// describeUser returns the user's ID, name, and email, as laravel/telescope
// records them.
func describeUser(id string, user any) map[string]any {
	described := map[string]any{"id": id, "name": nil, "email": nil}
	encoded, err := json.Marshal(user)
	if err != nil {
		return described
	}
	var fields map[string]any
	if json.Unmarshal(encoded, &fields) != nil {
		return described
	}
	for _, key := range []string{"name", "email"} {
		if value, ok := fields[key]; ok {
			described[key] = value
		}
	}

	return described
}
