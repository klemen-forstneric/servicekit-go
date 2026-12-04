package fiberx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/klemen-forstneric/ember/correlation"
	"github.com/klemen-forstneric/spark"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/caller"
	"github.com/klemen-forstneric/servicekit-go/errorsx"
	"github.com/klemen-forstneric/servicekit-go/fiberx"
)

func TestCorrelationID_GeneratesAndEchoes(t *testing.T) {
	app := fiber.New()
	var fromUserCtx string
	app.Use(fiberx.CorrelationID())
	app.Get("/", func(c *fiber.Ctx) error {
		cid, _ := correlation.FromContext(c.UserContext())
		fromUserCtx = cid
		return c.SendStatus(fiber.StatusOK)
	})
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	echoed := resp.Header.Get(fiberx.CorrelationIDHeader)
	assert.NotEmpty(t, echoed)
	assert.Equal(t, echoed, fromUserCtx) // same id on the response header and the user context
}

func TestCorrelationID_PreservesIncoming(t *testing.T) {
	app := fiber.New()
	app.Use(fiberx.CorrelationID())
	app.Get("/", func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(fiberx.CorrelationIDHeader, "corr-9")
	resp, err := app.Test(req)
	require.NoError(t, err)
	assert.Equal(t, "corr-9", resp.Header.Get(fiberx.CorrelationIDHeader))
}

func TestIdempotencyKey_PresentAndAbsent(t *testing.T) {
	newApp := func() (*fiber.App, *bool, *string) {
		app := fiber.New()
		var ok bool
		var got string
		app.Use(fiberx.IdempotencyKey())
		app.Get("/", func(c *fiber.Ctx) error {
			got, ok = spark.IdempotencyKeyFromContext(c.UserContext())
			return c.SendStatus(fiber.StatusOK)
		})
		return app, &ok, &got
	}

	app, ok, got := newApp()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(fiberx.IdempotencyKeyHeader, "key-1")
	_, err := app.Test(req)
	require.NoError(t, err)
	assert.True(t, *ok)
	assert.Equal(t, "key-1", *got)

	app2, ok2, _ := newApp()
	_, err = app2.Test(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	assert.False(t, *ok2)
}

func TestCaller_StoresTheHeadersOnTheUserContext(t *testing.T) {
	var got caller.Caller
	var gotErr error
	app := fiber.New()
	app.Use(fiberx.Caller())
	app.Get("/x", func(c *fiber.Ctx) error {
		got, gotErr = caller.FromContext(c.UserContext())
		return nil
	})

	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set(fiberx.CallerHeader, "ops@stxt.ai")
	req.Header.Set(fiberx.CallerClientHeader, "bo-cli")
	_, err := app.Test(req)

	require.NoError(t, err)
	require.NoError(t, gotErr)
	assert.Equal(t, caller.Caller{ID: "ops@stxt.ai", Client: "bo-cli"}, got)
}

func TestCaller_NoHeaderNoCaller(t *testing.T) {
	var gotErr error
	app := fiber.New()
	app.Use(fiberx.Caller())
	app.Get("/x", func(c *fiber.Ctx) error {
		_, gotErr = caller.FromContext(c.UserContext())
		return nil
	})

	_, err := app.Test(httptest.NewRequest("GET", "/x", nil))

	require.NoError(t, err)
	assert.ErrorIs(t, gotErr, caller.ErrNotFound)
}

// callerLogger records the caller each log line's context carries.
type callerLogger struct{ capLogger }

func (c *callerLogger) Info(ctx context.Context, msg string, kvs ...any) {
	who, _ := caller.FromContext(ctx)
	c.capLogger.Info(ctx, msg, append(kvs, "ctx_caller", who.ID)...)
}

// Record logs with c.Context(), not the user context, so the caller must reach
// it through Locals — wherever Caller sits in the chain.
func TestCaller_ReachesTheRecordedRequestLine(t *testing.T) {
	cap := &callerLogger{}
	app := fiber.New()
	app.Use(fiberx.Record(cap, fiberx.RecordConfig{}), fiberx.Caller())
	app.Get("/x", func(c *fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set(fiberx.CallerHeader, "ops@stxt.ai")
	_, err := app.Test(req)

	require.NoError(t, err)
	require.Equal(t, 2, cap.infos)
	assert.Equal(t, "ops@stxt.ai", cap.value(t, 1, "ctx_caller"), "the response line carries the caller")
}

type capLogger struct {
	infos int
	kvs   [][]any
}

func (c *capLogger) Debug(context.Context, string, ...any) {}
func (c *capLogger) Info(_ context.Context, _ string, kvs ...any) {
	c.infos++
	c.kvs = append(c.kvs, kvs)
}
func (c *capLogger) Warn(context.Context, string, ...any)         {}
func (c *capLogger) Error(context.Context, string, error, ...any) {}

func (c *capLogger) value(t *testing.T, idx int, key string) any {
	t.Helper()
	require.Less(t, idx, len(c.kvs))
	for i := 0; i+1 < len(c.kvs[idx]); i += 2 {
		if c.kvs[idx][i] == key {
			return c.kvs[idx][i+1]
		}
	}
	return nil
}

func TestRecord_LogsAndSkips(t *testing.T) {
	// logs request + response (2 Info calls) for a normal path
	cap := &capLogger{}
	app := fiber.New()
	app.Use(fiberx.Record(cap, fiberx.RecordConfig{SkipPaths: []string{"/health"}}))
	app.Get("/x", func(c *fiber.Ctx) error { return c.SendString("ok") })
	app.Get("/health", func(c *fiber.Ctx) error { return c.SendString("ok") })

	_, err := app.Test(httptest.NewRequest("GET", "/x", nil))
	require.NoError(t, err)
	assert.Equal(t, 2, cap.infos)

	// skipPaths → no logging
	cap.infos = 0
	_, err = app.Test(httptest.NewRequest("GET", "/health", nil))
	require.NoError(t, err)
	assert.Equal(t, 0, cap.infos)
}

// Redaction must not be opt-in, and must cover the same headers httpx redacts —
// the two packages run side by side through the migration.
func TestRecord_RedactsCredentialHeadersByDefault(t *testing.T) {
	cap := &capLogger{}
	app := fiber.New()
	app.Use(fiberx.Record(cap, fiberx.RecordConfig{}))
	app.Get("/x", func(c *fiber.Ctx) error { return c.SendString("ok") })

	req := httptest.NewRequest("GET", "/x", nil)
	for _, k := range []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization", "X-Api-Key"} {
		req.Header.Set(k, "super-secret")
	}
	_, err := app.Test(req)
	require.NoError(t, err)

	headers, ok := cap.value(t, 0, "headers").(map[string]string)
	require.True(t, ok)
	for _, k := range []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization", "X-Api-Key"} {
		assert.Equal(t, "[redacted]", headers[k], k)
	}
	assert.Equal(t, "example.com", headers["Host"]) // everything else is logged as before
}

// recordApp serves POST /api/x and GET /auth/token through Record, each
// answering with body.
func recordApp(cap *capLogger, cfg fiberx.RecordConfig, body string) *fiber.App {
	app := fiber.New()
	app.Use(fiberx.Record(cap, cfg))
	h := func(c *fiber.Ctx) error { return c.SendString(body) }
	app.Post("/api/x", h)
	app.Get("/auth/token", h)
	return app
}

func TestRecord_SkipsBodiesByPrefix(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{SkipBodyPaths: []string{"/auth/"}}, `{"id":"t"}`)

	_, err := app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)
	require.Equal(t, 2, cap.infos, "the request and response are still logged")
	assert.Nil(t, cap.value(t, 0, "body"))
	assert.Nil(t, cap.value(t, 1, "body"))

	_, err = app.Test(httptest.NewRequest("POST", "/api/x", strings.NewReader(`{"a":1}`)))
	require.NoError(t, err)
	assert.Equal(t, json.RawMessage(`{"a":1}`), cap.value(t, 2, "body"))
	assert.Equal(t, json.RawMessage(`{"id":"t"}`), cap.value(t, 3, "body"))
}

