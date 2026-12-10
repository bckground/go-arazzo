package engine

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/bckground/go-arazzo/internal/expr"
	"go.yaml.in/yaml/v3"
)

var jsonNumberRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// maxDocumentNodes caps the nodes of a document's YAML tree, counting an
// alias's nodes each time it is expanded.
const maxDocumentNodes = 1_000_000

// scanAliases rejects a YAML tree with an alias to an enclosing node or more
// than maxDocumentNodes nodes. The library's validation expands aliases
// unguarded.
func scanAliases(root *yaml.Node) error {
	nodes, open := 0, map[*yaml.Node]bool{}
	var walk func(*yaml.Node) error
	walk = func(n *yaml.Node) error {
		if nodes++; nodes > maxDocumentNodes {
			return fmt.Errorf("line %d: YAML aliases expand the document beyond %d nodes", n.Line, maxDocumentNodes)
		}
		if n.Kind == yaml.AliasNode {
			switch {
			case n.Alias == nil:
				return nil
			case open[n.Alias]:
				return fmt.Errorf("line %d: YAML alias %q refers to an enclosing node", n.Line, n.Value)
			}
			return walk(n.Alias)
		}
		open[n] = true
		defer delete(open, n)
		for _, c := range n.Content {
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	if root == nil {
		return nil
	}
	return walk(root)
}

// Converted nodes are capped per value and per Compile call, counting an
// alias's nodes each time it is expanded and a node each time it is converted.
const (
	maxValueNodes   = 100_000
	maxCompileNodes = 1_000_000
)

// errNodeBudget: a Compile call converted more than maxCompileNodes nodes.
var errNodeBudget = fmt.Errorf("YAML values exceed %d converted nodes in total", maxCompileNodes)

// nodeValue converts a YAML node into the JSON data model, adding its nodes to
// total. Number literals that are valid JSON keep their exact text. An alias
// to an enclosing node, more than maxValueNodes nodes, or total exceeding
// maxCompileNodes is an error.
func nodeValue(n *yaml.Node, total *int) (any, error) {
	return (&converter{total: total, open: map[*yaml.Node]bool{}}).value(n)
}

type converter struct {
	nodes int
	total *int
	open  map[*yaml.Node]bool // nodes being converted
}

func (c *converter) value(n *yaml.Node) (any, error) {
	if *c.total++; *c.total > maxCompileNodes {
		return nil, errNodeBudget
	}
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
