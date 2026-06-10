// Package expr is the small predicate language used across ELO:
//
//   - Action preconditions:        "current.tier != input.tier"        (elo_ontology.md §4)
//   - Access policy row filters:   "object.fleet_id = actor.fleet_id"  (elo_ontology.md §17)
//   - Action rule conditions:      "object.fleet_id = actor.fleet_id"
//
// The grammar is deliberately tiny — dotted identifiers, literals, comparison
// operators, `in`, and boolean composition. Anything heavier belongs in a
// Function, not a schema expression.
//
//	expr     := orExpr
//	orExpr   := andExpr { "or" andExpr }
//	andExpr  := unary { "and" unary }
//	unary    := "not" unary | comparison
//	compare  := operand [ ("=" | "==" | "!=" | ">" | ">=" | "<" | "<=" | "in") operand ]
//	operand  := ident | string | number | bool | null | list | "(" expr ")"
package expr

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Env resolves dotted identifiers to values. The caller seeds it with the
// namespaces the expression context provides (current, input, object, actor).
type Env map[string]any

// Resolve walks a dotted path ("actor.fleet_id") through nested maps.
func (e Env) Resolve(path string) (any, bool) {
	parts := strings.Split(path, ".")
	var cur any = map[string]any(e)
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// Eval parses and evaluates the expression against env. Unknown identifiers
// resolve to nil — comparisons against nil are false except != which is true,
// matching SQL-ish NULL intuition without a third truth value.
func Eval(src string, env Env) (bool, error) {
	p := &parser{toks: lex(src), src: src}
	v, err := p.parseOr(env)
	if err != nil {
		return false, fmt.Errorf("expr %q: %w", src, err)
	}
	if !p.eof() {
		return false, fmt.Errorf("expr %q: unexpected trailing input at %q", src, p.peek().text)
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("expr %q: not a boolean expression", src)
	}
	return b, nil
}

// ---- lexer ----

type tokKind int

const (
	tokIdent tokKind = iota
	tokString
	tokNumber
	tokOp
	tokLParen
	tokRParen
	tokLBracket
	tokRBracket
	tokComma
	tokEOF
)

type token struct {
	kind tokKind
	text string
}

func lex(src string) []token {
	var toks []token
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case unicode.IsSpace(rune(c)):
			i++
		case c == '(':
			toks = append(toks, token{tokLParen, "("})
			i++
		case c == ')':
			toks = append(toks, token{tokRParen, ")"})
			i++
		case c == '[':
			toks = append(toks, token{tokLBracket, "["})
			i++
		case c == ']':
			toks = append(toks, token{tokRBracket, "]"})
			i++
		case c == ',':
			toks = append(toks, token{tokComma, ","})
			i++
		case c == '\'' || c == '"':
			quote := c
			j := i + 1
			for j < len(src) && src[j] != quote {
				j++
			}
			toks = append(toks, token{tokString, src[i+1 : min(j, len(src))]})
			i = j + 1
		case strings.ContainsRune("=!<>", rune(c)):
			j := i + 1
			if j < len(src) && src[j] == '=' {
				j++
			}
			toks = append(toks, token{tokOp, src[i:j]})
			i = j
		case c == '-' || unicode.IsDigit(rune(c)):
			j := i + 1
			for j < len(src) && (unicode.IsDigit(rune(src[j])) || src[j] == '.') {
				j++
			}
			toks = append(toks, token{tokNumber, src[i:j]})
			i = j
		default:
			j := i
			for j < len(src) && (unicode.IsLetter(rune(src[j])) || unicode.IsDigit(rune(src[j])) || src[j] == '_' || src[j] == '.') {
				j++
			}
			if j == i { // unknown rune — skip to avoid infinite loop, surfaces as parse error
				j++
			}
			toks = append(toks, token{tokIdent, src[i:j]})
			i = j
		}
	}
	toks = append(toks, token{tokEOF, ""})
	return toks
}

