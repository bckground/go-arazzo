package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/arazzo"
	"github.com/speakeasy-api/openapi/expression"
	"github.com/speakeasy-api/openapi/validation"
)

// compileSlot serialises Compile calls: the library's validation and
// serialisation write to the caller's documents while compilation reads them.
// A one-slot semaphore, so a waiting call can give up when its context ends.
var compileSlot = make(chan struct{}, 1)

// Compile analyses the named workflow of doc.Arazzo and every workflow it can
// reach. The result is immutable and safe for concurrent use. Compile calls
// are serialised. Compile may return ctx's error.
func Compile(ctx context.Context, doc Document, workflowID string, cfg Config) (*Workflow, error) {
	if cfg.MaxRetryDelay <= 0 {
		return nil, &ConfigError{Field: "MaxRetryDelay", Message: "must be greater than zero"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case compileSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-compileSlot }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return compile(ctx, doc, workflowID, cfg)
}

func compile(ctx context.Context, doc Document, workflowID string, cfg Config) (*Workflow, error) {
	if doc.Arazzo == nil {
		return nil, &CompileError{Findings: []Finding{{Message: "no Arazzo document"}}}
	}
	if fs := validate(ctx, doc, ""); len(fs) > 0 {
		return nil, &CompileError{Findings: fs}
	}
	if doc.Arazzo.Workflows.Find(workflowID) == nil {
		return nil, &CompileError{Findings: []Finding{{Workflow: workflowID, Message: "workflow not found"}}}
	}
	root := &unit{doc: doc, ver: version(doc.Arazzo.Arazzo)}
	c := &compiler{
		ctx: ctx, used: map[string]map[string]SecurityScheme{}, types: map[string]SourceType{},
		flows: map[string]*flow{}, units: map[string]*unit{"": root}, queue: []named{{root, workflowID}},
		workflows: map[string]named{workflowID: {root, workflowID}}, sources: map[string]named{},
	}
	for i := 0; i < len(c.queue); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := c.queue[i]
		c.unit = q.u
		c.flows[q.u.qualify(q.name)] = c.workflow(q.u.doc.Arazzo.Workflows.Find(q.name))
		if c.budget != nil {
			return nil, &CompileError{Findings: []Finding{*c.budget}}
		}
	}
	c.cycles()
	if len(c.findings) > 0 {
		return nil, &CompileError{Findings: c.findings}
	}
	fp, err := fingerprint(ctx, c.units, workflowID, cfg, c.flows)
	if err != nil {
		return nil, &CompileError{Findings: []Finding{{Message: "fingerprint: " + err.Error()}}}
	}
	return &Workflow{cfg: cfg, root: workflowID, flows: c.flows, reqs: c.requirements(), fp: fp}, nil
}

// validate runs the library's validation, unless the document's YAML aliases
// would make it overflow or stall. Only error-severity findings count.
// Findings of an imported document start with its import path.
func validate(ctx context.Context, doc Document, path string) []Finding {
	if err := scanAliases(doc.Arazzo.GetRootNode()); err != nil {
		name := "root document"
		if path != "" {
			name = fmt.Sprintf("imported document %q", path)
		}
		return []Finding{{Message: name + ": " + err.Error()}}
	}
	errs := doc.Arazzo.Validate(ctx)
	errs = append(errs, doc.Arazzo.ValidateSources(ctx, doc.Sources)...)
	validation.SortValidationErrors(errs)
	var fs []Finding
	for _, err := range errs {
		f := Finding{Message: err.Error()}
		if path != "" {
			f.Message = path + ": " + f.Message
		}
		var ve *validation.Error
		if errors.As(err, &ve) {
			if ve.Severity != validation.SeverityError {
				continue
			}
			f.Field = ve.Rule // the library exposes no path; line and column stay in Message
		}
		fs = append(fs, f)
	}
	return fs
}

func version(v string) expr.Version {
	if v == "1.0" || strings.HasPrefix(v, "1.0.") {
		return expr.V10
	}
	return expr.V11
}

// unit is a reachable document: the root, or an import.
type unit struct {
	parent *unit  // the importing document; nil for the root
	name   string // import name in parent
	path   string // import names from the root, joined by "/"; empty for the root
	doc    Document
	ver    expr.Version
}

// qualify prefixes a workflow ID or source description name of u with u's
// import path: billing/tax/compute is workflow compute of the document
// imported as tax by the document imported as billing.
func (u *unit) qualify(name string) string {
	if u.path == "" {
		return name
	}
	return u.path + "/" + name
}

// named is a workflow ID or source description name in its document.
type named struct {
	u    *unit
	name string
}

// compiler accumulates findings, the security schemes each source description
// needs, and the reachable workflows. It compiles one workflow at a time, in
// the unit of that workflow's document.
type compiler struct {
	*unit
	ctx       context.Context
	findings  []Finding
	converted int                                  // YAML nodes converted, see nodeValue
	budget    *Finding                             // set once converted exceeds maxCompileNodes
	used      map[string]map[string]SecurityScheme // qualified source -> scheme key -> scheme
	types     map[string]SourceType                // qualified source -> type
	flows     map[string]*flow                     // by qualified workflow ID
	units     map[string]*unit                     // by path; nil: invalid document
	queue     []named                              // reachable workflows, in discovery order
	workflows map[string]named                     // reachable workflows, by qualified ID
	sources   map[string]named                     // used source descriptions, by client key
}

