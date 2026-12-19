package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/bckground/go-arazzo/engine"
)

// stream returns s as a reader net/http cannot size.
func stream(s string) io.Reader { return iotest.HalfReader(strings.NewReader(s)) }

func post(t *testing.T, body *engine.Body, params ...engine.Parameter) (*recorder, error) {
	t.Helper()
	srv, rec := newServer(t)
	c, err := New(parseDoc(t, emptyDoc), ClientOptions.BaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), engine.Call{
		Kind:       engine.KindHTTP,
		Operation:  engine.Operation{Method: "post", Path: "/"},
		Parameters: params,
		Body:       body,
	})
	return rec, err
}

func TestFileBody(t *testing.T) {
	tests := []struct {
		name, stepType string
		file           File
		wantType       string
		wantLength     int64
	}{
		{
			"step type wins",
			"application/pdf",
			File{ContentType: "x/y", Size: 3, Body: stream("abc")},
			"application/pdf",
			3,
		},
		{"any range", "*/*", File{ContentType: "image/png", Size: 3, Body: stream("abc")}, "image/png", 3},
		{"type range", "image/*", File{Size: 3, Body: stream("abc")}, "application/octet-stream", 3},
		{"no step type", "", File{ContentType: "text/csv", Size: 3, Body: stream("abc")}, "text/csv", 3},
		{"unknown size", "application/pdf", File{Size: -1, Body: stream("abc")}, "application/pdf", -1},
		{"empty", "application/pdf", File{Size: 0, Body: stream("")}, "application/pdf", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, err := post(t, &engine.Body{ContentType: tt.stepType, Payload: tt.file})
			if err != nil {
				t.Fatal(err)
			}
			req, body := rec.last(t)
			if got := req.Header.Get("Content-Type"); got != tt.wantType {
				t.Errorf("content type = %q, want %q", got, tt.wantType)
			}
			if req.ContentLength != tt.wantLength {
				t.Errorf("content length = %d, want %d", req.ContentLength, tt.wantLength)
			}
			if want := tt.wantLength == -1; (len(req.TransferEncoding) > 0) != want {
				t.Errorf("transfer encoding = %v, want chunked %v", req.TransferEncoding, want)
			}
			want := "abc"
			if tt.wantLength == 0 {
				want = ""
			}
			if string(body) != want {
				t.Errorf("body = %q, want %q", body, want)
			}
		})
	}
}

type part struct {
	disposition, contentType, body string
}

func parts(t *testing.T, contentType string, body []byte) []part {
	t.Helper()
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "multipart/form-data" {
		t.Fatalf("content type %q: %v", contentType, err)
	}
	r := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
	var out []part
	for {
		p, err := r.NextRawPart()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, part{p.Header.Get("Content-Disposition"), p.Header.Get("Content-Type"), string(b)})
	}
}

func TestMultipartBody(t *testing.T) {
	payload := func(known bool) map[string]any {
		size := func(n int64) int64 {
			if known {
				return n
			}
			return -1
		}
		return map[string]any{
			"s":    "hi",
			"meta": map[string]any{"a": json.Number("1"), "b": []any{true}},
			"n":    nil,
			"doc":  File{Name: "a\"b\r\n.txt", ContentType: "text/plain", Size: size(5), Body: stream("hello")},
			"tags": []any{"x", json.Number("2"), false, nil, File{Size: size(2), Body: stream("\x00\xff")}},
		}
	}
	want := []part{
		{`form-data; name="doc"; filename="a\"b%0D%0A.txt"`, "text/plain", "hello"},
		{`form-data; name="meta"`, "application/json", `{"a":1,"b":[true]}`},
		{`form-data; name="s"`, "", "hi"},
		{`form-data; name="tags"`, "", "x"},
		{`form-data; name="tags"`, "", "2"},
		{`form-data; name="tags"`, "", "false"},
		{`form-data; name="tags"; filename="file"`, "application/octet-stream", "\x00\xff"},
	}
	for _, tt := range []struct {
		name  string
		known bool
		param string
	}{
		{"known sizes", true, ""},
		{"unknown size", false, ""},
		{"header parameter keeps the boundary", true, "multipart/form-data"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var params []engine.Parameter
			if tt.param != "" {
				params = []engine.Parameter{{Name: "Content-Type", In: "header", Value: tt.param}}
			}
			rec, err := post(t, &engine.Body{ContentType: "multipart/form-data", Payload: payload(tt.known)}, params...)
			if err != nil {
				t.Fatal(err)
			}
			req, body := rec.last(t)
			got := parts(t, req.Header.Get("Content-Type"), body)
			if len(got) != len(want) {
				t.Fatalf("parts = %q, want %q", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("part %d = %q, want %q", i, got[i], want[i])
				}
			}
			wantLength := int64(len(body))
			if !tt.known {
				wantLength = -1
			}
			if req.ContentLength != wantLength {
				t.Errorf("content length = %d, want %d", req.ContentLength, wantLength)
			}
		})
	}
}

func TestFileMisplaced(t *testing.T) {
	f := File{Size: 1, Body: stream("x")}
	tests := []struct {
		name, contentType string
		payload           any
		where             string
	}{
		{"json root", "application/json", f, `""`},
		{"json nested", "application/json", map[string]any{"a": []any{f}}, `"/a/0"`},
		{"form", "application/x-www-form-urlencoded", map[string]any{"a/b": f}, `"/a~1b"`},
		{"multipart object member", "multipart/form-data", map[string]any{"a": map[string]any{"b": f}}, `"/a/b"`},
		{
			"multipart array object",
			"multipart/form-data",
			map[string]any{"a": []any{map[string]any{"b": f}}},
			`"/a/0/b"`,
		},
		{"multipart root", "multipart/form-data", f, "object"},
		{"multipart other type", "multipart/form-data", map[string]any{"a": 1.5}, `"/a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, err := post(t, &engine.Body{ContentType: tt.contentType, Payload: tt.payload})
			if err == nil || !strings.Contains(err.Error(), tt.where) {
				t.Fatalf("err = %v, want one naming %s", err, tt.where)
			}
			if rec.count() != 0 {
				t.Fatal("request was sent")
			}
		})
	}
}
