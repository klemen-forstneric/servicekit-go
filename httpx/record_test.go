package httpx_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/httpx"
)

type line struct {
	msg string
	kvs []any
}

type recLogger struct{ lines []line }

func (l *recLogger) Debug(_ context.Context, msg string, kvs ...any) {}
func (l *recLogger) Info(_ context.Context, msg string, kvs ...any) {
	l.lines = append(l.lines, line{msg: msg, kvs: kvs})
}
func (l *recLogger) Warn(_ context.Context, msg string, kvs ...any) {}
func (l *recLogger) Error(_ context.Context, msg string, err error, kvs ...any) {
	l.lines = append(l.lines, line{msg: msg, kvs: append(kvs, "error", err)})
}

func (l *recLogger) value(t *testing.T, idx int, key string) any {
	t.Helper()
	require.Less(t, idx, len(l.lines))
	kvs := l.lines[idx].kvs
	for i := 0; i+1 < len(kvs); i += 2 {
		if kvs[i] == key {
			return kvs[i+1]
		}
	}
	return nil
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, "hi")
	})
}

func TestRecordLogsRequestAndResponse(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{})(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))

	require.Len(t, l.lines, 2)
	assert.Equal(t, "Incoming HTTP request", l.lines[0].msg)
	assert.Equal(t, "Returned HTTP response", l.lines[1].msg)
	assert.Equal(t, 200, l.value(t, 1, "status_code"))
}

func TestRecordSkipsConfiguredPathsEntirely(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{SkipPaths: []string{"/health"}})(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/health", nil))

	assert.Empty(t, l.lines)
}

// SkipPaths is an exact match, so a longer path with the same prefix is logged.
func TestRecordSkipPathsIsExact(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{SkipPaths: []string{"/health"}})(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))

	assert.Len(t, l.lines, 2)
}

// The mux routes these spellings to /health, so Record skips them too.
func TestRecordSkipPathsMatchesTheCleanedPath(t *testing.T) {
	for _, p := range []string{"//health", "/health/", "/x/../health", "/./health"} {
		l := &recLogger{}
		h := httpx.Record(l, httpx.RecordConfig{SkipPaths: []string{"/health"}})(okHandler())
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))

		assert.Empty(t, l.lines, p)
	}
}

func TestRecordRedactsHeaders(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{RedactHeaders: []string{"Authorization"}})(okHandler())

	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer super-secret")
	h.ServeHTTP(httptest.NewRecorder(), req)

	headers, ok := l.value(t, 0, "headers").(map[string]string)
	require.True(t, ok)
	assert.Equal(t, "[redacted]", headers["Authorization"])
	assert.NotContains(t, headers["Authorization"], "super-secret")
}

// Redaction must not be opt-in: one forgotten RedactHeaders entry would dump
// every live session token to the log.
func TestRecordRedactsCredentialHeadersByDefault(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{})(okHandler())

	req := httptest.NewRequest("GET", "/x", nil)
	for _, k := range []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization", "X-Api-Key"} {
		req.Header.Set(k, "super-secret")
	}
	h.ServeHTTP(httptest.NewRecorder(), req)

	headers, ok := l.value(t, 0, "headers").(map[string]string)
	require.True(t, ok)
	for k := range headers {
		assert.Equal(t, "[redacted]", headers[k], k)
	}
	require.Len(t, headers, 5)
}

// A caller-supplied list extends the defaults rather than replacing them.
func TestRecordRedactHeadersExtendsDefaults(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{RedactHeaders: []string{"X-Session-Token"}})(okHandler())

	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("X-Session-Token", "super-secret")
	req.Header.Set("Authorization", "Bearer super-secret")
	req.Header.Set("X-Trace", "keep-me")
	h.ServeHTTP(httptest.NewRecorder(), req)

	headers, ok := l.value(t, 0, "headers").(map[string]string)
	require.True(t, ok)
	assert.Equal(t, "[redacted]", headers["X-Session-Token"])
	assert.Equal(t, "[redacted]", headers["Authorization"])
	assert.Equal(t, "keep-me", headers["X-Trace"])
}

func TestRecordRedactHeadersIsCaseInsensitive(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{RedactHeaders: []string{"x-session-token"}})(okHandler())

	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("X-Session-Token", "super-secret")
	h.ServeHTTP(httptest.NewRecorder(), req)

	headers, _ := l.value(t, 0, "headers").(map[string]string)
	assert.Equal(t, "[redacted]", headers["X-Session-Token"])
}

