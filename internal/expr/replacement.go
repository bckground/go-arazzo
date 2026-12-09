package expr

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/speakeasy-api/jsonpath/pkg/jsonpath"
	"github.com/speakeasy-api/openapi/jsonpointer"
)

var errNoMatch = errors.New("jsonpath matched nothing")

// ReplacementSpec describes a payload replacement.
type ReplacementSpec struct {
	Target             string
	TargetSelectorType string // "" (JSON Pointer), "jsonpointer", "jsonpath", "xpath"
	Value              any    // compiled with ParseValue
}

// Replacement is a compiled payload replacement.
type Replacement interface {
	Apply(payload any, sc *Scope) (any, error)
	StepRefs() []string
}

// ParseReplacement compiles a payload replacement. ErrUnsupported: xpath.
func ParseReplacement(spec ReplacementSpec, v Version) (Replacement, error) {
	val, err := ParseValue(spec.Value, v)
	if err != nil {
		return nil, err
	}
	r := &replacement{value: val}
	switch spec.TargetSelectorType {
	case "", "jsonpointer":
		if err := validPointer(spec.Target); err != nil {
			return nil, err
		}
		if spec.Target != "" {
			for _, t := range strings.Split(spec.Target[1:], "/") {
				r.tokens = append(r.tokens, jsonpointer.UnescapeString(t))
			}
		}
	case "jsonpath":
		p, err := compileJSONPath(spec.Target)
		if err != nil {
			return nil, err
		}
		r.path = p
		r.isPath = true
	case "xpath":
		return nil, fmt.Errorf("xpath target: %w", ErrUnsupported)
	default:
		return nil, fmt.Errorf("unknown target selector type %q", spec.TargetSelectorType)
	}
	return r, nil
}

type replacement struct {
	value  Value
	tokens []string
	path   *jsonpath.JSONPath
	isPath bool
}

func (r *replacement) StepRefs() []string { return r.value.StepRefs() }

func (r *replacement) Apply(payload any, sc *Scope) (any, error) {
	root, err := Normalize(payload)
	if err != nil {
		return nil, err
	}
	val := r.value.Eval(sc)
	if r.isPath {
		return r.applyPath(root, val)
	}
	out, err := setPointer(root, r.tokens, val)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *replacement) applyPath(root, val any) (any, error) {
	tree := toNode(root)
	nodes, err := query(r.path, tree)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, errNoMatch
	}
	for _, n := range nodes {
		*n = *toNode(val)
	}
	return fromNode(tree), nil
}

// setPointer replaces the target in place. Every parent must exist; a final
// object key is created.
func setPointer(root any, tokens []string, val any) (any, error) {
	if len(tokens) == 0 {
		return val, nil
	}
	head, last := tokens[0], len(tokens) == 1
	switch x := root.(type) {
	case map[string]any:
		if last {
			x[head] = val
			return x, nil
		}
		child, ok := x[head]
		if !ok {
			return nil, fmt.Errorf("target: %q not found", head)
		}
		nc, err := setPointer(child, tokens[1:], val)
		x[head] = nc
		return x, err
	case []any:
		i, err := strconv.Atoi(head)
		if err != nil || i < 0 || i >= len(x) || strconv.Itoa(i) != head {
			return nil, fmt.Errorf("target: bad index %q", head)
		}
		if last {
			x[i] = val
			return x, nil
		}
		nc, err := setPointer(x[i], tokens[1:], val)
		x[i] = nc
		return x, err
	}
	return nil, fmt.Errorf("target: cannot descend into %T at %q", root, head)
}
