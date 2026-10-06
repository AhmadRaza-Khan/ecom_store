// Package segmentql parses customer segment queries (specs 10 §2), e.g.
//
//	number_of_orders >= 3 AND amount_spent > 500 AND last_order_date > -90d
//	customer_tags CONTAINS 'vip' OR NOT products_purchased(id: '…')
//
// into an AST and compiles the AST to parameterized SQL over customers "c".
// Only whitelisted fields and operators exist; every user value becomes a
// bound parameter, never SQL text.
package segmentql

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxQueryLen   = 4000
	MaxConditions = 50
	MaxDepth      = 12
	MaxStringLen  = 255
)

// Node is one AST node. Op: and | or | not | cmp | fn.
type Node struct {
	Op     string           `json:"op"`
	Args   []*Node          `json:"args,omitempty"`   // and, or, not
	Field  string           `json:"field,omitempty"`  // cmp
	Cmp    string           `json:"cmp,omitempty"`    // = != > >= < <= contains not_contains between is_null is_not_null
	Value  *Value           `json:"value,omitempty"`  // cmp (between: lower bound)
	Value2 *Value           `json:"value2,omitempty"` // between: upper bound
	Fn     string           `json:"fn,omitempty"`     // fn
	Params map[string]Value `json:"params,omitempty"` // fn
	Pos    int              `json:"-"`                // byte offset, for errors
}

// Value is a literal. Kind: number | string | date (2026-01-31) | relative (-90d) | bool.
type Value struct {
	Kind string `json:"kind"`
	Raw  string `json:"raw"`
}

// Error is a parse or validation error at a byte offset of the query.
type Error struct {
	Pos int    `json:"position"`
	Msg string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (at %d)", e.Msg, e.Pos) }

func errAt(pos int, format string, args ...any) *Error {
	return &Error{Pos: pos, Msg: fmt.Sprintf(format, args...)}
}

// ---------- lexer ----------

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tNumber
	tString
	tDate
	tRelative
	tOp // = != <> > >= < <=
	tLParen
	tRParen
	tComma
	tColon
)

type token struct {
	kind tokKind
	text string // identifiers upper-cased for keywords check via kw()
	pos  int
}

func (t token) kw() string {
	if t.kind != tIdent {
		return ""
	}
	return strings.ToUpper(t.text)
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func lex(src string) ([]token, error) {
	var out []token
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(':
			out = append(out, token{tLParen, "(", i})
			i++
		case c == ')':
			out = append(out, token{tRParen, ")", i})
			i++
		case c == ',':
			out = append(out, token{tComma, ",", i})
			i++
		case c == ':':
			out = append(out, token{tColon, ":", i})
			i++
		case c == '=' || c == '!' || c == '<' || c == '>':
			two := ""
			if i+1 < len(src) {
				two = src[i : i+2]
			}
			switch two {
			case "!=", ">=", "<=", "<>", "==":
				op := map[string]string{"<>": "!=", "==": "="}[two]
				if op == "" {
					op = two
				}
				out = append(out, token{tOp, op, i})
				i += 2
			default:
				if c == '!' {
					return nil, errAt(i, "Unexpected '!'. Use != or NOT.")
				}
				out = append(out, token{tOp, string(c), i})
				i++
			}
		case c == '\'' || c == '"':
			s, n, err := lexString(src, i)
			if err != nil {
				return nil, err
			}
			out = append(out, token{tString, s, i})
			i += n
		case isDigit(c) || (c == '-' || c == '+') && i+1 < len(src) && isDigit(src[i+1]):
			t, n, err := lexNumberish(src, i)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
			i += n
		default:
			r, _ := utf8.DecodeRuneInString(src[i:])
			if r == '_' || unicode.IsLetter(r) {
				j := i
				for j < len(src) {
					r, size := utf8.DecodeRuneInString(src[j:])
					if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
						break
					}
					j += size
				}
				out = append(out, token{tIdent, src[i:j], i})
				i = j
				continue
			}
			return nil, errAt(i, "Unexpected character %q.", string(r))
		}
	}
	return append(out, token{tEOF, "", len(src)}), nil
}

func lexString(src string, start int) (string, int, error) {
	quote := src[start]
	var b strings.Builder
	i := start + 1
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\\' && i+1 < len(src):
			b.WriteByte(src[i+1])
			i += 2
		case c == quote && i+1 < len(src) && src[i+1] == quote: // SQL-style doubled quote
			b.WriteByte(quote)
			i += 2
		case c == quote:
			s := b.String()
			if utf8.RuneCountInString(s) > MaxStringLen {
				return "", 0, errAt(start, "Text values can be at most %d characters.", MaxStringLen)
			}
			if !utf8.ValidString(s) {
				return "", 0, errAt(start, "Text is not valid UTF-8.")
			}
			return s, i + 1 - start, nil
		default:
			b.WriteByte(c)
			i++
		}
	}
	return "", 0, errAt(start, "Unclosed quote.")
}

