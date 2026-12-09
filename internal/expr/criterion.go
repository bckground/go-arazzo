package expr

import (
	"fmt"
	"regexp"
)

// CriterionSpec describes a success criterion.
type CriterionSpec struct {
	Condition   string
	Context     string // runtime expression; required unless Type is simple
	Type        string // "" or "simple", "regex", "jsonpath", "xpath"
	TypeVersion string // e.g. "rfc9535", "draft-goessner-dispatch-jsonpath-00", "xpath-30"
}

// Criterion is a compiled success criterion.
type Criterion interface {
	Eval(sc *Scope) bool
	StepRefs() []string
}

// ParseCriterion compiles a success criterion. ErrUnsupported: xpath, non-RFC-9535 jsonpath.
func ParseCriterion(spec CriterionSpec, v Version) (Criterion, error) {
	switch spec.Type {
	case "", "simple":
		var ctx *expression
		if spec.Context != "" {
			var err error
			if ctx, err = criterionContext(spec, v); err != nil {
				return nil, err
			}
		}
		return parseSimple(spec.Condition, ctx, v)
	case "regex":
		ctx, err := criterionContext(spec, v)
		if err != nil {
			return nil, err
		}
		re, err := regexp.Compile(spec.Condition)
		if err != nil {
			return nil, err
		}
		return regexCriterion{ctx, re}, nil
	case "jsonpath":
		if err := checkJSONPathVersion(spec.TypeVersion); err != nil {
			return nil, err
		}
		ctx, err := criterionContext(spec, v)
		if err != nil {
			return nil, err
		}
		p, err := parseJSONPath(spec.Condition, v)
		if err != nil {
			return nil, err
		}
		return pathCriterion{ctx, p}, nil
	case "xpath":
		return nil, fmt.Errorf("xpath criterion: %w", ErrUnsupported)
	}
	return nil, fmt.Errorf("unknown criterion type %q", spec.Type)
}

func criterionContext(spec CriterionSpec, v Version) (*expression, error) {
	if spec.Context == "" {
		return nil, fmt.Errorf("%q criterion requires a context", spec.Type)
	}
	e, err := parseExpression(spec.Context, v, false)
	if err != nil {
		return nil, fmt.Errorf("criterion context: %w", err)
	}
	return e, nil
}

type regexCriterion struct {
	ctx *expression
	re  *regexp.Regexp
}

func (c regexCriterion) StepRefs() []string { return c.ctx.StepRefs() }

func (c regexCriterion) Eval(sc *Scope) bool {
	v := c.ctx.Eval(sc)
	return v != nil && c.re.MatchString(stringify(v))
}

type pathCriterion struct {
	ctx  *expression
	path jsonPath
}

func (c pathCriterion) StepRefs() []string { return mergeRefs(c.ctx.StepRefs(), c.path.stepRefs()) }

func (c pathCriterion) Eval(sc *Scope) bool {
	v := c.ctx.Eval(sc)
	if v == nil {
		return false
	}
	vals, err := c.path.queryValues(sc, v)
	return err == nil && len(vals) > 0
}
