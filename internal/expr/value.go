// Package expr evaluates Arazzo runtime expressions, criteria, selectors, payload templates and replacements.
package expr

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"regexp"
	"slices"
	"strings"
)

// Version selects the Arazzo expression grammar.
type Version int

// Arazzo expression grammar versions.
const (
	V10 Version = iota
	V11
)

// ErrUnsupported marks features the package does not implement.
var ErrUnsupported = errors.New("unsupported")

var jsonNumberRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// Normalize converts any Go value into the value model (numbers become
// json.Number). A json.Number that is not a JSON number is an error.
func Normalize(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool:
		return x, nil
	case json.Number:
		if !jsonNumberRe.MatchString(string(x)) {
			return nil, fmt.Errorf("json.Number %q is not a JSON number", string(x))
		}
		return x, nil
	case string:
		return validUTF8(x), nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := Normalize(e)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			n, err := Normalize(x[k])
			if err != nil {
				return nil, err
			}
			out[validUTF8(k)] = n
		}
		return out, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeJSON(b)
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON value")
	}
	return v, nil
}

// DecodeBody decodes a response body or message payload: JSON media types
// (application/json, +json) are parsed; empty contentType is parsed as JSON if
// valid, else string; other textual types (text/*, XML, form) and unparsable
// ones are strings; the rest is binary, a standard base64 string; an empty body
// is nil.
func DecodeBody(contentType string, body []byte) any {
	if len(body) == 0 {
		return nil
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		mt = ""
	}
	isJSON := contentType == "" || mt == "application/json" || strings.HasSuffix(mt, "+json")
	if isJSON {
		if v, err := decodeJSON(body); err == nil {
			return v
		}
	}
	if !isJSON && mt != "" && !textual(mt) {
		return base64.StdEncoding.EncodeToString(body)
	}
	return validUTF8(string(body))
}

func textual(mt string) bool {
	return strings.HasPrefix(mt, "text/") || mt == "application/xml" || strings.HasSuffix(mt, "+xml") ||
		mt == "application/x-www-form-urlencoded"
}

// validUTF8 replaces invalid UTF-8 as encoding/json does, so values survive JSON round trips.
func validUTF8(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}
