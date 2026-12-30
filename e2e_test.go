package arazzo_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bckground/go-arazzo/engine"
	"github.com/bckground/go-arazzo/httpclient"
	"github.com/bckground/go-arazzo/internal/replay"
	"github.com/speakeasy-api/openapi/arazzo"
)

const apiKey = "s3cret-key-9f2c"

var inputs = map[string]any{"ownerId": json.Number("42"), "adopter": "ana"}

// api is a test server for the adoptions API. It checks every request and
// counts them by "METHOD path".
type api struct {
	*httptest.Server
	mu     sync.Mutex
	counts map[string]int
}

func newAPI(t *testing.T) *api {
	t.Helper()
	a := &api{counts: map[string]int{}}
	a.Server = httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		a.mu.Lock()
		a.counts[key]++
		n := a.counts[key]
		a.mu.Unlock()

		fail := func(msg string) {
			t.Errorf("%s: %s", key, msg)
			http.Error(w, msg, http.StatusBadRequest)
		}
		if got := r.Header.Get("X-API-Key"); got != apiKey {
			fail("api key header: " + got)
			return
		}
		if r.URL.Query().Has("api_key") || strings.Contains(r.URL.RawQuery, apiKey) {
			fail("api key in query")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch key {
		case "GET /owners/42/pets":
			if r.URL.Query().Get("status") != "available" || r.Header.Get("X-Trace") != "e2e" {
				fail("query " + r.URL.RawQuery + ", trace " + r.Header.Get("X-Trace"))
				return
			}
			_, _ = io.WriteString(w, `{"pets": [{"id": 7, "name": "rex"}, {"id": 8, "name": "tom"}]}`)
		case "POST /pets/7/adoptions":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
				r.Header.Get("Content-Type") != "application/json" ||
				!reflect.DeepEqual(body, map[string]any{"adopter": "ana", "pet": "rex"}) {
				fail("body")
				return
			}
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id": "a-1"}`)
		case "GET /adoptions/a-1":
			_, _ = io.WriteString(w, `{"state": "confirmed", "fee": 12.5}`)
		default:
			fail("unexpected request")
		}
	}))
	return a
}