// ---- parser/evaluator ----

type parser struct {
	toks []token
	pos  int
	src  string
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) next() token { t := p.toks[p.pos]; p.pos++; return t }
func (p *parser) eof() bool   { return p.peek().kind == tokEOF }

func (p *parser) parseOr(env Env) (any, error) {
	left, err := p.parseAnd(env)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokIdent && p.peek().text == "or" {
		p.next()
		right, err := p.parseAnd(env)
		if err != nil {
			return nil, err
		}
		left = truthy(left) || truthy(right)
	}
	return left, nil
}

func (p *parser) parseAnd(env Env) (any, error) {
	left, err := p.parseUnary(env)
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokIdent && p.peek().text == "and" {
		p.next()
		right, err := p.parseUnary(env)
		if err != nil {
			return nil, err
		}
		left = truthy(left) && truthy(right)
	}
	return left, nil
}

func (p *parser) parseUnary(env Env) (any, error) {
	if p.peek().kind == tokIdent && p.peek().text == "not" {
		p.next()
		v, err := p.parseUnary(env)
		if err != nil {
			return nil, err
		}
		return !truthy(v), nil
	}
	return p.parseComparison(env)
}

func (p *parser) parseComparison(env Env) (any, error) {
	left, err := p.parseOperand(env)
	if err != nil {
		return nil, err
	}
	t := p.peek()
	isOp := t.kind == tokOp || (t.kind == tokIdent && t.text == "in")
	if !isOp {
		return left, nil
	}
	p.next()
	right, err := p.parseOperand(env)
	if err != nil {
		return nil, err
	}
	return compare(t.text, left, right)
}

func (p *parser) parseOperand(env Env) (any, error) {
	t := p.next()
	switch t.kind {
	case tokString:
		return t.text, nil
	case tokNumber:
		f, err := strconv.ParseFloat(t.text, 64)
		if err != nil {
			return nil, fmt.Errorf("bad number %q", t.text)
		}
		return f, nil
	case tokLParen:
		v, err := p.parseOr(env)
		if err != nil {
			return nil, err
		}
		if p.next().kind != tokRParen {
			return nil, fmt.Errorf("missing )")
		}
		return v, nil
	case tokLBracket:
		var items []any
		for p.peek().kind != tokRBracket {
			v, err := p.parseOperand(env)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
			if p.peek().kind == tokComma {
				p.next()
			}
		}
		p.next() // ]
		return items, nil
	case tokIdent:
		switch t.text {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null", "nil":
			return nil, nil
		}
		v, _ := env.Resolve(t.text)
		return v, nil
	}
	return nil, fmt.Errorf("unexpected token %q", t.text)
}

func compare(op string, left, right any) (any, error) {
	switch op {
	case "=", "==":
		return equal(left, right), nil
	case "!=":
		return !equal(left, right), nil
	case "in":
		list, ok := right.([]any)
		if !ok {
			return nil, fmt.Errorf("right side of `in` must be a list")
		}
		for _, item := range list {
			if equal(left, item) {
				return true, nil
			}
		}
		return false, nil
	case ">", ">=", "<", "<=":
		lf, lok := toFloat(left)
		rf, rok := toFloat(right)
		if !lok || !rok {
			return false, nil // nil or non-numeric — SQL NULL intuition
		}
		switch op {
		case ">":
			return lf > rf, nil
		case ">=":
			return lf >= rf, nil
		case "<":
			return lf < rf, nil
		case "<=":
			return lf <= rf, nil
		}
	}
	return nil, fmt.Errorf("unknown operator %q", op)
}

func equal(a, b any) bool {
	if af, ok := toFloat(a); ok {
		if bf, ok := toFloat(b); ok {
			return af == bf
		}
	}
	return fmt.Sprint(a) == fmt.Sprint(b) && (a == nil) == (b == nil)
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case nil:
		return false
	default:
		return true
	}
}