// lexNumberish reads 12, 12.5, -90d (relative date), 2026-01-31 (date).
func lexNumberish(src string, start int) (token, int, error) {
	i := start
	if src[i] == '-' || src[i] == '+' {
		i++
	}
	for i < len(src) && isDigit(src[i]) {
		i++
	}
	// Date: 4 digits then -MM-DD.
	if i-start == 4 && i+6 <= len(src) && src[i] == '-' && isDigit(src[i+1]) && isDigit(src[i+2]) && src[i+3] == '-' && isDigit(src[i+4]) && isDigit(src[i+5]) {
		end := i + 6
		if end < len(src) && isIdentByte(src[end]) {
			return token{}, 0, errAt(start, "Dates look like 2026-01-31.")
		}
		return token{tDate, src[start:end], start}, end - start, nil
	}
	if i < len(src) && strings.ContainsRune("dwmy", rune(src[i])) && (i+1 == len(src) || !isIdentByte(src[i+1])) {
		if src[start] != '-' && src[start] != '+' {
			return token{}, 0, errAt(start, "Relative dates need a sign, like -30d.")
		}
		return token{tRelative, src[start : i+1], start}, i + 1 - start, nil
	}
	if i < len(src) && src[i] == '.' {
		i++
		j := i
		for i < len(src) && isDigit(src[i]) {
			i++
		}
		if i == j {
			return token{}, 0, errAt(start, "Numbers look like 12 or 12.50.")
		}
	}
	if i < len(src) && isIdentByte(src[i]) {
		return token{}, 0, errAt(start, "Unexpected text after number.")
	}
	if i-start > 24 {
		return token{}, 0, errAt(start, "Number is too long.")
	}
	return token{tNumber, src[start:i], start}, i - start, nil
}

func isIdentByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || isDigit(b) || b >= 0x80
}

// ---------- parser ----------

type parser struct {
	toks  []token
	i     int
	conds int
}

func (p *parser) peek() token { return p.toks[p.i] }
func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

// Parse parses and validates a query against the field registry.
func Parse(src string) (*Node, error) {
	if strings.TrimSpace(src) == "" {
		return nil, errAt(0, "Write a condition, like number_of_orders >= 1.")
	}
	if len(src) > MaxQueryLen {
		return nil, errAt(MaxQueryLen, "Queries can be at most %d characters.", MaxQueryLen)
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	n, err := p.or(0)
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, errAt(t.pos, "Unexpected %q. Join conditions with AND or OR.", t.text)
	}
	return n, nil
}

func (p *parser) or(depth int) (*Node, error) {
	return p.binary(depth, "OR", "or", p.and)
}

func (p *parser) and(depth int) (*Node, error) {
	return p.binary(depth, "AND", "and", p.unary)
}

func (p *parser) binary(depth int, kw, op string, sub func(int) (*Node, error)) (*Node, error) {
	first, err := sub(depth)
	if err != nil {
		return nil, err
	}
	args := []*Node{first}
	for p.peek().kw() == kw {
		p.next()
		n, err := sub(depth)
		if err != nil {
			return nil, err
		}
		args = append(args, n)
	}
	if len(args) == 1 {
		return first, nil
	}
	return &Node{Op: op, Args: args, Pos: first.Pos}, nil
}

func (p *parser) unary(depth int) (*Node, error) {
	if depth > MaxDepth {
		return nil, errAt(p.peek().pos, "Too many nested parentheses.")
	}
	t := p.peek()
	switch {
	case t.kw() == "NOT":
		p.next()
		n, err := p.unary(depth + 1)
		if err != nil {
			return nil, err
		}
		return &Node{Op: "not", Args: []*Node{n}, Pos: t.pos}, nil
	case t.kind == tLParen:
		p.next()
		n, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if r := p.next(); r.kind != tRParen {
			return nil, errAt(r.pos, "Missing closing parenthesis.")
		}
		return n, nil
	case t.kind == tIdent:
		p.conds++
		if p.conds > MaxConditions {
			return nil, errAt(t.pos, "A segment can have at most %d conditions.", MaxConditions)
		}
		return p.condition()
	case t.kind == tEOF:
		return nil, errAt(t.pos, "The query ends too early. Add a condition.")
	}
	return nil, errAt(t.pos, "Expected a field name, NOT or '(' but found %q.", t.text)
}