// workflow loads the fixtures from disk and compiles the adopt workflow.
func workflow(t *testing.T, a *api, maxRetryDelay time.Duration) (*engine.Workflow, engine.Clients) {
	t.Helper()
	w, sources := load(t, "adopt.arazzo.yaml", "adopt", maxRetryDelay)
	hc := a.Client() // sets a.URL
	client, err := httpclient.New(sources.Get("adoptions").OpenAPI,
		httpclient.ClientOptions.BaseURL(a.URL),
		httpclient.ClientOptions.HTTPClient(hc),
		httpclient.ClientOptions.Secrets(func(_ context.Context, key string) (string, error) {
			if key != "api_key" {
				return "", httpclient.ErrSecretNotFound
			}
			return apiKey, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return w, engine.Clients{"adoptions": client}
}

// load reads file from testdata and compiles its workflow workflowID.
func load(
	t *testing.T,
	file, workflowID string,
	maxRetryDelay time.Duration,
) (*engine.Workflow, *arazzo.SourceDocuments) {
	t.Helper()
	ctx := context.Background()
	path, err := filepath.Abs(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := arazzo.Unmarshal(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	sources, errs := arazzo.LoadSourceDescriptions(ctx, doc, arazzo.LoadSourcesOptions{DocumentLocation: path})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	d, err := engine.NewDocument(ctx, doc, sources)
	if err != nil {
		t.Fatal(err)
	}
	w, err := engine.Compile(ctx, d, workflowID,
		engine.Config{MaxRetryDelay: maxRetryDelay})
	if err != nil {
		t.Fatal(err)
	}
	return w, sources
}

// recorder keeps what crosses the engine boundary.
type recorder struct {
	engine.Client
	mu    sync.Mutex
	seen  []any
	calls int
}

func (r *recorder) Do(ctx context.Context, c engine.Call) (engine.Result, error) {
	res, err := r.Client.Do(ctx, c)
	r.mu.Lock()
	r.seen = append(r.seen, c, res)
	r.calls++
	r.mu.Unlock()
	return res, err
}

var wantOutputs = map[string]any{
	"petId":      json.Number("7"),
	"adoptionId": "a-1",
	"state":      "confirmed",
	"fee":        json.Number("12.5"),
}

func wantCounts() map[string]int {
	return map[string]int{"GET /owners/42/pets": 1, "POST /pets/7/adoptions": 2, "GET /adoptions/a-1": 1}
}

// noSecretRaw fails if res.Body holds the key; JSON encoding would hide it in base64.
func noSecretRaw(t *testing.T, res engine.Result) {
	t.Helper()
	if bytes.Contains(res.Body, []byte(apiKey)) {
		t.Errorf("secret leaked in body: %s", res.Body)
	}
}

func noSecret(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(apiKey)) {
		t.Errorf("secret leaked: %s", b)
	}
}

func TestEndToEndRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAPI(t)
		w, clients := workflow(t, a, 50*time.Millisecond)
		rec := &recorder{Client: clients["adoptions"]}
		exec, err := w.Bind(engine.Clients{"adoptions": rec})
		if err != nil {
			t.Fatal(err)
		}

		start := time.Now()
		out, err := exec.Run(context.Background(), inputs)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(out, wantOutputs) {
			t.Errorf("outputs = %#v, want %#v", out, wantOutputs)
		}
		if !reflect.DeepEqual(a.counts, wantCounts()) {
			t.Errorf("requests = %v, want %v", a.counts, wantCounts())
		}
		// Retry-After: 1 is clamped to 50ms.
		if elapsed != 50*time.Millisecond {
			t.Errorf("elapsed %v, want clamped retry delay of 50ms", elapsed)
		}
		if rec.calls != 4 {
			t.Errorf("calls = %d, want 4", rec.calls)
		}
		noSecret(t, rec.seen)
		for _, v := range rec.seen {
			if r, ok := v.(engine.Result); ok {
				noSecretRaw(t, r)
			}
		}
		noSecret(t, out)
		for _, v := range rec.seen {
			c, ok := v.(engine.Call)
			if !ok {
				continue
			}
			want := []engine.SecurityRequirement{{{Key: "api_key", Type: "apiKey", In: "header", Name: "X-API-Key"}}}
			if !reflect.DeepEqual(c.Security, want) {
				t.Errorf("call %d security = %+v, want %+v", c.Seq, c.Security, want)
			}
		}
	})
}

func TestEndToEndReplay(t *testing.T) {
	plain := newAPI(t)
	w, clients := workflow(t, plain, 50*time.Millisecond)
	exec, err := w.Bind(clients)
	if err != nil {
		t.Fatal(err)
	}
	want, err := exec.Run(context.Background(), inputs)
	if err != nil {
		t.Fatal(err)
	}

	a := newAPI(t)
	w, clients = workflow(t, a, 2*time.Second)
	if _, err := w.Bind(clients); err != nil {
		t.Fatal(err)
	}
	eng := replay.New(replay.Options{
		Start: func() (replay.Machine, error) { return w.Start(inputs) },
		Execute: func(c engine.Call) engine.Result {
			res, err := clients.Do(context.Background(), c)
			if err != nil {
				return engine.Result{Err: err.Error()}
			}
			return res
		},
		Crash: func(int) bool { return true },
	})
	out, err := eng.Run()
	if err != nil {
		t.Fatal(err)
	}
	if out.Failure != nil {
		t.Fatalf("failure: %+v", out.Failure)
	}
	if !reflect.DeepEqual(out.Outputs, want) || !reflect.DeepEqual(out.Outputs, wantOutputs) {
		t.Errorf("outputs = %#v, want %#v", out.Outputs, want)
	}
	if !reflect.DeepEqual(a.counts, wantCounts()) {
		t.Errorf("requests = %v, want %v", a.counts, wantCounts())
	}
	if got := eng.Slept(); got != time.Second {
		t.Errorf("slept %v, want 1s: Retry-After, not retryAfter (30s) and not clamped", got)
	}
	calls := 0
	for _, ev := range eng.History() {
		if ev.Kind != replay.Scheduled {
			continue
		}
		var c engine.Call
		if err := json.Unmarshal(ev.Command, &c); err != nil {
			t.Fatal(err)
		}
		if c.Source == "" { // a Sleep has no source
			continue
		}
		calls++
		if n := eng.Executions(ev.Seq); n != 1 {
			t.Errorf("seq %d executed %d times", ev.Seq, n)
		}
	}
	if calls != 4 {
		t.Errorf("scheduled calls = %d, want 4", calls)
	}
	noSecret(t, eng.History())
	for _, ev := range eng.History() {
		if ev.Result != nil {
			noSecretRaw(t, *ev.Result)
		}
	}
	noSecret(t, out)
}

// attach puts a File in place of a multipart payload's "file" member, as a
// host streaming files from storage would.
type attach struct {
	engine.Client
	file func() httpclient.File
}

func (a attach) Do(ctx context.Context, c engine.Call) (engine.Result, error) {
	if c.Body != nil && strings.HasPrefix(c.Body.ContentType, "multipart/") {
		payload := maps.Clone(c.Body.Payload.(map[string]any))
		payload["file"] = a.file()
		c.Body = &engine.Body{ContentType: c.Body.ContentType, Payload: payload}
	}
	return a.Client.Do(ctx, c)
}

func TestEndToEndFiles(t *testing.T) {
	content := "%PDF-1.7\n\x00\xff\xfe"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /documents":
			f, h, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			got, _ := io.ReadAll(f)
			if string(got) != content || h.Filename != "report.pdf" ||
				h.Header.Get("Content-Type") != "application/pdf" || r.FormValue("title") != "Q4" ||
				r.ContentLength < 0 {
				http.Error(w, "unexpected upload", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id": "d-1"}`)
		case "GET /documents/d-1/content":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, content)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	w, sources := load(t, "files.arazzo.yaml", "upload", time.Second)
	client, err := httpclient.New(sources.Get("documents").OpenAPI, httpclient.ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	exec, err := w.Bind(engine.Clients{"documents": attach{client, func() httpclient.File {
		return httpclient.File{
			Name:        "report.pdf",
			ContentType: "application/pdf",
			Size:        int64(len(content)),
			Body:        strings.NewReader(content),
		}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Run(context.Background(), map[string]any{"title": "Q4"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": "d-1", "content": base64.StdEncoding.EncodeToString([]byte(content))}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("outputs = %#v, want %#v", out, want)
	}
}

// TestEndToEndCompensation: the charge succeeds, shipping fails, and the
// refund reaches the server with the charge's ID.
func TestEndToEndCompensation(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		seen = append(seen, key)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch key {
		case "POST /charges":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id": "c-3"}`)
		case "POST /shipments":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{}`)
		case "DELETE /charges/c-3":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	w, sources := load(t, "compensate.arazzo.yaml", "placeOrder", time.Second)
	client, err := httpclient.New(sources.Get("shop").OpenAPI, httpclient.ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	exec, err := w.Bind(engine.Clients{"shop": client})
	if err != nil {
		t.Fatal(err)
	}
	_, err = exec.Run(context.Background(), nil)
	var we *engine.WorkflowError
	if !errors.As(err, &we) || we.Failure.Step != "ship" || len(we.Compensations) != 0 {
		t.Fatalf("err = %v, want a failure at ship with every compensation completed", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"POST /charges", "POST /shipments", "DELETE /charges/c-3"}; !slices.Equal(seen, want) {
		t.Errorf("requests = %v, want %v", seen, want)
	}
}
