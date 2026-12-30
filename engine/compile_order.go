package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/bckground/go-arazzo/internal/expr"
	"github.com/speakeasy-api/openapi/arazzo"
)

var (
	workflowStepRe = regexp.MustCompile(`^\$workflows\.([^.]+)\.steps\.([^.]+)$`)
	importStepRe   = regexp.MustCompile(`^\$sourceDescriptions\.([^.]+)\.([^.]+)\.steps\.([^.]+)$`)
)

// stepDeps compiles a step's dependsOn entries. A step of another workflow,
// imported or not, is a prerequisite only: it never makes that workflow reachable.
func (c *compiler) stepDeps(l loc, s *arazzo.Step, index map[string]int) []stepDep {
	var deps []stepDep
	for i, d := range s.DependsOn {
		if m := workflowStepRe.FindStringSubmatch(d); m != nil {
			deps = append(deps, stepDep{name: d, step: -1, workflow: c.qualify(m[1]), id: m[2]})
			continue
		}
		if m := importStepRe.FindStringSubmatch(d); m != nil {
			if u := c.imported(l, fmt.Sprintf("dependsOn[%d]", i), m[1]); u != nil {
				deps = append(deps, stepDep{name: d, step: -1, workflow: u.qualify(m[2]), id: m[3]})
			}
			continue
		}
		if j, ok := index[d]; ok {
			deps = append(deps, stepDep{name: d, step: j, id: d})
		}
	}
	return deps
}

// ownRefs lists, in document order, the other steps whose outputs the step's
// own definition reads: what orders steps. Inherited parameters and actions
// belong to the workflow.
func ownRefs(st *step, own []rawParam, acts []action, index map[string]int) []int {
	mine := map[string]bool{}
	for _, p := range own {
		mine[paramKey(p.name, p.in)] = true
		mine[p.name] = true
	}
	var params, inputs []param
	for _, p := range st.params {
		if mine[paramKey(p.name, p.in)] {
			params = append(params, p)
		}
	}
	for _, p := range st.inputs {
		if mine[p.name] {
			inputs = append(inputs, p)
		}
	}
	return stepRefs(st, params, inputs, acts, index)
}

// joinRefs lists, in document order, the other steps whose outputs the step
// reads, inherited parameters and actions included: what it joins.
func joinRefs(st *step, index map[string]int) []int {
	return stepRefs(st, st.params, st.inputs, slices.Concat(st.onSuccess, st.onFailure), index)
}

// stepRefs lists, in document order, the other steps whose outputs the given
// parts of st read. A receive's request body is never sent, so it reads nothing.
func stepRefs(st *step, params, inputs []param, acts []action, index map[string]int) []int {
	var readers []interface{ StepRefs() []string }
	for _, p := range slices.Concat(params, inputs) {
		readers = append(readers, p.value)
	}
	if st.correlation != nil {
		readers = append(readers, st.correlation)
	}
	if st.body != nil && st.kind != KindReceive {
		if st.body.payload != nil {
			readers = append(readers, st.body.payload)
		}
		for _, r := range st.body.replacements {
			readers = append(readers, r)
		}
	}
	for _, c := range st.criteria {
		readers = append(readers, c)
	}
	for _, o := range st.outputs {
		readers = append(readers, o.value)
	}
	if st.compensation != nil {
		for _, p := range st.compensation.inputs {
			readers = append(readers, p.value)
		}
	}
	for _, a := range acts {
		for _, c := range a.criteria {
			readers = append(readers, c)
		}
		for _, p := range a.inputs {
			readers = append(readers, p.value)
		}
	}
	var refs []int
	for _, r := range readers {
		for _, id := range r.StepRefs() {
			if i, ok := index[id]; ok && id != st.id && !slices.Contains(refs, i) {
				refs = append(refs, i)
			}
		}
	}
	slices.Sort(refs)
	return refs
}

// order applies the 1.1 step order rules. Workflows using step dependsOn run
// in the stable topological order of dependsOn and output references: document
// order, changed only where needed. Others must not read later steps' outputs.
func (c *compiler) order(l loc, fl *flow, usesDependsOn bool) {
	if c.ver != expr.V11 {
		return
	}
	if !usesDependsOn {
		for i, s := range fl.steps {
			for _, r := range s.refs {
				if r > i {
					c.fail(
						loc{l.workflow, s.id},
						"",
						fmt.Errorf("references the outputs of later step %q", fl.steps[r].id),
					)
				}
			}
		}
		return
	}
	n := len(fl.steps)
	preds := make([][]int, n)
	for i, s := range fl.steps {
		preds[i] = slices.Clone(s.refs)
		for _, d := range s.deps {
			if d.workflow == "" {
				preds[i] = append(preds[i], d.step)
			}
		}
	}
	placed := make([]bool, n)
	var order []int
	for len(order) < n {
		next := -1
		for i := 0; i < n && next < 0; i++ {
			if !placed[i] && !slices.ContainsFunc(preds[i], func(p int) bool { return !placed[p] }) {
				next = i
			}
		}
		if next < 0 {
			var ids []string
			for i, s := range fl.steps {
				if !placed[i] {
					ids = append(ids, s.id)
				}
			}
			c.fail(l, "steps", fmt.Errorf("step order cycle among %s", strings.Join(ids, ", ")))
			return
		}
		placed[next] = true
		order = append(order, next)
	}
	pos := make([]int, n)
	steps := make([]*step, n)
	for p, i := range order {
		pos[i] = p
		steps[p] = fl.steps[i]
	}
	for _, s := range steps {
		for k := range s.deps {
			if s.deps[k].workflow == "" {
				s.deps[k].step = pos[s.deps[k].step]
			}
		}
		for _, refs := range [][]int{s.refs, s.joins} {
			for k := range refs {
				refs[k] = pos[refs[k]]
			}
			slices.SortFunc(refs, func(a, b int) int { return steps[a].doc - steps[b].doc })
		}
		for _, acts := range [][]action{s.onSuccess, s.onFailure} {
			for k := range acts {
				if acts[k].step >= 0 {
					acts[k].step = pos[acts[k].step]
				}
			}
		}
	}
	fl.steps = steps
}
