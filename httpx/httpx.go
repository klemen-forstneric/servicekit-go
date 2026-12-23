package httpx

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
)

const (
	CorrelationIDHeader  = "Correlation-ID"
	IdempotencyKeyHeader = "Idempotency-Key"
	CallerHeader         = "X-Caller"
	CallerClientHeader   = "X-Client"
)

var (
	ErrNotFound         = errors.New("not found")
	ErrMethodNotAllowed = errors.New("method not allowed")
	ErrInternal         = errors.New("internal server error")
	ErrBodyTooLarge     = errors.New("request body too large")
	ErrNoIdempotencyKey = errors.New("httpx: Idempotency-Key header is required")
)

// envelope
type envelope struct {
	Data  any     `json:"data"`
	Error *string `json:"error"`
}

func write(w http.ResponseWriter, status int, data any, errMsg *string) {
	body, err := json.Marshal(envelope{
		Data:  data,
		Error: errMsg,
	}, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		Error(w, http.StatusInternalServerError, ErrInternal)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func UnmarshalJSON(r *http.Request, v any, opts ...json.Options) error {
	return json.UnmarshalRead(r.Body, v, opts...)
}

func JSON(w http.ResponseWriter, status int, data any) {
	write(w, status, data, nil)
}

func EmptyJSON(w http.ResponseWriter, status int) {
	write(w, status, nil, nil)
}

func Error(w http.ResponseWriter, status int, err error) {
	msg := err.Error()
	write(w, status, nil, &msg)
}

func NotFound(w http.ResponseWriter, _ *http.Request) {
	Error(w, http.StatusNotFound, ErrNotFound)
}

func MethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	Error(w, http.StatusMethodNotAllowed, ErrMethodNotAllowed)
}

func SetupHealthRoutes(mux *Mux) {
	health := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}

	mux.Get("/{$}", health)
	mux.Get("/health", health)
}
