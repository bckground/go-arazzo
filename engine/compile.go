package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/validation"
)

// Compile analyses the named workflow of doc.Arazzo. The result is immutable and safe for concurrent use.
func Compile(ctx context.Context, doc Document, workflowID string, cfg Config) (*Workflow, error) {
	if cfg.MaxRetryDelay <= 0 {
		return nil, &ConfigError{Field: "MaxRetryDelay", Message: "must be greater than zero"}
	}
	if doc.Arazzo == nil {
		return nil, &CompileError{Findings: []Finding{{Message: "no Arazzo document"}}}
	}
	if fs := validate(ctx, doc); len(fs) > 0 {
		return nil, &CompileError{Findings: fs}
	}
	w := doc.Arazzo.Workflows.Find(workflowID)
	if w == nil {
		return nil, &CompileError{Findings: []Finding{{Workflow: workflowID, Message: "workflow not found"}}}
	}
	c := &compiler{doc: doc, ver: version(doc.Arazzo.Arazzo), used: map[string]map[string]SecurityScheme{}}
	fl := c.workflow(w)
	if len(c.findings) > 0 {
		return nil, &CompileError{Findings: c.findings}
	}
	return &Workflow{cfg: cfg, root: workflowID, flows: map[string]*flow{workflowID: fl}, reqs: c.requirements()}, nil
}

// validate runs the library's validation. Only error-severity findings count.
func validate(ctx context.Context, doc Document) []Finding {
	errs := doc.Arazzo.Validate(ctx)
	errs = append(errs, doc.Arazzo.ValidateSources(ctx, doc.Sources)...)
	validation.SortValidationErrors(errs)
	var fs []Finding
	for _, err := range errs {
		f := Finding{Message: err.Error()}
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

// compiler accumulates findings and the security schemes each source description needs.
type compiler struct {
	doc      Document
	ver      expr.Version
	findings []Finding
	used     map[string]map[string]SecurityScheme // source -> scheme key -> scheme
}

// loc locates a finding.
type loc struct{ workflow, step string }

func (c *compiler) fail(l loc, field string, err error) {
	f := Finding{Workflow: l.workflow, Step: l.step, Field: field, Message: err.Error()}
	if errors.Is(err, expr.ErrUnsupported) || errors.Is(err, ErrUnsupported) {
		f.Err = ErrUnsupported
	}
	c.findings = append(c.findings, f)
}

func unsupported(what string) error {
	return fmt.Errorf("%s: %w", what, ErrUnsupported)
}

// use records that a call reaches source with the given security alternatives.
func (c *compiler) use(source string, security []SecurityRequirement) {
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
		r := Requirement{Source: src, Type: SourceOpenAPI}
		for _, key := range slices.Sorted(maps.Keys(c.used[src])) {
			r.Security = append(r.Security, c.used[src][key])
		}
		reqs = append(reqs, r)
	}
	return reqs
}
