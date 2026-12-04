// Package fiberx holds cross-cutting Fiber middleware.
package fiberx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"

	"github.com/klemen-forstneric/ember"
	"github.com/klemen-forstneric/ember/correlation"
	"github.com/klemen-forstneric/spark"

	"github.com/klemen-forstneric/servicekit-go/caller"
	"github.com/klemen-forstneric/servicekit-go/errorsx"
	"github.com/klemen-forstneric/servicekit-go/httpx"
)

const (
	CorrelationIDHeader  = httpx.CorrelationIDHeader
	IdempotencyKeyHeader = httpx.IdempotencyKeyHeader
	CallerHeader         = httpx.CallerHeader
	CallerClientHeader   = httpx.CallerClientHeader
)

// TrustedProxyConfig returns the Fiber config a service needs for c.IP() to
// report the real caller when it sits behind a reverse proxy (fe-gateway) that
// appends X-Forwarded-For. Without it c.IP() is the proxy's own address, which
// then travels downstream as the cardholder's IP and fails PSP fraud checks.
//
// trustedProxies holds the addresses or CIDRs the forwarded header is honoured
// from. Empty trusts nothing and c.IP() falls back to the peer address — the
// safe default, because X-Forwarded-For is caller-supplied: honouring it from
// anyone would let a client name its own IP, which is worse than reading the
// socket. Only ever list proxies you control.
func TrustedProxyConfig(trustedProxies []string) fiber.Config {
	return fiber.Config{
		ProxyHeader:             fiber.HeaderXForwardedFor,
		EnableTrustedProxyCheck: true,
		TrustedProxies:          trustedProxies,
		// Without validation Fiber hands back the raw header, so a chained
		// "client, proxy" chain would be reported verbatim as the IP.
		EnableIPValidation: true,
	}
}

// CorrelationID ensures every request carries a correlation id — taken from the
// Correlation-ID header or generated — echoes it on the response, and stores it
// where correlation.FromContext can read it — both on Locals (for readers of
// c.Context()) and on the user context, which is what dispatched commands carry.
func CorrelationID() fiber.Handler {
	return func(c *fiber.Ctx) error {
		correlationID := c.Get(CorrelationIDHeader)
		if correlationID == "" {
			correlationID = uuid.NewString()
		}

		c.Set(CorrelationIDHeader, correlationID)
		c.Locals(correlation.ContextKey, correlationID)
		c.SetUserContext(correlation.NewContext(c.UserContext(), correlationID))

		return c.Next()
	}
}

// Caller stores who made the request — the X-Caller and X-Client headers the
// backoffice gateway sets — where caller.FromContext can read it, on Locals and
// the user context like CorrelationID. No X-Caller header → no caller. Only an
// internal service may use it: whoever reaches it can claim any caller.
func Caller() fiber.Handler {
	return func(c *fiber.Ctx) error {
		if id := c.Get(CallerHeader); id != "" {
			who := caller.Caller{ID: id, Client: c.Get(CallerClientHeader)}
			c.Locals(caller.ContextKey, who)
			c.SetUserContext(caller.NewContext(c.UserContext(), who))
		}
		return c.Next()
	}
}

// IdempotencyKey lifts a client Idempotency-Key header onto the request's user
// context so dispatched commands inherit it as the spark idempotency key. Absent
// header → no key (the command bypasses idempotency).
func IdempotencyKey() fiber.Handler {
	return func(c *fiber.Ctx) error {
		if v := c.Get(IdempotencyKeyHeader); v != "" {
			c.SetUserContext(spark.WithIdempotencyKey(c.UserContext(), v))
		}
		return c.Next()
	}
}

const (
	logFieldRemoteAddress = "remote_address"
	logFieldHTTPMethod    = "method"
	logFieldPath          = "path"
	logFieldHeaders       = "headers"
	logFieldBody          = "body"
	logFieldStatusCode    = "status_code"
	logFieldDuration      = "duration"
	logFieldError         = "error"
)

const headerForwardedFor = "X-Forwarded-For"

// DefaultMaxBodyBytes is how much of a body Record logs when MaxBodyBytes is
// not set.
const DefaultMaxBodyBytes = 64 << 10

// RecordConfig tunes what Record logs. SkipPaths matches exactly; SkipBodyPaths
// matches by prefix; SkipBodyRoutes matches a method and a path pattern.
// RedactHeaders, RedactQuery and RedactBodyKeys extend the credentials Record
// always redacts; they cannot un-redact them.
type RecordConfig struct {
	SkipPaths      []string
	SkipBodyPaths  []string
	SkipBodyRoutes []Route
	RedactQuery    []string
	RedactHeaders  []string
	MaxBodyBytes   int
	// RedactBodyKeys names JSON object keys (any depth, see httpx.RedactKeys)
	// whose values are redacted. A body that cannot be redacted whole is logged
	// as its size only.
	RedactBodyKeys []string
}

// Route is one endpoint: a method and a path pattern (see httpx.PathMatches).
// An empty Method is GET.
type Route struct {
	Method string
	Path   string
}

func (r Route) matches(method, path string) bool {
	m := r.Method
	if m == "" {
		m = http.MethodGet
	}
	return httpx.PathMatches(r.Path, path) && strings.EqualFold(method, m)
}

