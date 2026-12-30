package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/speakeasy-api/openapi/expression"
	"go.yaml.in/yaml/v3"
)

// forkMarker is the suffix of a fork document's arazzo version.
const forkMarker = "bckground.1"

// isFork reports whether an arazzo version marks a fork document. A bckground
// suffix other than forkMarker is unsupported.
func isFork(version string) (bool, error) {
	_, suffix, _ := strings.Cut(version, "-")
	switch {
	case suffix == forkMarker:
		return true, nil
	case strings.HasPrefix(suffix, "bckground"):
		return false, unsupported(fmt.Sprintf("fork marker %q, want %q", suffix, forkMarker))
	}
	return false, nil
}

// Fork fields, by object.
var (
	workflowForkFields = []string{"compensation", "onCompensationFailure"}
	stepForkFields     = []string{"compensation"}
)

// forkFields checks the fields the library does not know on the Workflow or
// Step Object at node: a fork document may use those in known and no other; a
// plain document may not use those in known. It returns the fork fields the
// object's own mapping holds. A fork field must be written once, on the
// object itself, not merged in with <<.
func (c *compiler) forkFields(l loc, node *yaml.Node, unknown, known []string) map[string]*yaml.Node {
	var own map[string]*yaml.Node
	if c.fork {
		var repeated []string
		own, repeated = ownFields(node)
		for _, name := range repeated {
			if slices.Contains(known, name) {
				c.fail(l, name, errors.New("repeated"))
			}
		}
	}
	for _, name := range slices.Sorted(slices.Values(unknown)) { // the library lists them in no fixed order
		switch isForkField := slices.Contains(known, name); {
		case c.fork && !isForkField:
			c.fail(l, name, errors.New("unknown field"))
		case c.fork && own[name] == nil:
			c.fail(l, name, errors.New("must be written on the object itself, not merged in with <<"))
		case !c.fork && isForkField:
			c.fail(l, name, fmt.Errorf("fork field: the arazzo version must end in -%s", forkMarker))
		}
	}
	return own
}

// deref follows document and alias nodes. NewDocument rejected alias cycles.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil {
		switch {
		case n.Kind == yaml.AliasNode:
			n = n.Alias
		case n.Kind == yaml.DocumentNode && len(n.Content) > 0:
			n = n.Content[0]
		default:
			return n
		}
	}
	return nil
}

// ownFields returns the first value of each key written in the mapping n
// itself, and the keys written more than once, sorted. Nil if n is no mapping.
func ownFields(n *yaml.Node) (fields map[string]*yaml.Node, repeated []string) {
	n = deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil
	}
	fields = map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if _, ok := fields[key]; ok {
			repeated = append(repeated, key)
			continue
		}
		fields[key] = n.Content[i+1]
	}
	slices.Sort(repeated)
	return fields, slices.Compact(repeated)
}

// workflowFork reads the fork fields of a Workflow Object, as forkFields
// returned them, into fl.
func (c *compiler) workflowFork(l loc, own map[string]*yaml.Node, fl *flow) {
	if n := own["compensation"]; n != nil {
		fl.compensation = c.compensation(l, n)
	}
	if n := deref(own["onCompensationFailure"]); n != nil {
		switch n.Value {
		case "stop":
		case "continue":
			fl.keepCompensating = true
		default:
			c.fail(l, "onCompensationFailure", errors.New("must be stop or continue"))
		}
	}
}

// compensation compiles a Compensation Object: a workflow to run and its inputs.
func (c *compiler) compensation(l loc, n *yaml.Node) *compensation {
	const field = "compensation"
	n = deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		c.fail(l, field, errors.New("must be an object"))
		return nil
	}
	fields, repeated := ownFields(n)
	for _, key := range repeated {
		c.fail(l, field+"."+key, errors.New("repeated"))
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if key != "workflowId" && key != "parameters" && !strings.HasPrefix(key, "x-") {
			c.fail(l, field+"."+key, errors.New("unknown field"))
		}
	}
	id, params := deref(fields["workflowId"]), deref(fields["parameters"])
	comp := &compensation{}
	if id == nil || id.Kind != yaml.ScalarNode || id.Value == "" {
		c.fail(l, field+".workflowId", errors.New("required: a workflow ID"))
	} else {
		comp.workflow, _ = c.workflowRef(l, field+".workflowId", expression.Expression(id.Value))
	}
	comp.inputs = c.inputs(l, field+".parameters", c.compensationParams(l, params), nil)
	return comp
}

// compensationParams reads a Compensation Object's parameters: a list of {name, value}.
func (c *compiler) compensationParams(l loc, n *yaml.Node) []rawParam {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		c.fail(l, "compensation.parameters", errors.New("must be a list"))
		return nil
	}
	var out []rawParam
	seen := map[string]bool{}
	for i, item := range n.Content {
		field := fmt.Sprintf("compensation.parameters[%d]", i)
		item = deref(item)
		if item == nil || item.Kind != yaml.MappingNode {
			c.fail(l, field, errors.New("must be an object with name and value"))
			continue
		}
		fields, repeated := ownFields(item)
		ok := true
		for _, key := range repeated {
			c.fail(l, field+"."+key, errors.New("repeated"))
			ok = false
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			if key != "name" && key != "value" && !strings.HasPrefix(key, "x-") {
				c.fail(l, field+"."+key, errors.New("unknown field"))
				ok = false
			}
		}
		name, value := deref(fields["name"]), fields["value"]
		switch {
		case name == nil || name.Kind != yaml.ScalarNode || name.Value == "":
			c.fail(l, field+".name", errors.New("required"))
		case value == nil:
			c.fail(l, field+".value", errors.New("required"))
		case seen[name.Value]:
			c.fail(l, field+".name", fmt.Errorf("parameter %q repeated", name.Value))
		case ok:
			seen[name.Value] = true
			out = append(out, rawParam{name: name.Value, value: value})
		}
	}
	return out
}
