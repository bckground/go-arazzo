package expr

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A simple condition compiles to a tree of nodes. Evaluation errors make the
// whole condition false.
type node interface {
	eval(sc *Scope) (any, error)
}

type simpleCriterion struct {
	ctx  *expression // optional; a nil context fails the criterion
	root node
	refs []string
}

func (c simpleCriterion) StepRefs() []string { return c.refs }

func (c simpleCriterion) Eval(sc *Scope) bool {
	if c.ctx != nil && c.ctx.Eval(sc) == nil {
		return false
	}
	v, err := c.root.eval(sc)
	b, ok := v.(bool)
	return err == nil && ok && b
}

func parseSimple(cond string, ctx *expression, ver Version) (Criterion, error) {
	p := &simpleParser{s: cond, ver: ver}
	root, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos < len(p.s) {
		return nil, p.errorf("unexpected %q", p.s[p.pos:])
	}
	var refs [][]string
	for _, e := range p.exprs {
		refs = append(refs, e.StepRefs())
	}
	if ctx != nil {
		refs = append(refs, ctx.StepRefs())
	}
	return simpleCriterion{ctx, root, mergeRefs(refs...)}, nil
}

type simpleParser struct {
	s     string
	pos   int
	ver   Version
	exprs []*expression
}

func (p *simpleParser) errorf(format string, args ...any) error {
	return fmt.Errorf("condition %q at %d: %s", p.s, p.pos, fmt.Sprintf(format, args...))
}

func (p *simpleParser) skipSpace() {
	for p.pos < len(p.s) && strings.IndexByte(" \t\r\n", p.s[p.pos]) >= 0 {
		p.pos++
	}
}

func (p *simpleParser) accept(tok string) bool {
	p.skipSpace()
	if strings.HasPrefix(p.s[p.pos:], tok) {
		p.pos += len(tok)
		return true
	}
	return false
}

func (p *simpleParser) parseOr() (node, error) {
	left, err := p.parseAnd()
	for err == nil && p.accept("||") {
		var right node
		if right, err = p.parseAnd(); err == nil {
			left = logical{left, right, false}
		}
	}
	return left, err
}

func (p *simpleParser) parseAnd() (node, error) {
	left, err := p.parseCompare()
	for err == nil && p.accept("&&") {
		var right node
		if right, err = p.parseCompare(); err == nil {
			left = logical{left, right, true}
		}
	}
	return left, err
}

var compareOps = []string{"<=", ">=", "==", "!=", "<", ">"}

func (p *simpleParser) parseCompare() (node, error) {
	left, err := p.parseUnary()
	for err == nil {
		op := ""
		for _, o := range compareOps {
			if p.accept(o) {
				op = o
				break
			}
		}
		if op == "" {
			break
		}
		var right node
		if right, err = p.parseUnary(); err == nil {
			left = comparison{op, left, right}
		}
	}
	return left, err
}

func (p *simpleParser) parseUnary() (node, error) {
	if p.accept("!") {
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return negation{operand}, nil
	}
	return p.parsePrimary()
}