func TestRecordRedactsQueryParams(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{RedactQuery: []string{"token"}})(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ws?token=super-secret&x=1", nil))

	path, _ := l.value(t, 0, "path").(string)
	assert.Contains(t, path, "token=%5Bredacted%5D")
	assert.Contains(t, path, "x=1")
	assert.NotContains(t, path, "super-secret")
}

func TestRecordRedactsCredentialQueryParamsByDefault(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{})(okHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ws?access_token=super-secret&x=1", nil))

	path, _ := l.value(t, 0, "path").(string)
	assert.Equal(t, "/ws?access_token=%5Bredacted%5D&x=1", path)
}

func TestRedactKeysRedactQuery(t *testing.T) {
	keys := httpx.NewRedactKeys()
	assert.Equal(t, "b=2&a=1", keys.RedactQuery("b=2&a=1"), "nothing to redact: not re-encoded")
	assert.Equal(t, "a=1&token=%5Bredacted%5D", keys.RedactQuery("token=t&a=1"))
	assert.Equal(t, "a=1", keys.RedactQuery("token=%zz&a=1"), "a pair that does not parse is dropped, not logged raw")
}

func TestRedactKeys(t *testing.T) {
	keys := httpx.NewRedactKeys("session_id")
	for key, want := range map[string]bool{
		"password":     true,
		"PASSWORD":     true,
		"access_token": true,
		"accessToken":  true,
		"Access-Token": true,
		"sessionId":    true,
		"tokens":       false,
		"name":         false,
	} {
		assert.Equal(t, want, keys.IsRedacted(key), key)
	}
}

func TestRecordLogsTheDuration(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(5 * time.Millisecond)
		httpx.JSON(w, http.StatusOK, "hi")
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))

	d, ok := l.value(t, 1, "duration").(time.Duration)
	require.True(t, ok, "duration is a time.Duration, so the logger formats it")
	assert.GreaterOrEqual(t, d, 5*time.Millisecond)
	assert.Nil(t, l.value(t, 0, "duration"), "only the response line has a duration")
}

// SkipBodyPaths is a prefix match: the request is still logged, the body is not.
func TestRecordSkipsBodiesByPrefix(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{SkipBodyPaths: []string{"/auth/"}})(okHandler())

	req := httptest.NewRequest("POST", "/auth/login", strings.NewReader(`{"password":"hunter2"}`))
	h.ServeHTTP(httptest.NewRecorder(), req)

	require.Len(t, l.lines, 2)
	assert.Nil(t, l.value(t, 0, "body"))
	assert.Nil(t, l.value(t, 1, "body"))
}

func TestRecordLogsBodyOnOtherPaths(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{SkipBodyPaths: []string{"/auth/"}})(okHandler())

	req := httptest.NewRequest("POST", "/chats", strings.NewReader(`{"title":"hi"}`))
	h.ServeHTTP(httptest.NewRecorder(), req)

	assert.NotNil(t, l.value(t, 0, "body"))
}

func TestRecordConfigLogsBody(t *testing.T) {
	cfg := httpx.RecordConfig{
		SkipBodyPaths:  []string{"/auth/"},
		SkipBodyRoutes: []httpx.Route{{Path: "/creators"}, {Method: http.MethodPost, Path: "/uploads"}, {Path: "/media/:id"}},
	}

	for _, tc := range []struct {
		method, path string
		logs         bool
	}{
		{"GET", "/media/m1", false},
		{"GET", "//media/m1", false},
		{"PATCH", "/media/m1", true},
		{"GET", "/media/m1/content", true},
		{"GET", "/media", true},
		{"GET", "/media/", true},
		{"GET", "/creators", false},
		{"get", "/creators", false},
		{"POST", "/creators", true},
		{"GET", "/creators/c1", true},
		{"POST", "/uploads", false},
		{"GET", "/uploads", true},
		{"POST", "/auth/login", false},
		{"POST", "//auth/login", false},
		{"POST", "/x/../auth/login", false},
		{"POST", "/auth/", false},
		{"GET", "//creators", false},
		{"POST", "/uploads/", false},
		{"GET", "/chats", true},
		{"GET", "//chats", true},
	} {
		assert.Equal(t, tc.logs, cfg.LogsBody(tc.method, tc.path), "%s %s", tc.method, tc.path)
	}
}

