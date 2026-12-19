package httpclient

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/bckground/go-arazzo/engine"
)

type encodedBody struct {
	reader      io.Reader
	contentType string
	// length is the streamed body's ContentLength, -1 when unknown; 0 leaves
	// it to http.NewRequest.
	length int64
	// multipart keeps contentType, which holds the boundary, over a step's
	// Content-Type header parameter.
	multipart bool
}

func encodeBody(b *engine.Body) (encodedBody, error) {
	if b == nil {
		return encodedBody{}, nil
	}
	mt, _, err := mime.ParseMediaType(b.ContentType)
	if b.ContentType != "" && err != nil {
		return encodedBody{}, fmt.Errorf("httpclient: content type %q: %w", b.ContentType, err)
	}
	var data []byte
	switch {
	case mt == "multipart/form-data":
		m, ok := b.Payload.(map[string]any)
		if !ok {
			return encodedBody{}, fmt.Errorf("httpclient: multipart body must be an object, got %T", b.Payload)
		}
		return encodeMultipart(m)
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		if err := noFile(mt, b.Payload, ""); err != nil {
			return encodedBody{}, err
		}
		if data, err = json.Marshal(b.Payload); err != nil {
			return encodedBody{}, fmt.Errorf("httpclient: json body: %w", err)
		}
	case mt == "application/x-www-form-urlencoded":
		m, ok := b.Payload.(map[string]any)
		if !ok {
			return encodedBody{}, fmt.Errorf("httpclient: form body must be an object, got %T", b.Payload)
		}
		if err := noFile(mt, m, ""); err != nil {
			return encodedBody{}, err
		}
		vals := url.Values{}
		for k, v := range m {
			if a, ok := v.([]any); ok {
				for _, e := range a {
					vals.Add(k, scalar(e))
				}
			} else {
				vals.Add(k, scalar(v))
			}
		}
		data = []byte(vals.Encode())
	default:
		switch p := b.Payload.(type) {
		case File:
			ct := b.ContentType
			if mt == "" || strings.HasSuffix(mt, "/*") {
				ct = cmp.Or(p.ContentType, "application/octet-stream")
			}
			if p.Size == 0 {
				return encodedBody{reader: http.NoBody, contentType: ct}, nil
			}
			return encodedBody{reader: p.Body, contentType: ct, length: p.Size}, nil
		case string:
			data = []byte(p)
		case []byte:
			data = p
		default:
			return encodedBody{}, fmt.Errorf(
				"httpclient: %q body must be string, bytes or File, got %T",
				b.ContentType,
				b.Payload,
			)
		}
	}
	return encodedBody{reader: bytes.NewReader(data), contentType: b.ContentType}, nil
}

// noFile fails if v holds a File; at is v's JSON Pointer.
func noFile(mt string, v any, at string) error {
	switch v := v.(type) {
	case File:
		return fmt.Errorf(
			"httpclient: %s body: File at %q: a File must be the whole body or a multipart member",
			mt,
			at,
		)
	case []any:
		for i, e := range v {
			if err := noFile(mt, e, at+"/"+strconv.Itoa(i)); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if err := noFile(mt, v[k], at+"/"+pointerEscaper.Replace(k)); err != nil {
				return err
			}
		}
	}
	return nil
}

var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// quoteEscaper escapes a Content-Disposition parameter as mime/multipart does.
var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "%0D", "\n", "%0A")

// encodeMultipart encodes m's members, in key order. Part headers and text
// are buffered; File bodies are streamed.
func encodeMultipart(m map[string]any) (encodedBody, error) {
	var (
		buf    bytes.Buffer
		w      = multipart.NewWriter(&buf)
		body   []io.Reader
		length int64
	)
	flush := func() {
		body = append(body, bytes.NewReader(bytes.Clone(buf.Bytes())))
		if length >= 0 {
			length += int64(buf.Len())
		}
		buf.Reset()
	}
	var add func(name string, v any, at string) error
	add = func(name string, v any, at string) error {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+quoteEscaper.Replace(name)+`"`)
		var text []byte
		switch v := v.(type) {
		case nil:
			return nil
		case File:
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`,
				quoteEscaper.Replace(name), quoteEscaper.Replace(cmp.Or(v.Name, "file"))))
			h.Set("Content-Type", cmp.Or(v.ContentType, "application/octet-stream"))
			if _, err := w.CreatePart(h); err != nil {
				return err
			}
			flush()
			body = append(body, v.Body)
			if v.Size < 0 {
				length = -1
			} else if length >= 0 {
				length += v.Size
			}
			return nil
		case string, json.Number, bool:
			text = []byte(scalar(v))
		case map[string]any:
			if err := noFile("multipart/form-data", v, at); err != nil {
				return err
			}
			var err error
			if text, err = json.Marshal(v); err != nil {
				return fmt.Errorf("httpclient: multipart member %q: %w", at, err)
			}
			h.Set("Content-Type", "application/json")
		case []any:
			for i, e := range v {
				if err := add(name, e, at+"/"+strconv.Itoa(i)); err != nil {
					return err
				}
			}
			return nil
		default:
			return fmt.Errorf("httpclient: multipart member %q: unsupported %T", at, v)
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			return err
		}
		_, err = pw.Write(text)
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if err := add(k, m[k], "/"+pointerEscaper.Replace(k)); err != nil {
			return encodedBody{}, err
		}
	}
	if err := w.Close(); err != nil {
		return encodedBody{}, err
	}
	flush()
	return encodedBody{
		reader:      io.MultiReader(body...),
		contentType: w.FormDataContentType(),
		length:      length,
		multipart:   true,
	}, nil
}