func TestRecordConfig_LogsBody(t *testing.T) {
	cfg := fiberx.RecordConfig{
		SkipBodyPaths:  []string{"/auth/"},
		SkipBodyRoutes: []fiberx.Route{{Path: "/creators"}, {Method: "POST", Path: "/uploads"}, {Path: "/media/:id"}},
	}

	for _, tc := range []struct {
		method, path string
		logs         bool
	}{
		{"GET", "/media/m1", false},
		{"PATCH", "/media/m1", true},
		{"GET", "/media/m1/content", true},
		{"GET", "/media/", true},
		{"GET", "/creators", false},
		{"get", "/creators", false},
		{"POST", "/creators", true},
		{"GET", "/creators/c1", true},
		{"POST", "/uploads", false},
		{"GET", "/uploads", true},
		{"POST", "/auth/login", false},
		{"GET", "/chats", true},
	} {
		assert.Equal(t, tc.logs, cfg.LogsBody(tc.method, tc.path), "%s %s", tc.method, tc.path)
	}
}

func TestRecord_SkipsBodiesForARoute(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{SkipBodyRoutes: []fiberx.Route{{Method: "POST", Path: "/api/x"}}}, `{"a":1}`)

	_, err := app.Test(httptest.NewRequest("POST", "/api/x", strings.NewReader(`{"a":1}`)))
	require.NoError(t, err)
	_, err = app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)

	require.Equal(t, 4, cap.infos, "the request and response lines are still logged")
	assert.Nil(t, cap.value(t, 0, "body"))
	assert.Nil(t, cap.value(t, 1, "body"))
	assert.Equal(t, json.RawMessage(`{"a":1}`), cap.value(t, 3, "body"), "other routes keep their bodies")
}

