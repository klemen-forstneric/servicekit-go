package httpx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/klemen-forstneric/ember"
)

const (
	logFieldRemoteAddress = "remote_address"
	logFieldHTTPMethod    = "method"
	logFieldPath          = "path"
	logFieldHeaders       = "headers"
	logFieldBody          = "body"
	logFieldStatusCode    = "status_code"
	logFieldDuration      = "duration"
)

const (
	RedactedValue = "[redacted]"

	defaultMaxBodyBytes = 64 << 10
)

var defaultRedactHeaders = []string{
	"Authorization",
	"Cookie",
	"Set-Cookie",
	"Proxy-Authorization",
	"X-Api-Key",
}

func DefaultRedactHeaders() []string {
	return slices.Clone(defaultRedactHeaders)
}

var defaultRedactKeys = []string{
	"password", "oldpassword", "newpassword",
	"token", "accesstoken", "refreshtoken", "idtoken",
	"code", "secret", "clientsecret", "apikey",
}

// RedactKeys
type RedactKeys map[string]struct{}

func NewRedactKeys(extra ...string) RedactKeys {
	keys := make(RedactKeys, len(defaultRedactKeys)+len(extra))
	for _, ks := range [][]string{defaultRedactKeys, extra} {
		for _, k := range ks {
			keys[normalizeKey(k)] = struct{}{}
		}
	}
	return keys
}

func (k RedactKeys) IsRedacted(key string) bool {
	_, ok := k[normalizeKey(key)]
	return ok
}

func (k RedactKeys) RedactQuery(rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	redacted := err != nil
	for key := range q {
		if k.IsRedacted(key) {
			q.Set(key, RedactedValue)
			redacted = true
		}
	}
	if !redacted {
		return rawQuery
	}
	return q.Encode()
}

var keySeparators = strings.NewReplacer("_", "", "-", "")

func normalizeKey(key string) string {
	return keySeparators.Replace(strings.ToLower(key))
}

// RecordConfig
type RecordConfig struct {
	SkipPaths      []string
	SkipBodyPaths  []string
	SkipBodyRoutes []Route
	RedactQuery    []string
	RedactHeaders  []string
	MaxBodyBytes   int
}

// Route
type Route struct {
	Method string
	Path   string
}

func (r Route) Matches(method, path string) bool {
	m := r.Method
	if m == "" {
		m = http.MethodGet
	}
	return PathMatches(r.Path, path) && strings.EqualFold(method, m)
}

func PathMatches(pattern, path string) bool {
	want := strings.Split(pattern, "/")
	got := strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, w := range want {
		if strings.HasPrefix(w, ":") && got[i] != "" {
			continue
		}
		if w != got[i] {
			return false
		}
	}
	return true
}

func (c RecordConfig) LogsBody(method, urlPath string) bool {
	for _, p := range spellings(urlPath) {
		if hasPrefix(p, c.SkipBodyPaths) {
			return false
		}
		for _, r := range c.SkipBodyRoutes {
			if r.Matches(method, p) {
				return false
			}
		}
	}
	return true
}

func Record(l ember.LoggerCtx, cfg RecordConfig) http.HandlerFunc {
	if l == nil {
		l = ember.NopLogger
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}

	skip := make(map[string]struct{}, len(cfg.SkipPaths))
	for _, p := range cfg.SkipPaths {
		skip[p] = struct{}{}
	}
	redactHeader := make(map[string]struct{}, len(defaultRedactHeaders)+len(cfg.RedactHeaders))
	for _, hs := range [][]string{defaultRedactHeaders, cfg.RedactHeaders} {
		for _, h := range hs {
			redactHeader[http.CanonicalHeaderKey(h)] = struct{}{}
		}
	}
	redactQuery := NewRedactKeys(cfg.RedactQuery...)

	return func(w http.ResponseWriter, r *http.Request) {
		if isSkipped(skip, r.URL.Path) {
			Next(w, r)
			return
		}

		logBody := cfg.LogsBody(r.Method, r.URL.Path)

		var reqBody any
		if logBody {
			raw := readAndRestore(r, maxBody)
			reqBody = decodeBody(raw)
		}

		l.Info(r.Context(), "Incoming HTTP request",
			logFieldRemoteAddress, r.RemoteAddr,
			logFieldHTTPMethod, r.Method,
			logFieldPath, redactedURL(r, redactQuery),
			logFieldHeaders, headers(r, redactHeader),
			logFieldBody, reqBody,
		)

		rec := &recorder{
			ResponseWriter: w,
			status:         http.StatusOK,
			capture:        logBody,
			limit:          maxBody,
		}
		start := time.Now()
		Next(rec, r)
		duration := time.Since(start)

		status := rec.status
		if rec.hijacked {
			status = http.StatusSwitchingProtocols
		}

		var respBody any
		if logBody && status != http.StatusSwitchingProtocols {
			respBody = decodeBody(rec.body.Bytes())
		}

		l.Info(r.Context(), "Returned HTTP response",
			logFieldStatusCode, status,
			logFieldHTTPMethod, r.Method,
			logFieldPath, redactedURL(r, redactQuery),
			logFieldDuration, duration,
			logFieldBody, respBody,
		)
	}
}

// recorder
type recorder struct {
	http.ResponseWriter
	status   int
	body     bytes.Buffer
	capture  bool
	limit    int
	hijacked bool
}

func (r *recorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	r.hijacked = true
	r.capture = false
	return conn, rw, nil
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	if code == http.StatusSwitchingProtocols {
		r.capture = false
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.capture && r.body.Len() < r.limit {
		r.body.Write(b[:min(len(b), r.limit-r.body.Len())])
	}
	return r.ResponseWriter.Write(b)
}

func readAndRestore(r *http.Request, limit int) []byte {
	head, body, _ := readAndRestoreBody(r.Body, limit)
	r.Body = body
	return head
}

func readAndRestoreBody(body io.ReadCloser, limit int) ([]byte, io.ReadCloser, error) {
	if body == nil {
		return nil, nil, nil
	}
	head, err := io.ReadAll(io.LimitReader(body, int64(limit)))
	if err != nil {
		return head, struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), errReader{err: err}), body}, err
	}
	return head, struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), body), body}, nil
}

// errReader
type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}

func decodeBody(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	if json.Valid(raw) {
		return json.RawMessage(raw)
	}
	return string(raw)
}

func headers(r *http.Request, redact map[string]struct{}) map[string]string {
	out := make(map[string]string, len(r.Header))
	for k, v := range r.Header {
		if _, ok := redact[k]; ok {
			out[k] = RedactedValue
			continue
		}
		out[k] = strings.Join(v, ",")
	}
	return out
}

func redactedURL(r *http.Request, keys RedactKeys) string {
	if r.URL.RawQuery == "" {
		return r.URL.RequestURI()
	}
	u := *r.URL
	u.RawQuery = keys.RedactQuery(u.RawQuery)
	return u.RequestURI()
}

func spellings(p string) [2]string {
	return [2]string{p, path.Clean(p)}
}

func isSkipped(skip map[string]struct{}, urlPath string) bool {
	for _, p := range spellings(urlPath) {
		if _, ok := skip[p]; ok {
			return true
		}
	}
	return false
}

func hasPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}
