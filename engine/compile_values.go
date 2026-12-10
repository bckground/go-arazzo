package engine

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/bckground/go-arazzo/internal/expr"
	"go.yaml.in/yaml/v3"
)

var jsonNumberRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// maxValueNodes caps the nodes converted for one value, counting an alias's
// nodes each time it is expanded.
const maxValueNodes = 100_000

// nodeValue converts a YAML node into the JSON data model. Number literals
// that are valid JSON keep their exact text. An alias to an enclosing node,
// or more than maxValueNodes nodes, is an error.
func nodeValue(n *yaml.Node) (any, error) {
	return (&converter{open: map[*yaml.Node]bool{}}).value(n)
}

type converter struct {
	nodes int
	open  map[*yaml.Node]bool // nodes being converted
}

func (c *converter) value(n *yaml.Node) (any, error) {
	if c.nodes++; c.nodes > maxValueNodes {
		return nil, fmt.Errorf("line %d: value exceeds %d YAML nodes", n.Line, maxValueNodes)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return c.value(n.Content[0])
	case yaml.AliasNode:
		if n.Alias == nil {
			return nil, nil
		}
		if c.open[n.Alias] {
			return nil, fmt.Errorf("line %d: YAML alias %q refers to an enclosing node", n.Line, n.Value)
		}
		return c.value(n.Alias)
	case yaml.SequenceNode:
		c.open[n] = true
		defer delete(c.open, n)
		out := make([]any, len(n.Content))
		for i, e := range n.Content {
			v, err := c.value(e)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case yaml.MappingNode:
		c.open[n] = true
		defer delete(c.open, n)
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := c.value(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			out[n.Content[i].Value] = v
		}
		return out, nil
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			err := n.Decode(&b)
			return b, err
		case "!!int", "!!float":
			if jsonNumberRe.MatchString(n.Value) {
				return json.Number(n.Value), nil
			}
			var v any
			if err := n.Decode(&v); err != nil {
				return nil, err
			}
			return expr.Normalize(v)
		}
		return n.Value, nil
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}