func TestRecord_LogsTheDuration(t *testing.T) {
	cap := &capLogger{}
	app := fiber.New()
	app.Use(fiberx.Record(cap, fiberx.RecordConfig{}))
	app.Get("/x", func(c *fiber.Ctx) error {
		time.Sleep(5 * time.Millisecond)
		return c.SendString("ok")
	})

	_, err := app.Test(httptest.NewRequest("GET", "/x", nil))
	require.NoError(t, err)

	d, ok := cap.value(t, 1, "duration").(time.Duration)
	require.True(t, ok, "duration is a time.Duration, so the logger formats it")
	assert.GreaterOrEqual(t, d, 5*time.Millisecond)
	assert.Nil(t, cap.value(t, 0, "duration"), "only the response line has a duration")
}

func TestRecord_LogsTheResponseOfAHandlerError(t *testing.T) {
	cap := &capLogger{}
	app := fiber.New()
	app.Use(fiberx.Record(cap, fiberx.RecordConfig{}))
	app.Get("/x", func(c *fiber.Ctx) error { return fiber.ErrTeapot })

	resp, err := app.Test(httptest.NewRequest("GET", "/x", nil))
	require.NoError(t, err)

	assert.Equal(t, fiber.StatusTeapot, resp.StatusCode, "the client gets the error handler's response")
	require.Equal(t, 2, cap.infos, "the response line is logged too")
	assert.Equal(t, fiber.StatusTeapot, cap.value(t, 1, "status_code"))
	assert.IsType(t, time.Duration(0), cap.value(t, 1, "duration"))
}

// errorApp serves through Record a 500 written by Error, a returned error that
// fiber's error handler turns into a 500, and a 404 written by Error.
func errorApp(cap *capLogger, cfg fiberx.RecordConfig) *fiber.App {
	app := fiber.New()
	app.Use(fiberx.Record(cap, cfg))
	app.Get("/written", func(c *fiber.Ctx) error {
		return fiberx.Error(c, fiber.StatusInternalServerError, errors.New("mongo: connection refused"))
	})
	app.Get("/returned", func(c *fiber.Ctx) error { return errors.New("redis: timeout") })
	app.Get("/missing", func(c *fiber.Ctx) error {
		return fiberx.Error(c, fiber.StatusNotFound, errors.New("memory: not found"))
	})
	return app
}