// SkipBodyRoutes still logs the request and response lines, without bodies.
func TestRecordSkipsBodiesForARoute(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{SkipBodyRoutes: []httpx.Route{{Path: "/creators"}}})(okHandler())

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/creators?first=200", nil))

	require.Len(t, l.lines, 2)
	assert.Nil(t, l.value(t, 1, "body"))
}

// The handler must still see the body Record consumed for logging.
func TestRecordRestoresRequestBody(t *testing.T) {
	l := &recLogger{}
	var seen string
	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 32)
		n, _ := r.Body.Read(b)
		seen = string(b[:n])
		httpx.EmptyJSON(w, http.StatusOK)
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", strings.NewReader(`{"a":1}`)))

	assert.Equal(t, `{"a":1}`, seen)
}

func TestRecordTruncatesLargeBodies(t *testing.T) {
	l := &recLogger{}
	h := httpx.Record(l, httpx.RecordConfig{MaxBodyBytes: 8})(okHandler())

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", strings.NewReader(strings.Repeat("a", 100))))

	body, _ := l.value(t, 0, "body").(string)
	assert.Len(t, body, 8)
}

// headThenErrReader yields head once and fails on every read after it, the
// shape of a connection that drops partway through an upload.
type headThenErrReader struct {
	head string
	sent bool
}

func (r *headThenErrReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, errors.New("connection reset")
	}
	r.sent = true
	return copy(p, r.head), nil
}

// A read error must not cost the handler the bytes Record already consumed for
// logging — that is silent request truncation.
func TestRecordRestoresBodyReadBeforeError(t *testing.T) {
	l := &recLogger{}
	var seen string
	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
		httpx.EmptyJSON(w, http.StatusOK)
	}))

	req := httptest.NewRequest("POST", "/x", &headThenErrReader{head: "HEADHEAD"})
	h.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "HEADHEAD", seen)
}

type hijackRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

// unwrapOnlyWriter is the Go 1.20+ wrapper convention: no Hijacker, no Flusher,
// just Unwrap, which http.ResponseController walks.
type unwrapOnlyWriter struct{ inner http.ResponseWriter }

func (w unwrapOnlyWriter) Header() http.Header         { return w.inner.Header() }
func (w unwrapOnlyWriter) Write(b []byte) (int, error) { return w.inner.Write(b) }
func (w unwrapOnlyWriter) WriteHeader(code int)        { w.inner.WriteHeader(code) }
func (w unwrapOnlyWriter) Unwrap() http.ResponseWriter { return w.inner }

// Without Unwrap, http.NewResponseController cannot reach the real writer and
// every WebSocket upgrade behind Record fails.
func TestRecordResponseWriterSupportsHijack(t *testing.T) {
	l := &recLogger{}
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}

	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		require.NoError(t, err)
	}))
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ws", nil))

	assert.True(t, rec.hijacked)
}

// A type assertion for http.Hijacker does not walk Unwrap, so recorder must ask
// the response controller rather than assert on its immediate writer.
func TestRecordHijacksThroughUnwrapOnlyWrapper(t *testing.T) {
	l := &recLogger{}
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}

	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		require.NoError(t, err)
	}))
	h.ServeHTTP(unwrapOnlyWriter{inner: rec}, httptest.NewRequest("GET", "/ws", nil))

	assert.True(t, rec.hijacked)
	assert.Equal(t, 101, l.value(t, 1, "status_code"))
}

// A real WebSocket upgrade (as ReverseProxy performs it) never calls
// WriteHeader — it hijacks and writes the 101 status line straight to the raw
// connection. Record must learn about the upgrade from the hijack itself.
func TestRecordDoesNotCaptureUpgradeBody(t *testing.T) {
	l := &recLogger{}
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}

	h := httpx.Record(l, httpx.RecordConfig{})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		require.NoError(t, err)
	}))
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ws", nil))

	require.Len(t, l.lines, 2)
	assert.Equal(t, 101, l.value(t, 1, "status_code"))
	assert.Nil(t, l.value(t, 1, "body"))
}

// The bytes beyond MaxBodyBytes are stitched back onto the body unread, not
// buffered, so a large upload still arrives at the handler in full.
func TestRecordDoesNotTruncateBodyForHandler(t *testing.T) {
	l := &recLogger{}
	var seen string
	h := httpx.Record(l, httpx.RecordConfig{MaxBodyBytes: 8})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
		httpx.EmptyJSON(w, http.StatusOK)
	}))

	full := strings.Repeat("a", 100)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/x", strings.NewReader(full)))

	assert.Equal(t, full, seen)
}
