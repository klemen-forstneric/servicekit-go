package httpx

import (
	"context"
	"net/http"
	"slices"
)

// chainKey
type chainKey struct{}

// chain
type chain []http.HandlerFunc

func (c chain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if len(c) == 0 {
		Error(w, http.StatusInternalServerError, ErrInternal)
		return
	}
	c[0](w, r.WithContext(context.WithValue(r.Context(), chainKey{}, c[1:])))
}

func Next(w http.ResponseWriter, r *http.Request) {
	next, _ := r.Context().Value(chainKey{}).(chain)
	next.ServeHTTP(w, r)
}

// Mux
type Mux struct {
	mux        *http.ServeMux
	middleware chain
}

func NewMux() *Mux {
	return &Mux{
		mux:        http.NewServeMux(),
		middleware: nil,
	}
}

func (m *Mux) Use(hs ...http.HandlerFunc) {
	m.middleware = append(m.middleware, hs...)
}

func (m *Mux) Handle(pattern string, hs ...http.HandlerFunc) {
	m.mux.Handle(pattern, chain(hs))
}

func (m *Mux) Get(path string, hs ...http.HandlerFunc) {
	m.Handle(http.MethodGet+" "+path, hs...)
}

func (m *Mux) Post(path string, hs ...http.HandlerFunc) {
	m.Handle(http.MethodPost+" "+path, hs...)
}

func (m *Mux) Put(path string, hs ...http.HandlerFunc) {
	m.Handle(http.MethodPut+" "+path, hs...)
}

func (m *Mux) Patch(path string, hs ...http.HandlerFunc) {
	m.Handle(http.MethodPatch+" "+path, hs...)
}

func (m *Mux) Delete(path string, hs ...http.HandlerFunc) {
	m.Handle(http.MethodDelete+" "+path, hs...)
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	append(slices.Clip(m.middleware), m.mux.ServeHTTP).ServeHTTP(w, r)
}