func TestRecord_LogsTheErrorOfA5xxWithASkippedBody(t *testing.T) {
	for path, want := range map[string]string{"/written": "mongo: connection refused", "/returned": "redis: timeout"} {
		t.Run(path, func(t *testing.T) {
			cap := &capLogger{}
			app := errorApp(cap, fiberx.RecordConfig{SkipBodyPaths: []string{"/"}})

			_, err := app.Test(httptest.NewRequest("GET", path, nil))

			require.NoError(t, err)
			assert.Equal(t, fiber.StatusInternalServerError, cap.value(t, 1, "status_code"))
			assert.Equal(t, want, cap.value(t, 1, "error"))
			assert.Nil(t, cap.value(t, 1, "body"))
		})
	}
}

func TestRecord_LeavesTheErrorToTheBodyOrTheStatus(t *testing.T) {
	cap := &capLogger{}
	skipped := errorApp(cap, fiberx.RecordConfig{SkipBodyPaths: []string{"/"}})
	logged := errorApp(cap, fiberx.RecordConfig{})

	_, err := skipped.Test(httptest.NewRequest("GET", "/missing", nil))
	require.NoError(t, err)
	_, err = logged.Test(httptest.NewRequest("GET", "/written", nil))
	require.NoError(t, err)

	assert.Nil(t, cap.value(t, 1, "error"), "a 4xx logs only its status")
	assert.Nil(t, cap.value(t, 3, "error"), "a logged body already holds the error")
	assert.NotNil(t, cap.value(t, 3, "body"))
}

func TestRecord_OmitsLargeBodies(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{MaxBodyBytes: 8}, `{"items":["a","b","c"]}`)

	resp, err := app.Test(httptest.NewRequest("POST", "/api/x", strings.NewReader("0123456789abcdef")))
	require.NoError(t, err)
	got, _ := io.ReadAll(resp.Body)

	assert.Equal(t, `{"items":["a","b","c"]}`, string(got), "the client still gets the whole body")
	assert.Equal(t, "[body omitted, 16 bytes]", cap.value(t, 0, "body"))
	assert.Equal(t, "[body omitted, 23 bytes]", cap.value(t, 1, "body"), "a cut body cannot be redacted")
}

func TestRecord_CapsBodiesByDefault(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{}, strings.Repeat("x", fiberx.DefaultMaxBodyBytes+10))

	_, err := app.Test(httptest.NewRequest("POST", "/api/x", nil))
	require.NoError(t, err)

	assert.Equal(t, fmt.Sprintf("[body omitted, %d bytes]", fiberx.DefaultMaxBodyBytes+10), cap.value(t, 1, "body"))
}

func TestRecord_RedactsQueryParams(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactQuery: []string{"token"}}, "ok")

	_, err := app.Test(httptest.NewRequest("GET", "/auth/token?token=secret&keep=1", nil))
	require.NoError(t, err)

	assert.Equal(t, "/auth/token?keep=1&token=%5Bredacted%5D", cap.value(t, 0, "path"))
	assert.Equal(t, "/auth/token?keep=1&token=%5Bredacted%5D", cap.value(t, 1, "path"))
}

func TestRecord_RedactsCredentialsByDefault(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{}, `{"user":{"refresh_token":"r","name":"n"}}`)

	_, err := app.Test(httptest.NewRequest("POST", "/api/x?api_key=k&keep=1", strings.NewReader(`{"password":"p","accessToken":"a"}`)))
	require.NoError(t, err)

	assert.Equal(t, "/api/x?api_key=%5Bredacted%5D&keep=1", cap.value(t, 0, "path"))
	assert.JSONEq(t, `{"password":"[redacted]","accessToken":"[redacted]"}`, string(cap.value(t, 0, "body").(json.RawMessage)))
	assert.JSONEq(t, `{"user":{"refresh_token":"[redacted]","name":"n"}}`, string(cap.value(t, 1, "body").(json.RawMessage)))
}

