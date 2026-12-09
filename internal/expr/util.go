package expr

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/speakeasy-api/openapi/jsonpointer"
)

// mergeRefs returns the sorted union of step ID lists; nil when empty.
func mergeRefs(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// stringify renders v for embedding: strings as-is, nil as empty, scalars by
// literal text, structures as compact JSON with sorted keys.
func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return string(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
}

func clone(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = clone(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = clone(e)
		}
		return out
	}
	return v
}

// validPointer checks RFC 6901 syntax; the empty pointer (whole document) is valid.
func validPointer(p string) error {
	if p == "" {
		return nil
	}
	return jsonpointer.JSONPointer(p).Validate()
}
