package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const schemaURL = "arazzo:///document.json"

var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// compileSchema compiles a workflow's inputs schema. References resolve
// against the document, so `#/components/inputs/<name>` works; external
// references are refused.
func compileSchema(inputs, components *yaml.Node, total *int) (*jsonschema.Schema, error) {
	schema, err := nodeValue(inputs, total)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"inputs": schema}
	if components != nil {
		comps, err := nodeValue(components, total)
		if err != nil {
			return nil, err
		}
		res["components"] = map[string]any{"inputs": comps}
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(noLoader{})
	if err := c.AddResource(schemaURL, res); err != nil {
		return nil, err
	}
	return c.Compile(schemaURL + "#/inputs")
}

type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference %q", url)
}

// checkInputs normalizes inputs and validates them against the schema of
// workflow id and of each of its transitive dependencies. Defaults are not applied.
func (w *Workflow) checkInputs(id string, inputs map[string]any) (map[string]any, error) {
	n, err := expr.Normalize(inputs)
	if err != nil {
		return nil, &InputError{Workflow: id, Message: err.Error()}
	}
	in := n.(map[string]any)
	for _, dep := range w.closure(id) {
		if err := w.flows[dep].validate(in); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// closure lists id and its transitive dependencies, depth first in list order, each once.
func (w *Workflow) closure(id string) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
		for _, d := range w.flows[id].deps {
			walk(d)
		}
	}
	walk(id)
	return out
}

func (f *flow) validate(in map[string]any) error {
	if f.inputs == nil {
		return nil
	}
	err := f.inputs.Validate(any(in))
	var ve *jsonschema.ValidationError
	if errors.As(err, &ve) {
		return &InputError{Workflow: f.id, Message: describe(ve)}
	}
	if err != nil {
		return &InputError{Workflow: f.id, Message: err.Error()}
	}
	return nil
}

// describe lists the leaf errors of ve, sorted, so the text is deterministic.
func describe(ve *jsonschema.ValidationError) string {
	p := message.NewPrinter(language.English)
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		for _, c := range e.Causes {
			walk(c)
		}
		if len(e.Causes) > 0 {
			return
		}
		k := e.ErrorKind
		if ap, ok := k.(*kind.AdditionalProperties); ok {
			k = &kind.AdditionalProperties{Properties: slices.Sorted(slices.Values(ap.Properties))}
		}
		ptr := ""
		for _, tok := range e.InstanceLocation {
			ptr += "/" + pointerEscaper.Replace(tok)
		}
		out = append(out, fmt.Sprintf("at %q: %s", ptr, k.LocalizedString(p)))
	}
	walk(ve)
	slices.Sort(out)
	return strings.Join(slices.Compact(out), "; ")
}