func (p *parser) value() (*Value, error) {
	t := p.next()
	switch t.kind {
	case tNumber:
		return &Value{Kind: "number", Raw: t.text}, nil
	case tString:
		return &Value{Kind: "string", Raw: t.text}, nil
	case tDate:
		return &Value{Kind: "date", Raw: t.text}, nil
	case tRelative:
		return &Value{Kind: "relative", Raw: t.text}, nil
	case tIdent:
		switch t.kw() {
		case "TRUE", "FALSE":
			return &Value{Kind: "bool", Raw: strings.ToLower(t.text)}, nil
		}
		return nil, errAt(t.pos, "Expected a value but found %q. Put text in quotes: '%s'.", t.text, t.text)
	case tEOF:
		return nil, errAt(t.pos, "The query ends too early. Add a value.")
	case tOp, tLParen, tRParen, tComma, tColon:
	}
	return nil, errAt(t.pos, "Expected a value but found %q.", t.text)
}

func (p *parser) condition() (*Node, error) {
	name := p.next()
	field := strings.ToLower(name.text)
	if fn, ok := functions[field]; ok {
		return p.function(name, fn)
	}
	def, ok := fields[field]
	if !ok {
		return nil, errAt(name.pos, "Unknown field %q.%s", name.text, suggest(field))
	}
	n := &Node{Op: "cmp", Field: field, Pos: name.pos}
	t := p.next()
	switch {
	case t.kind == tOp:
		n.Cmp = t.text
	case t.kw() == "CONTAINS":
		n.Cmp = "contains"
	case t.kw() == "NOT" && p.peek().kw() == "CONTAINS":
		p.next()
		n.Cmp = "not_contains"
	case t.kw() == "BETWEEN":
		n.Cmp = "between"
	case t.kw() == "IS":
		n.Cmp = "is_null"
		if p.peek().kw() == "NOT" {
			p.next()
			n.Cmp = "is_not_null"
		}
		if nt := p.next(); nt.kw() != "NULL" {
			return nil, errAt(nt.pos, "Expected NULL after IS.")
		}
	case t.kind == tEOF:
		return nil, errAt(t.pos, "The query ends too early. Add an operator after %s.", field)
	default:
		return nil, errAt(t.pos, "Expected an operator after %s but found %q.", field, t.text)
	}
	if !def.allows(n.Cmp) {
		return nil, errAt(t.pos, "%s supports %s.", field, def.opsText())
	}
	if n.Cmp == "is_null" || n.Cmp == "is_not_null" {
		return n, nil
	}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	n.Value = v
	if n.Cmp == "between" {
		if and := p.next(); and.kw() != "AND" {
			return nil, errAt(and.pos, "BETWEEN needs two values: BETWEEN a AND b.")
		}
		if n.Value2, err = p.value(); err != nil {
			return nil, err
		}
	}
	if err := def.check(n); err != nil {
		return nil, err
	}
	return n, nil
}

// function parses name(param: value, ...).
func (p *parser) function(name token, fn funcDef) (*Node, error) {
	if t := p.next(); t.kind != tLParen {
		return nil, errAt(t.pos, "%s needs parameters, like %s.", name.text, fn.example)
	}
	n := &Node{Op: "fn", Fn: strings.ToLower(name.text), Params: map[string]Value{}, Pos: name.pos}
	for {
		key := p.next()
		if key.kind != tIdent {
			return nil, errAt(key.pos, "Expected a parameter name, like %s.", fn.example)
		}
		k := strings.ToLower(key.text)
		if _, ok := fn.params[k]; !ok {
			return nil, errAt(key.pos, "%s has no parameter %q.", name.text, key.text)
		}
		if _, dup := n.Params[k]; dup {
			return nil, errAt(key.pos, "Parameter %q is repeated.", key.text)
		}
		if c := p.next(); c.kind != tColon {
			return nil, errAt(c.pos, "Expected ':' after %s.", key.text)
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		n.Params[k] = *v
		t := p.next()
		if t.kind == tRParen {
			break
		}
		if t.kind != tComma {
			return nil, errAt(t.pos, "Expected ',' or ')'.")
		}
	}
	if err := fn.check(n); err != nil {
		return nil, err
	}
	return n, nil
}

func suggest(field string) string {
	best, bestD := "", 4
	for name := range fields {
		if d := distance(field, name); d < bestD {
			best, bestD = name, d
		}
	}
	if best == "" {
		return ""
	}
	return " Did you mean " + best + "?"
}

// distance is the Levenshtein distance (short identifiers only).
func distance(a, b string) int {
	if len(a) > 64 || len(b) > 64 {
		return 99
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