func TestRecord_RedactQueryExtendsDefaults(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactQuery: []string{"session_id"}}, "ok")

	_, err := app.Test(httptest.NewRequest("GET", "/auth/token?sessionId=s&Token=t", nil))
	require.NoError(t, err)

	assert.Equal(t, "/auth/token?Token=%5Bredacted%5D&sessionId=%5Bredacted%5D", cap.value(t, 0, "path"))
}

func TestRecord_KeepsAQueryWithNothingToRedact(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{}, "ok")

	_, err := app.Test(httptest.NewRequest("GET", "/auth/token?b=2&a=1", nil))
	require.NoError(t, err)

	assert.Equal(t, "/auth/token?b=2&a=1", cap.value(t, 0, "path"), "not re-encoded")
}

func TestRecord_RedactHeadersExtendsDefaults(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactHeaders: []string{"x-internal-token"}}, "ok")
	req := httptest.NewRequest("GET", "/auth/token", nil)
	req.Header.Set("X-Internal-Token", "secret")
	req.Header.Set("Authorization", "secret")

	_, err := app.Test(req)
	require.NoError(t, err)

	headers, ok := cap.value(t, 0, "headers").(map[string]string)
	require.True(t, ok)
	assert.Equal(t, "[redacted]", headers["X-Internal-Token"])
	assert.Equal(t, "[redacted]", headers["Authorization"])
}

// ipApp echoes c.IP() so the trusted-proxy behaviour is observable. app.Test
// dials with peer 0.0.0.0, so that is the address to trust or withhold trust
// from.
func ipApp(trusted []string) *fiber.App {
	app := fiber.New(fiberx.TrustedProxyConfig(trusted))
	app.Get("/", func(c *fiber.Ctx) error { return c.SendString(c.IP()) })
	return app
}

func ipOf(t *testing.T, app *fiber.App, forwardedFor string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/", nil)
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	body := make([]byte, resp.ContentLength)
	_, _ = resp.Body.Read(body)
	return string(body)
}

func TestTrustedProxyConfig_ReportsForwardedClient(t *testing.T) {
	got := ipOf(t, ipApp([]string{"0.0.0.0"}), "203.0.113.7")
	assert.Equal(t, "203.0.113.7", got)
}

// The client is the first hop; the rest of the chain is proxies. Reporting the
// whole header verbatim would send "client, proxy" downstream as the IP.
func TestTrustedProxyConfig_TakesTheClientFromAChain(t *testing.T) {
	got := ipOf(t, ipApp([]string{"0.0.0.0"}), "203.0.113.7, 10.0.0.1, 10.0.0.2")
	assert.Equal(t, "203.0.113.7", got)
}

func TestTrustedProxyConfig_AcceptsCIDRs(t *testing.T) {
	got := ipOf(t, ipApp([]string{"0.0.0.0/8"}), "203.0.113.7")
	assert.Equal(t, "203.0.113.7", got)
}

// X-Forwarded-For is caller-supplied: honoured from an untrusted peer, any
// client could name its own IP.
func TestTrustedProxyConfig_IgnoresForwardedHeaderFromUntrustedPeer(t *testing.T) {
	got := ipOf(t, ipApp([]string{"192.0.2.1"}), "203.0.113.7")
	assert.Equal(t, "0.0.0.0", got)
}

func TestTrustedProxyConfig_EmptyListTrustsNothing(t *testing.T) {
	got := ipOf(t, ipApp(nil), "203.0.113.7")
	assert.Equal(t, "0.0.0.0", got)
}

// httpx must emit these envelopes byte for byte, so pin the raw bytes here too.
func TestJSONEnvelope(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return fiberx.JSON(c, fiber.StatusOK, fiber.Map{"x": 1}) })
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, `{"data":{"x":1},"error":null}`, string(body))
}

func TestErrorEnvelope(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return fiberx.Error(c, fiber.StatusBadRequest, errors.New("boom")) })
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	assert.Equal(t, 400, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, `{"data":null,"error":"boom"}`, string(body))
}

func TestEmptyJSONEnvelope(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c *fiber.Ctx) error { return fiberx.EmptyJSON(c, fiber.StatusAccepted) })
	resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
	require.NoError(t, err)
	assert.Equal(t, 202, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, `{"data":null,"error":null}`, string(body))
}

