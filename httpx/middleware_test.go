package httpx_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klemen-forstneric/ember/correlation"
	"github.com/klemen-forstneric/spark"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/httpx"
)

func withMiddleware(mw, h http.HandlerFunc) http.Handler {
	mux := httpx.NewMux()
	mux.Use(mw)
	mux.Handle("/", h)
	return mux
}

func TestCorrelationIDGeneratesAndEchoes(t *testing.T) {
	var fromCtx string
	h := withMiddleware(httpx.CorrelationID, func(w http.ResponseWriter, r *http.Request) {
		fromCtx, _ = correlation.FromContext(r.Context())
	})

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))

	echoed := w.Header().Get(httpx.CorrelationIDHeader)
	assert.NotEmpty(t, echoed)
	assert.Equal(t, echoed, fromCtx)
	assert.Len(t, echoed, 36)
}

func TestCorrelationIDPreservesIncoming(t *testing.T) {
	var fromCtx string
	h := withMiddleware(httpx.CorrelationID, func(w http.ResponseWriter, r *http.Request) {
		fromCtx, _ = correlation.FromContext(r.Context())
	})

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(httpx.CorrelationIDHeader, "corr-9")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	assert.Equal(t, "corr-9", w.Header().Get(httpx.CorrelationIDHeader))
	assert.Equal(t, "corr-9", fromCtx)
}

func TestCorrelationIDSetsRequestHeader(t *testing.T) {
	var forwarded string
	h := withMiddleware(httpx.CorrelationID, func(_ http.ResponseWriter, r *http.Request) {
		forwarded = r.Header.Get(httpx.CorrelationIDHeader)
	})
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))

	assert.NotEmpty(t, forwarded)
}

func TestIdempotencyKeyPresentAndAbsent(t *testing.T) {
	var got string
	var ok bool
	h := withMiddleware(httpx.IdempotencyKey, func(_ http.ResponseWriter, r *http.Request) {
		got, ok = spark.IdempotencyKeyFromContext(r.Context())
	})

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(httpx.IdempotencyKeyHeader, "key-1")
	h.ServeHTTP(httptest.NewRecorder(), req)
	assert.True(t, ok)
	assert.Equal(t, "key-1", got)

	got, ok = "", false
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	assert.False(t, ok)
	assert.Empty(t, got)
}

func TestRequireIdempotencyKeyRejectsAnAbsentKey(t *testing.T) {
	var reached int
	h := withMiddleware(httpx.RequireIdempotencyKey, func(http.ResponseWriter, *http.Request) {
		reached++
	})

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/", nil))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.JSONEq(t, `{"data":null,"error":"httpx: Idempotency-Key header is required"}`, w.Body.String())
	assert.Zero(t, reached)

	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set(httpx.IdempotencyKeyHeader, "key-1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 1, reached)
}

type errLogger struct{ errs int }

func (l *errLogger) Debug(context.Context, string, ...any)        {}
func (l *errLogger) Info(context.Context, string, ...any)         {}
func (l *errLogger) Warn(context.Context, string, ...any)         {}
func (l *errLogger) Error(context.Context, string, error, ...any) { l.errs++ }

func TestRecoverTurnsPanicIntoEnvelope(t *testing.T) {
	l := &errLogger{}
	h := withMiddleware(httpx.Recover(l), func(http.ResponseWriter, *http.Request) {
		panic("kaboom")
	})

	w := httptest.NewRecorder()
	require.NotPanics(t, func() {
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	})

	assert.Equal(t, 500, w.Code)
	assert.JSONEq(t, `{"data":null,"error":"internal server error"}`, w.Body.String())
	assert.Equal(t, 1, l.errs)
}

func TestRecoverPassesThroughWhenNoPanic(t *testing.T) {
	l := &errLogger{}
	h := withMiddleware(httpx.Recover(l), func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, "fine")
	})

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))

	assert.Equal(t, 200, w.Code)
	assert.Equal(t, 0, l.errs)
}

func TestRecoverRepanicsErrAbortHandler(t *testing.T) {
	l := &errLogger{}
	h := withMiddleware(httpx.Recover(l), func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	})

	w := httptest.NewRecorder()
	assert.PanicsWithError(t, http.ErrAbortHandler.Error(), func() {
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	})

	assert.Equal(t, 0, l.errs)
	assert.Empty(t, w.Body.String())
}

func TestRecoverRepanicsWrappedErrAbortHandler(t *testing.T) {
	l := &errLogger{}
	h := withMiddleware(httpx.Recover(l), func(http.ResponseWriter, *http.Request) {
		panic(fmt.Errorf("copying response: %w", http.ErrAbortHandler))
	})

	assert.Panics(t, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	})
	assert.Equal(t, 0, l.errs)
}

