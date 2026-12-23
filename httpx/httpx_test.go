package httpx_test

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/httpx"
)

func TestJSONEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.JSON(w, http.StatusOK, map[string]int{"x": 1})

	assert.Equal(t, 200, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, `{"data":{"x":1},"error":null}`, w.Body.String())
}

func TestEmptyJSONEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.EmptyJSON(w, http.StatusAccepted)

	assert.Equal(t, 202, w.Code)
	assert.Equal(t, `{"data":null,"error":null}`, w.Body.String())
}

func TestErrorEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.Error(w, http.StatusBadRequest, errors.New("boom"))

	assert.Equal(t, 400, w.Code)
	assert.Equal(t, `{"data":null,"error":"boom"}`, w.Body.String())
}

func TestErrorKeepsItsStatusOnInvalidUTF8(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.Error(w, http.StatusBadRequest, errors.New("bad id \xff"))

	assert.Equal(t, 400, w.Code)
	assert.Equal(t, "{\"data\":null,\"error\":\"bad id \ufffd\"}", w.Body.String())
}

func TestJSONWritesANilSliceAsAnEmptyArray(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.JSON(w, http.StatusOK, []int(nil))

	assert.Equal(t, `{"data":[],"error":null}`, w.Body.String())
}

func TestNotFoundEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.NotFound(w, httptest.NewRequest("GET", "/nope", nil))

	assert.Equal(t, 404, w.Code)
	assert.Equal(t, `{"data":null,"error":"not found"}`, w.Body.String())
}

func TestMethodNotAllowedEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.MethodNotAllowed(w, httptest.NewRequest("POST", "/x", nil))

	assert.Equal(t, 405, w.Code)
	assert.Equal(t, `{"data":null,"error":"method not allowed"}`, w.Body.String())
}

// Encoding after WriteHeader would commit a success status and then emit a
// truncated body.
func TestJSONUnmarshalableValueYieldsErrorEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	httpx.JSON(w, http.StatusOK, struct {
		Ch chan int `json:"ch"`
	}{make(chan int)})

	assert.Equal(t, 500, w.Code)
	assert.Equal(t, `{"data":null,"error":"internal server error"}`, w.Body.String())
}

func TestHealthRoutes(t *testing.T) {
	mux := http.NewServeMux()
	httpx.SetupHealthRoutes(mux)

	for _, path := range []string{"/", "/health"} {
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest("GET", path, nil))

		require.Equal(t, 200, resp.Code, path)
		body, _ := io.ReadAll(resp.Body)
		assert.Equal(t, `{"status":"ok"}`, string(body))
	}
}

// The health handler is registered for the exact root, not as a catch-all, so
// an unregistered path still falls through to the mux's own 404.
func TestHealthRootIsExactNotCatchAll(t *testing.T) {
	mux := http.NewServeMux()
	httpx.SetupHealthRoutes(mux)

	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest("GET", "/something-else", nil))

	assert.Equal(t, 404, resp.Code)
}

type unmarshalTarget struct {
	Items []struct {
		N int `json:"n"`
	} `json:"items"`
}

func TestUnmarshalJSON(t *testing.T) {
	var got unmarshalTarget
	err := httpx.UnmarshalJSON(httptest.NewRequest("POST", "/", strings.NewReader(`{"items":[{"n":3}]}`+"\n")), &got)

	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	assert.Equal(t, 3, got.Items[0].N)
}

func TestUnmarshalJSONRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, reason string }{
		"empty body":     {``, "EOF"},
		"malformed":      {`{`, "EOF"},
		"duplicate key":  {`{"items":[],"items":[]}`, "duplicate"},
		"trailing value": {`{"items":[]}{}`, "after top-level value"},
		"wrong type":     {`{"items":[{"n":1},{"n":"x"}]}`, "/items/1/n"},
	} {
		t.Run(name, func(t *testing.T) {
			var got unmarshalTarget
			err := httpx.UnmarshalJSON(httptest.NewRequest("POST", "/", strings.NewReader(tc.body)), &got)

			assert.ErrorContains(t, err, tc.reason)
		})
	}
}

func TestUnmarshalJSONRejectsUnknownFieldsOnlyWhenAsked(t *testing.T) {
	request := func() *http.Request {
		return httptest.NewRequest("POST", "/", strings.NewReader(`{"nope":1}`))
	}

	assert.NoError(t, httpx.UnmarshalJSON(request(), &unmarshalTarget{}))
	assert.ErrorContains(t, httpx.UnmarshalJSON(request(), &unmarshalTarget{}, json.RejectUnknownMembers(true)), `"nope"`)
}

func TestUnmarshalJSONKeepsTheBodyLimitError(t *testing.T) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"items":[]}`))
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, 5)

	var tooLarge *http.MaxBytesError
	assert.ErrorAs(t, httpx.UnmarshalJSON(r, &unmarshalTarget{}), &tooLarge)
}