// LogsBody reports whether Record logs the bodies of a request to method and
// path.
func (c RecordConfig) LogsBody(method, path string) bool {
	if hasPrefix(path, c.SkipBodyPaths) {
		return false
	}
	for _, r := range c.SkipBodyRoutes {
		if r.matches(method, path) {
			return false
		}
	}
	return true
}

// Record logs each request and its response. Credential headers are always
// redacted, and a body is logged up to MaxBodyBytes. A 5xx whose body is not
// logged still logs its error.
func Record(l ember.LoggerCtx, cfg RecordConfig) fiber.Handler {
	if l == nil {
		l = ember.NopLogger
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	skip := make(map[string]struct{}, len(cfg.SkipPaths))
	for _, p := range cfg.SkipPaths {
		skip[p] = struct{}{}
	}
	redactHeader := make(map[string]struct{})
	for _, hs := range [][]string{httpx.DefaultRedactHeaders(), cfg.RedactHeaders} {
		for _, h := range hs {
			redactHeader[http.CanonicalHeaderKey(h)] = struct{}{}
		}
	}

	redactBody := httpx.NewRedactKeys(cfg.RedactBodyKeys...)
	redactQuery := httpx.NewRedactKeys(cfg.RedactQuery...)

	return func(c *fiber.Ctx) error {
		if _, ok := skip[c.Path()]; ok {
			return c.Next()
		}

		ctx := c.Context()
		logBody := cfg.LogsBody(c.Method(), c.Path())
		path := redactedURL(c.OriginalURL(), redactQuery)

		var reqBody any
		if logBody {
			reqBody = redactedBody(c.Body(), maxBody, redactBody)
		}

		headers := make(map[string]string)
		c.Request().Header.VisitAll(func(key, value []byte) {
			k := http.CanonicalHeaderKey(string(key))
			if _, ok := redactHeader[k]; ok {
				headers[k] = httpx.RedactedValue
				return
			}
			// VisitAll yields one call per value; httpx joins repeats the same way.
			if prev, ok := headers[k]; ok {
				headers[k] = prev + "," + string(value)
				return
			}
			headers[k] = string(value)
		})

		remoteAddress := c.IP()
		if forwardedFor := c.Get(headerForwardedFor); forwardedFor != "" {
			remoteAddress = forwardedFor
		}

		l.Info(ctx, "Incoming HTTP request",
			logFieldRemoteAddress, remoteAddress,
			logFieldHTTPMethod, c.Method(),
			logFieldPath, path,
			logFieldHeaders, headers,
			logFieldBody, reqBody,
		)

		start := time.Now()
		err := c.Next()
		if err != nil {
			// Write the error response here, as Fiber's logger does, so the line
			// below logs the status the client gets.
			if herr := c.App().ErrorHandler(c, err); herr != nil {
				_ = c.SendStatus(fiber.StatusInternalServerError)
			}
		}
		duration := time.Since(start)

		var respBody any
		if logBody {
			respBody = redactedBody(c.Response().Body(), maxBody, redactBody)
		}

		status := c.Response().StatusCode()
		kvs := []any{
			logFieldStatusCode, status,
			logFieldHTTPMethod, c.Method(),
			logFieldPath, path,
			logFieldDuration, duration,
			logFieldBody, respBody,
		}
		if !logBody && status >= fiber.StatusInternalServerError {
			if cause := serverError(err, c.Response().Body()); cause != "" {
				kvs = append(kvs, logFieldError, cause)
			}
		}
		l.Info(ctx, "Returned HTTP response", kvs...)
		return nil
	}
}

// serverError is the handler's returned error, else the "error" field Error wrote.
func serverError(err error, body []byte) string {
	if err != nil {
		return err.Error()
	}
	var b struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &b)
	return b.Error
}

func redactedBody(raw []byte, limit int, redact httpx.RedactKeys) any {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > limit {
		return fmt.Sprintf("[body omitted, %d bytes]", len(raw))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return fmt.Sprintf("[non-JSON body, %d bytes]", len(raw))
	}
	out, err := json.Marshal(redactKeys(v, redact))
	if err != nil {
		return fmt.Sprintf("[body omitted, %d bytes]", len(raw))
	}
	return json.RawMessage(out)
}

func redactKeys(v any, redact httpx.RedactKeys) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if redact.IsRedacted(k) {
				t[k] = httpx.RedactedValue
				continue
			}
			t[k] = redactKeys(val, redact)
		}
	case []any:
		for i, val := range t {
			t[i] = redactKeys(val, redact)
		}
	}
	return v
}

func redactedURL(uri string, keys httpx.RedactKeys) string {
	u, err := url.ParseRequestURI(uri)
	if err != nil || u.RawQuery == "" {
		return uri
	}
	u.RawQuery = keys.RedactQuery(u.RawQuery)
	return u.RequestURI()
}

func JSON(c *fiber.Ctx, status int, data interface{}) error {
	return c.Status(status).JSON(fiber.Map{
		"data":  data,
		"error": nil,
	})
}

func EmptyJSON(c *fiber.Ctx, status int) error {
	return JSON(c, status, nil)
}

func Error(c *fiber.Ctx, status int, err error) error {
	body := fiber.Map{
		"data":  nil,
		"error": err.Error(),
	}
	if code := errorsx.Code(err); code != "" {
		body["code"] = code
	}
	return c.Status(status).JSON(body)
}

func SetupHealthRoutes(a *fiber.App) {
	health := func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"status": "ok"})
	}

	a.Get("/", health)
	a.Get("/health", health)
}

func hasPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}
