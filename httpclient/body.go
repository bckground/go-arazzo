package httpclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/url"
	"strings"

	"github.com/bckground/go-arazzo/engine"
)

type encodedBody struct {
	reader      io.Reader
	contentType string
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
		return encodedBody{}, fmt.Errorf("httpclient: %s bodies are not supported", mt)
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		if data, err = json.Marshal(b.Payload); err != nil {
			return encodedBody{}, fmt.Errorf("httpclient: json body: %w", err)
		}
	case mt == "application/x-www-form-urlencoded":
		m, ok := b.Payload.(map[string]any)
		if !ok {
			return encodedBody{}, fmt.Errorf("httpclient: form body must be an object, got %T", b.Payload)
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
		case string:
			data = []byte(p)
		case []byte:
			data = p
		default:
			return encodedBody{}, fmt.Errorf(
				"httpclient: %q body must be string or bytes, got %T",
				b.ContentType,
				b.Payload,
			)
		}
	}
	return encodedBody{reader: bytes.NewReader(data), contentType: b.ContentType}, nil
}
