package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/klemen-forstneric/servicekit-go/httpx"
)

// viewerKey
type viewerKey struct{}

// muxSuite
type muxSuite struct {
	suite.Suite
	mux   *httpx.Mux
	calls []string
}

func TestMuxSuite(t *testing.T) {
	suite.Run(t, new(muxSuite))
}

func (s *muxSuite) SetupTest() {
	s.mux = httpx.NewMux()
	s.calls = nil
}

func (s *muxSuite) middleware(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.calls = append(s.calls, name+" in")
		httpx.Next(w, r)
		s.calls = append(s.calls, name+" out")
	}
}

func (s *muxSuite) handler(w http.ResponseWriter, r *http.Request) {
	s.calls = append(s.calls, "handler")
	httpx.JSON(w, http.StatusOK, r.PathValue("id"))
}

func (s *muxSuite) serve(method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func (s *muxSuite) TestRunsMiddlewareInOrderAroundTheHandler() {
	s.mux.Use(s.middleware("first"), s.middleware("second"))
	s.mux.Get("/items/{id}", s.middleware("route"), s.handler)

	rec := s.serve("GET", "/items/7")

	s.JSONEq(`{"data":"7","error":null}`, rec.Body.String())
	s.Equal([]string{
		"first in",
		"second in",
		"route in",
		"handler",
		"route out",
		"second out",
		"first out",
	}, s.calls)
}

func (s *muxSuite) TestKeepsRouteMiddlewareOnItsOwnRoute() {
	s.mux.Get("/guarded", s.middleware("route"), s.handler)
	s.mux.Get("/open", s.handler)

	s.serve("GET", "/open")

	s.Equal([]string{"handler"}, s.calls)
}

func (s *muxSuite) TestStopsWhenMiddlewareDoesNotCallNext() {
	s.mux.Get("/items", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}, s.handler)

	rec := s.serve("GET", "/items")

	s.Equal(http.StatusForbidden, rec.Code)
	s.Empty(s.calls)
}

func (s *muxSuite) TestPassesAChangedRequestOn() {
	var viewer any
	s.mux.Use(func(w http.ResponseWriter, r *http.Request) {
		httpx.Next(w, r.WithContext(context.WithValue(r.Context(), viewerKey{}, "usr_1")))
	}, s.middleware("second"))
	s.mux.Get("/items", func(_ http.ResponseWriter, r *http.Request) {
		viewer = r.Context().Value(viewerKey{})
	})

	s.serve("GET", "/items")

	s.Equal("usr_1", viewer)
}

func (s *muxSuite) TestRunsMiddlewareForAnUnknownRoute() {
	s.mux.Use(s.middleware("first"))

	rec := s.serve("GET", "/nope")

	s.Equal(http.StatusNotFound, rec.Code)
	s.Equal([]string{"first in", "first out"}, s.calls)
}

func (s *muxSuite) TestAnswers500WhenARouteHasNoHandler() {
	s.mux.Get("/items", s.middleware("route"))

	rec := s.serve("GET", "/items")

	s.Equal(http.StatusInternalServerError, rec.Code)
	s.JSONEq(`{"data":null,"error":"internal server error"}`, rec.Body.String())
}

func (s *muxSuite) TestAnswers500WhenMiddlewareDropsTheContext() {
	s.mux.Get("/items", func(w http.ResponseWriter, r *http.Request) {
		httpx.Next(w, r.WithContext(context.Background()))
	}, s.handler)

	rec := s.serve("GET", "/items")

	s.Equal(http.StatusInternalServerError, rec.Code)
	s.Empty(s.calls)
}

func (s *muxSuite) TestRegistersEachMethod() {
	for method, register := range map[string]func(string, ...http.HandlerFunc){
		http.MethodGet:    s.mux.Get,
		http.MethodPost:   s.mux.Post,
		http.MethodPut:    s.mux.Put,
		http.MethodPatch:  s.mux.Patch,
		http.MethodDelete: s.mux.Delete,
	} {
		register("/"+method, s.handler)

		s.Equal(http.StatusOK, s.serve(method, "/"+method).Code, method)
		s.Equal(http.StatusMethodNotAllowed, s.serve(http.MethodOptions, "/"+method).Code, method)
	}
}