var numberRe = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?`)

const delimiters = " \t\r\n()&|<>=!'["

func (p *simpleParser) parsePrimary() (node, error) {
	p.skipSpace()
	if p.pos >= len(p.s) {
		return nil, p.errorf("unexpected end")
	}
	switch c := p.s[p.pos]; {
	case c == '(':
		p.pos++
		n, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if !p.accept(")") {
			return nil, p.errorf("missing )")
		}
		return n, nil
	case c == '\'':
		return p.parseString()
	case c == '$':
		return p.parseExpr()
	case c == '-' || (c >= '0' && c <= '9'):
		if lit := numberRe.FindString(p.s[p.pos:]); lit != "" {
			p.pos += len(lit)
			return constant{json.Number(lit)}, nil
		}
	default:
		for _, w := range []struct {
			word string
			v    any
		}{{"true", true}, {"false", false}, {"null", nil}} {
			if strings.HasPrefix(p.s[p.pos:], w.word) {
				p.pos += len(w.word)
				return constant{w.v}, nil
			}
		}
	}
	return nil, p.errorf("unexpected %q", p.s[p.pos:])
}

func (p *simpleParser) parseString() (node, error) {
	var b strings.Builder
	for i := p.pos + 1; i < len(p.s); i++ {
		if p.s[i] != '\'' {
			b.WriteByte(p.s[i])
			continue
		}
		if i+1 < len(p.s) && p.s[i+1] == '\'' {
			b.WriteByte('\'')
			i++
			continue
		}
		p.pos = i + 1
		return constant{b.String()}, nil
	}
	return nil, p.errorf("unterminated string")
}

func (p *simpleParser) parseExpr() (node, error) {
	end := p.pos
	for end < len(p.s) && strings.IndexByte(delimiters, p.s[end]) < 0 {
		end++
	}
	e, err := parseExpression(p.s[p.pos:end], p.ver, true)
	if err != nil {
		return nil, err
	}
	p.pos = end
	p.exprs = append(p.exprs, e)
	n := reference{e: e}
	for p.pos < len(p.s) {
		switch p.s[p.pos] {
		case '[':
			closing := strings.IndexByte(p.s[p.pos:], ']')
			if closing < 0 {
				return nil, p.errorf("missing ]")
			}
			idx, err := strconv.Atoi(p.s[p.pos+1 : p.pos+closing])
			if err != nil || idx < 0 {
				return nil, p.errorf("bad index %q", p.s[p.pos+1:p.pos+closing])
			}
			n.steps = append(n.steps, step{index: idx})
			p.pos += closing + 1
		case '.':
			end := p.pos + 1
			for end < len(p.s) && strings.IndexByte(delimiters+".", p.s[end]) < 0 {
				end++
			}
			if end == p.pos+1 {
				return nil, p.errorf("missing name after .")
			}
			n.steps = append(n.steps, step{key: p.s[p.pos+1 : end], isKey: true})
			p.pos = end
		default:
			return n, nil
		}
	}
	return n, nil
}

type constant struct{ v any }

func (c constant) eval(*Scope) (any, error) { return c.v, nil }

type step struct {
	key   string
	index int
	isKey bool
}

type reference struct {
	e     *expression
	steps []step
}

func (r reference) eval(sc *Scope) (any, error) {
	v := r.e.Eval(sc)
	for _, s := range r.steps {
		switch x := v.(type) {
		case map[string]any:
			if !s.isKey {
				return nil, nil
			}
			v = x[s.key]
		case []any:
			if s.isKey || s.index >= len(x) {
				return nil, nil
			}
			v = x[s.index]
		default:
			return nil, nil
		}
	}
	return v, nil
}

type negation struct{ operand node }

func (n negation) eval(sc *Scope) (any, error) {
	b, err := evalBool(n.operand, sc)
	return !b, err
}

type logical struct {
	left, right node
	and         bool
}

func (l logical) eval(sc *Scope) (any, error) {
	a, err := evalBool(l.left, sc)
	if err != nil || a != l.and {
		return a, err
	}
	return evalBool(l.right, sc)
}

func evalBool(n node, sc *Scope) (bool, error) {
	v, err := n.eval(sc)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, errors.New("operand is not a boolean")
	}
	return b, nil
}

type comparison struct {
	op          string
	left, right node
}

func (c comparison) eval(sc *Scope) (any, error) {
	a, err := c.left.eval(sc)
	if err != nil {
		return nil, err
	}
	b, err := c.right.eval(sc)
	if err != nil {
		return nil, err
	}
	a, b = coerce(a, b)
	if err := checkNumbers(a); err != nil {
		return nil, err
	}
	if err := checkNumbers(b); err != nil {
		return nil, err
	}
	switch c.op {
	case "==":
		return equal(a, b), nil
	case "!=":
		return !equal(a, b), nil
	}
	var ord int
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return nil, errors.New("cannot order number and non-number")
		}
		ord = numCmp(x, y)
	case string:
		y, ok := b.(string)
		if !ok {
			return nil, errors.New("cannot order string and non-string")
		}
		ord = strings.Compare(strings.ToLower(x), strings.ToLower(y))
	default:
		return nil, errors.New("operands cannot be ordered")
	}
	switch c.op {
	case "<":
		return ord < 0, nil
	case "<=":
		return ord <= 0, nil
	case ">":
		return ord > 0, nil
	}
	return ord >= 0, nil
}

func isNumeric(s string) bool { return numberRe.FindString(s) == s && s != "" }

// coerce turns a numeric string into a number when the other side is a number.
func coerce(a, b any) (any, any) {
	if n, ok := a.(json.Number); ok {
		if s, ok := b.(string); ok && isNumeric(s) {
			return n, json.Number(s)
		}
	}
	if n, ok := b.(json.Number); ok {
		if s, ok := a.(string); ok && isNumeric(s) {
			return json.Number(s), n
		}
	}
	return a, b
}

var errNumberRange = errors.New("number out of range")

// maxExponent bounds the cost of exact comparison.
const maxExponent = 1000

func parseable(n json.Number) bool {
	_, ok := rat(n)
	return ok
}

func rat(n json.Number) (*big.Rat, bool) {
	if i := strings.IndexAny(string(n), "eE"); i >= 0 {
		exp, err := strconv.Atoi(string(n)[i+1:])
		if err != nil || exp > maxExponent || exp < -maxExponent {
			return nil, false
		}
	}
	return new(big.Rat).SetString(string(n))
}

func numCmp(a, b json.Number) int {
	x, _ := rat(a)
	y, _ := rat(b)
	return x.Cmp(y)
}

// checkNumbers walks v completely, through arrays and objects in sorted key
// order, and fails if any number is unparseable or out of range. Every
// comparison operator runs it on both operands, after numeric-string
// coercion, before comparing.
func checkNumbers(v any) error {
	switch x := v.(type) {
	case json.Number:
		if !parseable(x) {
			return errNumberRange
		}
	case []any:
		for _, e := range x {
			if err := checkNumbers(e); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if err := checkNumbers(x[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

// equal reports deep equality. Numbers must already have passed checkNumbers.
func equal(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && numCmp(x, y) == 0
	case string:
		y, ok := b.(string)
		return ok && strings.EqualFold(x, y)
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !equal(xv, yv) {
				return false
			}
		}
		return true
	}
	return false
}
