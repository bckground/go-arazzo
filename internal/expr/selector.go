package expr

import "fmt"

// SelectorSpec describes a Selector Object. Type: jsonpath | jsonpointer | xpath.
type SelectorSpec struct{ Context, Selector, Type, TypeVersion string }

func checkJSONPathVersion(tv string) error {
	if tv == "" || tv == "rfc9535" {
		return nil
	}
	return fmt.Errorf("jsonpath version %q: %w", tv, ErrUnsupported)
}

type selector struct {
	ctx     *expression
	path    jsonPath // jsonpath
	pointer *template
	pointed bool // true for jsonpointer
}

// ParseSelector compiles a selector. ErrUnsupported: xpath, non-RFC-9535 jsonpath.
func ParseSelector(spec SelectorSpec, v Version) (Value, error) {
	s := &selector{}
	var err error
	switch spec.Type {
	case "jsonpath":
		if err = checkJSONPathVersion(spec.TypeVersion); err != nil {
			return nil, err
		}
	case "jsonpointer":
		s.pointed = true
	case "xpath":
		return nil, fmt.Errorf("xpath selector: %w", ErrUnsupported)
	default:
		return nil, fmt.Errorf("unknown selector type %q", spec.Type)
	}
	if s.ctx, err = parseExpression(spec.Context, v, false); err != nil {
		return nil, fmt.Errorf("selector context: %w", err)
	}
	if s.pointed {
		if s.pointer, err = parseTemplate(spec.Selector, v); err != nil {
			return nil, err
		}
		if !s.pointer.hasExpr() {
			if err = validPointer(spec.Selector); err != nil {
				return nil, err
			}
		}
	} else if s.path, err = parseJSONPath(spec.Selector, v); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *selector) StepRefs() []string {
	if s.pointed {
		return mergeRefs(s.ctx.StepRefs(), s.pointer.stepRefs())
	}
	return mergeRefs(s.ctx.StepRefs(), s.path.stepRefs())
}

func (s *selector) Eval(sc *Scope) any {
	ctx := s.ctx.Eval(sc)
	if ctx == nil {
		return nil
	}
	if s.pointed {
		return pointerTarget(ctx, s.pointer.eval(sc))
	}
	vals, err := s.path.queryValues(sc, ctx)
	switch {
	case err != nil || len(vals) == 0:
		return nil
	case len(vals) == 1:
		return vals[0]
	}
	return vals
}