func TestHealthRoutes(t *testing.T) {
	app := fiber.New()
	fiberx.SetupHealthRoutes(app)
	for _, path := range []string{"/", "/health"} {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, `{"status":"ok"}`, string(body))
	}
}

func TestError_IncludesCodeOnlyWhenCoded(t *testing.T) {
	coded := errorsx.New("thing_missing", "pkg: thing missing")
	app := fiber.New()
	app.Get("/coded", func(c *fiber.Ctx) error { return fiberx.Error(c, fiber.StatusConflict, fmt.Errorf("%w: x", coded)) })
	app.Get("/plain", func(c *fiber.Ctx) error { return fiberx.Error(c, fiber.StatusBadRequest, errors.New("plain")) })

	resp, err := app.Test(httptest.NewRequest("GET", "/coded", nil))
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	assert.Equal(t, fiber.StatusConflict, resp.StatusCode)
	assert.JSONEq(t, `{"data":null,"error":"pkg: thing missing: x","code":"thing_missing"}`, string(body))

	resp, err = app.Test(httptest.NewRequest("GET", "/plain", nil))
	require.NoError(t, err)
	body, _ = io.ReadAll(resp.Body)
	assert.JSONEq(t, `{"data":null,"error":"plain"}`, string(body))
}

func TestRecord_RedactsBodyKeysAtAnyDepth(t *testing.T) {
	cap := &capLogger{}
	body := `{"asset":{"id":"a1"},"upload":{"url":"https://s3/x?X-Amz-Signature=s","method":"PUT"},"items":[{"image_url":"https://s3/y?X-Amz-Signature=s"}]}`
	app := recordApp(cap, fiberx.RecordConfig{RedactBodyKeys: []string{"url", "image_url"}}, body)

	_, err := app.Test(httptest.NewRequest("POST", "/api/x", strings.NewReader(`{"url":"in-request"}`)))
	require.NoError(t, err)
	assert.JSONEq(t, `{"url":"[redacted]"}`, string(cap.value(t, 0, "body").(json.RawMessage)))
	assert.JSONEq(t, `{"asset":{"id":"a1"},"upload":{"url":"[redacted]","method":"PUT"},"items":[{"image_url":"[redacted]"}]}`,
		string(cap.value(t, 1, "body").(json.RawMessage)))
}

func TestRecord_RedactBodyKeysIgnoreCaseAndSeparatorsAndKeepNumbers(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactBodyKeys: []string{"image_url"}}, `{"image_urls":"a","ImageURL":"b","image-url":"c","big":12345678901234567890,"f":1.50}`)
	_, err := app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)
	assert.JSONEq(t, `{"image_urls":"a","ImageURL":"[redacted]","image-url":"[redacted]","big":12345678901234567890,"f":1.50}`, string(cap.value(t, 1, "body").(json.RawMessage)))
	assert.Contains(t, string(cap.value(t, 1, "body").(json.RawMessage)), `"f":1.50`)
}

func TestRecord_RedactBodyKeysLogsNothingForAnEmptyBody(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactBodyKeys: []string{"url"}}, "")
	_, err := app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)
	assert.Nil(t, cap.value(t, 1, "body"))
}

func TestRecord_RedactBodyKeysOmitsATruncatedBody(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactBodyKeys: []string{"url"}, MaxBodyBytes: 16}, `{"url":"https://s3/x?X-Amz-Signature=s"}`)
	_, err := app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)
	assert.Equal(t, "[body omitted, 40 bytes]", cap.value(t, 1, "body"))
}

func TestRecord_RedactBodyKeysOmitsANonJSONBody(t *testing.T) {
	cap := &capLogger{}
	app := recordApp(cap, fiberx.RecordConfig{RedactBodyKeys: []string{"url"}}, `url=https://s3/x?X-Amz-Signature=s`)
	_, err := app.Test(httptest.NewRequest("GET", "/auth/token", nil))
	require.NoError(t, err)
	assert.Equal(t, "[non-JSON body, 34 bytes]", cap.value(t, 1, "body"))
}
