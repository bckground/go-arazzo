package engine

import (
	"fmt"
	"math"
	"time"

	"github.com/speakeasy-api/openapi/arazzo"
	crit "github.com/speakeasy-api/openapi/arazzo/criterion"
	"github.com/speakeasy-api/openapi/expression"
)

// rawAction is a success or failure action with its reusable reference resolved.
type rawAction struct {
	name       string
	kind       actionKind
	stepID     *string
	workflowID *expression.Expression
	retryAfter *float64
	retryLimit *int
	parameters []*arazzo.ReusableParameter
	criteria   []crit.Criterion
}

func (c *compiler) successActions(
	l loc,
	field string,
	ras []*arazzo.ReusableSuccessAction,
	index map[string]int,
) []action {
	return compileActions(c, l, field, ras, index, func(a *arazzo.SuccessAction) rawAction {
		return rawAction{
			name: a.Name, kind: actionKind(a.Type), stepID: a.StepID, workflowID: a.WorkflowID,
			parameters: a.Parameters, criteria: a.Criteria,
		}
	})
}

func (c *compiler) failureActions(
	l loc,
	field string,
	ras []*arazzo.ReusableFailureAction,
	index map[string]int,
) []action {
	return compileActions(c, l, field, ras, index, func(a *arazzo.FailureAction) rawAction {
		return rawAction{
			name: a.Name, kind: actionKind(a.Type), stepID: a.StepID, workflowID: a.WorkflowID,
			retryAfter: a.RetryAfter, retryLimit: a.RetryLimit, parameters: a.Parameters, criteria: a.Criteria,
		}
	})
}

// compileActions resolves reusable actions and compiles each through raw.
func compileActions[T any, R interface {
	comparable
	Get(*arazzo.Components) *T
}](c *compiler, l loc, field string, ras []R, index map[string]int, raw func(*T) rawAction) []action {
	var none R
	var out []action
	for i, ra := range ras {
		if ra == none {
			continue
		}
		if a := ra.Get(c.doc.d.arazzo.Components); a != nil {
			out = append(out, c.action(l, fmt.Sprintf("%s[%d]", field, i), raw(a), index))
		}
	}
	return out
}

// action compiles an action. retryLimit defaults to 1; stepId resolves against index.
func (c *compiler) action(l loc, field string, r rawAction, index map[string]int) action {
	a := action{name: r.name, kind: r.kind, step: -1, retryLimit: 1}
	a.inputs = c.inputs(l, field+".parameters", c.resolveParams(r.parameters), nil)
	if r.stepID != nil {
		i, ok := index[*r.stepID]
		if !ok {
			c.fail(l, field+".stepId", fmt.Errorf("step %q not found in workflow %q", *r.stepID, l.workflow))
		}
		a.step = i
	}
	if r.workflowID != nil {
		a.workflow, _ = c.workflowRef(l, field+".workflowId", *r.workflowID)
	}
	if r.retryAfter != nil {
		a.retryAfter = seconds(*r.retryAfter)
	}
	if r.retryLimit != nil {
		a.retryLimit = *r.retryLimit
	}
	for i := range r.criteria {
		if parsed, ok := c.criterion(l, fmt.Sprintf("%s.criteria[%d]", field, i), &r.criteria[i]); ok {
			a.criteria = append(a.criteria, parsed)
		}
	}
	return a
}

// seconds converts non-negative decimal seconds, saturating.
func seconds(s float64) time.Duration {
	ns := s * float64(time.Second)
	if ns >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(ns)
}

// merge returns own actions, then inherited ones whose name own does not use.
func merge(own, inherited []action) []action {
	names := map[string]bool{}
	for _, a := range own {
		names[a.name] = true
	}
	out := own
	for _, a := range inherited {
		if !names[a.name] {
			out = append(out, a)
		}
	}
	return out
}
