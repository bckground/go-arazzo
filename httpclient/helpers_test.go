package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/speakeasy-api/openapi/openapi"
)

type recorder struct {
	mu   sync.Mutex
	reqs []*http.Request
	body [][]byte
}

func (r *recorder) last(t *testing.T) (*http.Request, []byte) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) == 0 {
		t.Fatal("server saw no request")
	}
	i := len(r.reqs) - 1
	return r.reqs[i], r.body[i]
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func (r *recorder) handler(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.body = append(r.body, b)
	r.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Reply", "yes")
	w.WriteHeader(http.StatusTeapot)
	_, _ = w.Write([]byte("hello"))
}

func newServer(t *testing.T) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	t.Cleanup(srv.Close)
	return srv, rec
}

func parseDoc(t *testing.T, yaml string) *openapi.OpenAPI {
	t.Helper()
	doc, _, err := openapi.Unmarshal(context.Background(), strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return doc
}

const emptyDoc = `
openapi: 3.1.0
info: {title: t, version: "1"}
paths: {}
`
