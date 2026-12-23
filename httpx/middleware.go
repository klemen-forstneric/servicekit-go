package httpx

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"

	"github.com/google/uuid"

	"github.com/klemen-forstneric/ember"
	"github.com/klemen-forstneric/ember/correlation"
	"github.com/klemen-forstneric/spark"
)

func CorrelationID(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get(CorrelationIDHeader)
	if id == "" {
		id = uuid.NewString()
	}

	w.Header().Set(CorrelationIDHeader, id)
	r.Header.Set(CorrelationIDHeader, id)

	Next(w, r.WithContext(correlation.NewContext(r.Context(), id)))
}

func IdempotencyKey(w http.ResponseWriter, r *http.Request) {
	if v := r.Header.Get(IdempotencyKeyHeader); v != "" {
		r = r.WithContext(spark.WithIdempotencyKey(r.Context(), v))
	}
	Next(w, r)
}

func RequireIdempotencyKey(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(IdempotencyKeyHeader) == "" {
		Error(w, http.StatusBadRequest, ErrNoIdempotencyKey)
		return
	}
	Next(w, r)
}

func Recover(l ember.LoggerCtx) http.HandlerFunc {
	if l == nil {
		l = ember.NopLogger
	}

	return func(w http.ResponseWriter, r *http.Request) {
		cw := &commitWriter{ResponseWriter: w}

		defer func() { //nolint:contextcheck // false alarm: the log call gets r.Context()
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v) //nolint:no-panic // net/http needs ErrAbortHandler to reach it
			}
			l.Error(r.Context(), "Panic serving HTTP request", fmt.Errorf("%v", v),
				"method", r.Method,
				"path", r.URL.Path,
				"stack", string(debug.Stack()),
			)
			if !cw.committed {
				Error(cw, http.StatusInternalServerError, ErrInternal)
			}
		}()

		Next(cw, r)
	}
}

// commitWriter
type commitWriter struct {
	http.ResponseWriter
	committed bool
}

func (w *commitWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *commitWriter) WriteHeader(code int) {
	w.committed = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *commitWriter) Write(b []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(b)
}

func (w *commitWriter) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return err
	}
	w.committed = true
	return nil
}

func (w *commitWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.committed = true
	return conn, rw, nil
}

func MaxBody(n int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > n {
			Error(w, http.StatusRequestEntityTooLarge, ErrBodyTooLarge)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, n)
		Next(w, r)
	}
}