// loc locates a finding.
type loc struct{ workflow, step string }

func (c *compiler) fail(l loc, field string, err error) {
	f := Finding{Workflow: l.workflow, Step: l.step, Field: field, Message: err.Error()}
	if errors.Is(err, errNodeBudget) {
		if c.budget == nil {
			c.budget = &f
		}
		return
	}
	if errors.Is(err, expr.ErrUnsupported) || errors.Is(err, ErrUnsupported) {
		f.Err = ErrUnsupported
	}
	c.findings = append(c.findings, f)
}

func unsupported(what string) error {
	return fmt.Errorf("%s: %w", what, ErrUnsupported)
}

// workflowRef resolves a reference to a workflow of this document, or of an
// imported one (`$sourceDescriptions.<name>.<workflowId>`), and queues it for
// compilation. It returns the qualified workflow ID.
func (c *compiler) workflowRef(l loc, field string, ref expression.Expression) (string, bool) {
	u, id := c.unit, ref.String()
	if ref.IsExpression(expression.WithArazzo11Grammar()) {
		_, name, parts, _ := ref.GetParts()
		if u = c.imported(l, field, name); u == nil {
			return "", false
		}
		id = strings.Join(parts, ".")
	}
	q := u.qualify(id)
	if u.doc.Arazzo.Workflows.Find(id) == nil {
		c.fail(l, field, fmt.Errorf("workflow %q not found", q))
		return "", false
	}
	if prev, ok := c.workflows[q]; ok {
		if prev.u != u {
			c.fail(l, field, fmt.Errorf("workflow ID %q is used by two documents", q))
			return "", false
		}
		return q, true
	}
	c.workflows[q] = named{u, id}
	c.queue = append(c.queue, named{u, id})
	return q, true
}

// imported returns the unit of the document this document imports as name,
// validating it when first reached; nil after a finding. Importing a document
// that already imports this one, directly or not, is an import cycle.
func (c *compiler) imported(l loc, field, name string) *unit {
	path := c.qualify(name)
	if u, ok := c.units[path]; ok {
		return u
	}
	if sd := c.doc.Arazzo.SourceDescriptions.Find(
		name,
	); sd != nil && sd.Type != "" &&
		sd.Type != arazzo.SourceDescriptionTypeArazzo {
		c.fail(l, field, fmt.Errorf("source description %q is not an arazzo source description", path))
		return nil
	}
	doc, ok := c.doc.Imports[name]
	if !ok || doc.Arazzo == nil {
		c.fail(l, field, fmt.Errorf("imported document %q is not in Document.Imports", path))
		return nil
	}
	chain := []string{name}
	for a := c.unit; a != nil; a = a.parent {
		if a.doc.Arazzo == doc.Arazzo {
			c.fail(l, field, fmt.Errorf("import cycle: %s", strings.Join(chain, " -> ")))
			return nil
		}
		chain = append([]string{a.name}, chain...)
	}
	var u *unit
	if fs := validate(c.ctx, doc, path); len(fs) > 0 {
		c.findings = append(c.findings, fs...)
	} else {
		u = &unit{parent: c.unit, name: name, path: path, doc: doc, ver: version(doc.Arazzo.Arazzo)}
	}
	c.units[path] = u
	return u
}

// cycles reports each dependsOn cycle among the reachable workflows.
func (c *compiler) cycles() {
	const visiting, done = 1, 2
	state := map[string]int{}
	var path []string
	var visit func(string)
	visit = func(id string) {
		state[id] = visiting
		path = append(path, id)
		for _, d := range c.flows[id].deps {
			switch state[d] {
			case visiting:
				cycle := append(slices.Clone(path[slices.Index(path, d):]), d)
				c.fail(loc{workflow: d}, "dependsOn", fmt.Errorf("dependsOn cycle: %s", strings.Join(cycle, " -> ")))
			case 0:
				visit(d)
			}
		}
		path = path[:len(path)-1]
		state[id] = done
	}
	for _, q := range c.queue {
		if id := q.u.qualify(q.name); state[id] == 0 {
			visit(id)
		}
	}
}

// use records that a call of kind reaches source with the given security alternatives.
func (c *compiler) use(source string, kind CallKind, security []SecurityRequirement) {
	c.types[source] = SourceAsyncAPI
	if kind == KindHTTP {
		c.types[source] = SourceOpenAPI
	}
	schemes := c.used[source]
	if schemes == nil {
		schemes = map[string]SecurityScheme{}
		c.used[source] = schemes
	}
	for _, req := range security {
		for _, s := range req {
			if prev, ok := schemes[s.Key]; ok {
				s.Scopes = append(slices.Clone(prev.Scopes), s.Scopes...)
			}
			s.Scopes = slices.Compact(slices.Sorted(slices.Values(s.Scopes)))
			if len(s.Scopes) == 0 {
				s.Scopes = nil
			}
			schemes[s.Key] = s
		}
	}
}

// requirements lists used sources sorted by name, each with its schemes sorted by key and scopes merged.
func (c *compiler) requirements() []Requirement {
	var reqs []Requirement
	for _, src := range slices.Sorted(maps.Keys(c.used)) {
		r := Requirement{Source: src, Type: c.types[src]}
		for _, key := range slices.Sorted(maps.Keys(c.used[src])) {
			r.Security = append(r.Security, c.used[src][key])
		}
		reqs = append(reqs, r)
	}
	return reqs
}