func TestRecoverLeavesAlreadyWrittenResponseAlone(t *testing.T) {
	l := &errLogger{}
	h := withMiddleware(httpx.Recover(l), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"partial":`))
		panic("kaboom")
	})

	w := httptest.NewRecorder()
	require.NotPanics(t, func() {
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	})

	assert.Equal(t, 200, w.Code)
	assert.Equal(t, `{"data":{"partial":`, w.Body.String())
	assert.Equal(t, 1, l.errs)
}

func TestRecoverLeavesResponseAloneAfterBareWrite(t *testing.T) {
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		panic("kaboom")
	})

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))

	assert.Equal(t, "partial", w.Body.String())
}

func TestRecoverWritesNoEnvelopeAfterFlush(t *testing.T) {
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, http.NewResponseController(w).Flush())
		panic("kaboom")
	})

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))

	assert.True(t, w.Flushed)
	assert.Empty(t, w.Body.String())
}

type plainWriter struct{ rec *httptest.ResponseRecorder }

func (w plainWriter) Header() http.Header         { return w.rec.Header() }
func (w plainWriter) Write(b []byte) (int, error) { return w.rec.Write(b) }
func (w plainWriter) WriteHeader(code int)        { w.rec.WriteHeader(code) }

func TestRecoverStillWritesEnvelopeAfterRejectedFlush(t *testing.T) {
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		assert.ErrorIs(t, http.NewResponseController(w).Flush(), http.ErrNotSupported)
		panic("kaboom")
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(plainWriter{rec: rec}, httptest.NewRequest("GET", "/", nil))

	assert.Equal(t, 500, rec.Code)
	assert.Equal(t, `{"data":null,"error":"internal server error"}`, rec.Body.String())
}

func TestRecoverHijacksThroughUnwrapOnlyWrapper(t *testing.T) {
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		require.NoError(t, err)
		panic("kaboom")
	})

	h.ServeHTTP(unwrapOnlyWriter{inner: rec}, httptest.NewRequest("GET", "/ws", nil))

	assert.True(t, rec.hijacked)
	assert.Empty(t, rec.Body.String())
}

func TestRecoverReportsHijackUnsupported(t *testing.T) {
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		assert.ErrorIs(t, err, http.ErrNotSupported)
		panic("kaboom")
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(plainWriter{rec: rec}, httptest.NewRequest("GET", "/", nil))

	assert.Equal(t, 500, rec.Code)
}

func TestRecoverWritesNoEnvelopeAfterHijack(t *testing.T) {
	rec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := withMiddleware(httpx.Recover(&errLogger{}), func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := http.NewResponseController(w).Hijack()
		require.NoError(t, err)
		panic("kaboom")
	})

	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ws", nil))

	assert.True(t, rec.hijacked)
	assert.Empty(t, rec.Body.String())
}

func TestRecoverAcceptsNilLogger(t *testing.T) {
	h := withMiddleware(httpx.Recover(nil), func(http.ResponseWriter, *http.Request) {
		panic("kaboom")
	})

	w := httptest.NewRecorder()
	require.NotPanics(t, func() {
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	})
	assert.Equal(t, 500, w.Code)
}

func TestMaxBodyRejectsADeclaredOversizedBody(t *testing.T) {
	var reached bool
	h := withMiddleware(httpx.MaxBody(16), func(http.ResponseWriter, *http.Request) { reached = true })

	req := httptest.NewRequest("POST", "/x", strings.NewReader(strings.Repeat("a", 64)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.JSONEq(t, `{"data":null,"error":"request body too large"}`, w.Body.String())
	assert.False(t, reached, "the handler must not run")
}

func TestMaxBodyCapsAnUnderdeclaredBody(t *testing.T) {
	var readErr error
	h := withMiddleware(httpx.MaxBody(16), func(_ http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(r.Body)
	})

	req := httptest.NewRequest("POST", "/x", strings.NewReader(strings.Repeat("a", 64)))
	req.ContentLength = -1
	h.ServeHTTP(httptest.NewRecorder(), req)

	var tooLarge *http.MaxBytesError
	assert.ErrorAs(t, readErr, &tooLarge)
}

func TestMaxBodyPassesAnAcceptableBodyThrough(t *testing.T) {
	var got string
	h := withMiddleware(httpx.MaxBody(1<<20), func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	})

	req := httptest.NewRequest("POST", "/x", strings.NewReader(`{"a":1}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	assert.Equal(t, 200, w.Code)
	assert.Equal(t, `{"a":1}`, got)
}

func TestMaxBodyIgnoresABodylessRequest(t *testing.T) {
	var reached bool
	h := withMiddleware(httpx.MaxBody(16), func(http.ResponseWriter, *http.Request) { reached = true })

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil))

	assert.True(t, reached)
}
