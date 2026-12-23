// Package graphql provides Forest's pure-Go, code-first GraphQL engine
// inspired by @nestjs/graphql. It features type-safe generic Query, Mutation,
// and FieldResolver registration, per-field Guards, automatic SDL generation,
// full __schema/__type/__typename introspection, request-scoped DataLoader,
// distributed tracing, and a built-in GraphQL Playground UI.
package graphql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

/* ───────────────────────── AST ───────────────────────── */

type Location struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type Document struct {
	Operations []*OperationDef
	Fragments  map[string]*FragmentDef
}

type OperationDef struct {
	Type         string // "query" | "mutation" | "subscription"
	Name         string
	VariableDefs []*VariableDef
	Directives   []*Directive
	Selections   []Selection
	Loc          Location
}

type VariableDef struct {
	Name         string
	DefaultValue Value
	Loc          Location
}

type FragmentDef struct {
	Name          string
	TypeCondition string
	Directives    []*Directive
	Selections    []Selection
	Loc           Location
}

type Selection interface{ selectionNode() }

type FieldSel struct {
	Alias      string
	Name       string
	Arguments  map[string]Value
	Directives []*Directive
	Selections []Selection
	Loc        Location
}

func (*FieldSel) selectionNode() {}

type FragmentSpread struct {
	Name       string
	Directives []*Directive
	Loc        Location
}

func (*FragmentSpread) selectionNode() {}

type InlineFragment struct {
	TypeCondition string
	Directives    []*Directive
	Selections    []Selection
	Loc           Location
}

func (*InlineFragment) selectionNode() {}

type Directive struct {
	Name      string
	Arguments map[string]Value
	Loc       Location
}

type ValueKind int

const (
	ValNull ValueKind = iota
	ValVariable
	ValInt
	ValFloat
	ValString
	ValBool
	ValEnum
	ValList
	ValObject
)

type Value struct {
	Kind   ValueKind
	Raw    any // string, int64, float64, bool, []Value, map[string]Value
	Loc    Location
}

/* ───────────────────────── Lexer ───────────────────────── */

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokName
	tokInt
	tokFloat
	tokString
	tokPunct // ! $ ( ) ... : = @ [ ] { | }
)

type token struct {
	kind tokenKind
	val  string
	loc  Location
}

type lexer struct {
	src  string
	pos  int
	line int
	col  int
}

func newLexer(src string) *lexer {
	return &lexer{src: src, line: 1, col: 1}
}

func (l *lexer) peek() byte {
	if l.pos >= len(l.src) {
		return 0
	}
	return l.src[l.pos]
}

func (l *lexer) advance() byte {
	ch := l.src[l.pos]
	l.pos++
	if ch == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return ch
}

func (l *lexer) skipIgnored() {
	for l.pos < len(l.src) {
		ch := l.peek()
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == ',' {
			l.advance()
			continue
		}
		if ch == '#' {
			for l.pos < len(l.src) && l.peek() != '\n' {
				l.advance()
			}
			continue
		}
		break
	}
}

func (l *lexer) nextToken() (token, error) {
	l.skipIgnored()
	loc := Location{Line: l.line, Column: l.col}
	if l.pos >= len(l.src) {
		return token{kind: tokEOF, loc: loc}, nil
	}

	ch := l.peek()
	// Spread operator "..."
	if ch == '.' {
		if strings.HasPrefix(l.src[l.pos:], "...") {
			l.advance()
			l.advance()
			l.advance()
			return token{kind: tokPunct, val: "...", loc: loc}, nil
		}
		return token{}, fmt.Errorf("graphql: unexpected '.' at %d:%d", loc.Line, loc.Column)
	}

	// Single-char punctuators
	if strings.ContainsRune("!$():=@[]{|}", rune(ch)) {
		l.advance()
		return token{kind: tokPunct, val: string(ch), loc: loc}, nil
	}

	// Strings (regular and block """...""")
	if ch == '"' {
		if strings.HasPrefix(l.src[l.pos:], `"""`) {
			return l.readBlockString(loc)
		}
		return l.readString(loc)
	}

	// Numbers
	if ch == '-' || (ch >= '0' && ch <= '9') {
		return l.readNumber(loc)
	}

	// Names
	if ch == '_' || unicode.IsLetter(rune(ch)) {
		start := l.pos
		for l.pos < len(l.src) {
			c := l.peek()
			if c == '_' || unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)) {
				l.advance()
			} else {
				break
			}
		}
		return token{kind: tokName, val: l.src[start:l.pos], loc: loc}, nil
	}

	return token{}, fmt.Errorf("graphql: unexpected character %q at %d:%d", ch, loc.Line, loc.Column)
}

func (l *lexer) readString(loc Location) (token, error) {
	l.advance() // opening "
	var b strings.Builder
	for l.pos < len(l.src) {
		ch := l.advance()
		if ch == '"' {
			return token{kind: tokString, val: b.String(), loc: loc}, nil
		}
		if ch == '\n' || ch == '\r' {
			return token{}, fmt.Errorf("graphql: unterminated string at %d:%d", loc.Line, loc.Column)
		}
		if ch == '\\' {
			if l.pos >= len(l.src) {
				return token{}, fmt.Errorf("graphql: unterminated escape at %d:%d", loc.Line, loc.Column)
			}
			esc := l.advance()
			switch esc {
			case '"', '\\', '/':
				b.WriteByte(esc)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if l.pos+4 > len(l.src) {
					return token{}, fmt.Errorf("graphql: invalid unicode escape at %d:%d", loc.Line, loc.Column)
				}
				hexStr := l.src[l.pos : l.pos+4]
				for range 4 {
					l.advance()
				}
				code, err := strconv.ParseInt(hexStr, 16, 32)
				if err != nil {
					return token{}, fmt.Errorf("graphql: invalid unicode escape \\u%s", hexStr)
				}
				b.WriteRune(rune(code))
			default:
				return token{}, fmt.Errorf("graphql: invalid escape \\%c at %d:%d", esc, loc.Line, loc.Column)
			}
			continue
		}
		b.WriteByte(ch)
	}
	return token{}, fmt.Errorf("graphql: unterminated string at %d:%d", loc.Line, loc.Column)
}

func (l *lexer) readBlockString(loc Location) (token, error) {
	for range 3 {
		l.advance()
	}
	var b strings.Builder
	for l.pos < len(l.src) {
		if strings.HasPrefix(l.src[l.pos:], `"""`) {
			for range 3 {
				l.advance()
			}
			return token{kind: tokString, val: strings.TrimSpace(b.String()), loc: loc}, nil
		}
		b.WriteByte(l.advance())
	}
	return token{}, fmt.Errorf("graphql: unterminated block string at %d:%d", loc.Line, loc.Column)
}

func (l *lexer) readNumber(loc Location) (token, error) {
	start := l.pos
	isFloat := false
	if l.peek() == '-' {
		l.advance()
	}
	for l.pos < len(l.src) && l.peek() >= '0' && l.peek() <= '9' {
		l.advance()
	}
	if l.peek() == '.' {
		isFloat = true
		l.advance()
		for l.pos < len(l.src) && l.peek() >= '0' && l.peek() <= '9' {
			l.advance()
		}
	}
	if l.peek() == 'e' || l.peek() == 'E' {
		isFloat = true
		l.advance()
		if l.peek() == '+' || l.peek() == '-' {
			l.advance()
		}
		for l.pos < len(l.src) && l.peek() >= '0' && l.peek() <= '9' {
			l.advance()
		}
	}
	kind := tokInt
	if isFloat {
		kind = tokFloat
	}
	return token{kind: kind, val: l.src[start:l.pos], loc: loc}, nil
}

/* ───────────────────────── Parser ───────────────────────── */

type parser struct {
	tokens []token
	pos    int
}

// Parse parses a GraphQL query/mutation document into an AST.
func Parse(src string) (*Document, error) {
	lex := newLexer(src)
	var toks []token
	for {
		tok, err := lex.nextToken()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		if tok.kind == tokEOF {
			break
		}
	}
	p := &parser{tokens: toks}
	return p.parseDocument()
}

func (p *parser) cur() token {
	if p.pos >= len(p.tokens) {
		return token{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *parser) next() token {
	t := p.cur()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return t
}

func (p *parser) expectPunct(val string) error {
	t := p.cur()
	if t.kind != tokPunct || t.val != val {
		return fmt.Errorf("graphql: expected %q, got %q at %d:%d", val, t.val, t.loc.Line, t.loc.Column)
	}
	p.next()
	return nil
}

func (p *parser) expectName() (token, error) {
	t := p.cur()
	if t.kind != tokName {
		return token{}, fmt.Errorf("graphql: expected name, got %q at %d:%d", t.val, t.loc.Line, t.loc.Column)
	}
	p.next()
	return t, nil
}

func (p *parser) parseDocument() (*Document, error) {
	doc := &Document{Fragments: make(map[string]*FragmentDef)}
	for p.cur().kind != tokEOF {
		t := p.cur()
		if t.kind == tokPunct && t.val == "{" {
			sels, err := p.parseSelectionSet()
			if err != nil {
				return nil, err
			}
			doc.Operations = append(doc.Operations, &OperationDef{
				Type:       "query",
				Selections: sels,
				Loc:        t.loc,
			})
			continue
		}
		if t.kind == tokName && (t.val == "query" || t.val == "mutation" || t.val == "subscription") {
			op, err := p.parseOperation()
			if err != nil {
				return nil, err
			}
			doc.Operations = append(doc.Operations, op)
			continue
		}
		if t.kind == tokName && t.val == "fragment" {
			frag, err := p.parseFragmentDef()
			if err != nil {
				return nil, err
			}
			doc.Fragments[frag.Name] = frag
			continue
		}
		return nil, fmt.Errorf("graphql: unexpected token %q at %d:%d", t.val, t.loc.Line, t.loc.Column)
	}
	if len(doc.Operations) == 0 {
		return nil, fmt.Errorf("graphql: document contains no operations")
	}
	return doc, nil
}

func (p *parser) parseOperation() (*OperationDef, error) {
	opTok := p.next()
	op := &OperationDef{Type: opTok.val, Loc: opTok.loc}
	if p.cur().kind == tokName {
		op.Name = p.next().val
	}
	if p.cur().kind == tokPunct && p.cur().val == "(" {
		vars, err := p.parseVariableDefs()
		if err != nil {
			return nil, err
		}
		op.VariableDefs = vars
	}
	dirs, err := p.parseDirectives()
	if err != nil {
		return nil, err
	}
	op.Directives = dirs
	sels, err := p.parseSelectionSet()
	if err != nil {
		return nil, err
	}
	op.Selections = sels
	return op, nil
}

func (p *parser) parseVariableDefs() ([]*VariableDef, error) {
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	var out []*VariableDef
	for !(p.cur().kind == tokPunct && p.cur().val == ")") {
		loc := p.cur().loc
		if err := p.expectPunct("$"); err != nil {
			return nil, err
		}
		nameTok, err := p.expectName()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(":"); err != nil {
			return nil, err
		}
		if err := p.skipTypeRef(); err != nil {
			return nil, err
		}
		vd := &VariableDef{Name: nameTok.val, Loc: loc}
		if p.cur().kind == tokPunct && p.cur().val == "=" {
			p.next()
			val, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			vd.DefaultValue = val
		}
		// Optional variable directives
		if _, err := p.parseDirectives(); err != nil {
			return nil, err
		}
		out = append(out, vd)
	}
	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *parser) skipTypeRef() error {
	if p.cur().kind == tokPunct && p.cur().val == "[" {
		p.next()
		if err := p.skipTypeRef(); err != nil {
			return err
		}
		if err := p.expectPunct("]"); err != nil {
			return err
		}
	} else {
		if _, err := p.expectName(); err != nil {
			return err
		}
	}
	if p.cur().kind == tokPunct && p.cur().val == "!" {
		p.next()
	}
	return nil
}

func (p *parser) parseFragmentDef() (*FragmentDef, error) {
	loc := p.next().loc // "fragment"
	nameTok, err := p.expectName()
	if err != nil {
		return nil, err
	}
	onTok, err := p.expectName()
	if err != nil || onTok.val != "on" {
		return nil, fmt.Errorf("graphql: expected 'on' in fragment definition at %d:%d", onTok.loc.Line, onTok.loc.Column)
	}
	typeTok, err := p.expectName()
	if err != nil {
		return nil, err
	}
	dirs, err := p.parseDirectives()
	if err != nil {
		return nil, err
	}
	sels, err := p.parseSelectionSet()
	if err != nil {
		return nil, err
	}
	return &FragmentDef{
		Name:          nameTok.val,
		TypeCondition: typeTok.val,
		Directives:    dirs,
		Selections:    sels,
		Loc:           loc,
	}, nil
}

func (p *parser) parseSelectionSet() ([]Selection, error) {
	if err := p.expectPunct("{"); err != nil {
		return nil, err
	}
	var sels []Selection
	for !(p.cur().kind == tokPunct && p.cur().val == "}") {
		if p.cur().kind == tokEOF {
			return nil, fmt.Errorf("graphql: unexpected EOF in selection set")
		}
		if p.cur().kind == tokPunct && p.cur().val == "..." {
			spreadLoc := p.next().loc
			if p.cur().kind == tokName && p.cur().val != "on" {
				fragName := p.next().val
				dirs, err := p.parseDirectives()
				if err != nil {
					return nil, err
				}
				sels = append(sels, &FragmentSpread{Name: fragName, Directives: dirs, Loc: spreadLoc})
				continue
			}
			var typeCond string
			if p.cur().kind == tokName && p.cur().val == "on" {
				p.next()
				tt, err := p.expectName()
				if err != nil {
					return nil, err
				}
				typeCond = tt.val
			}
			dirs, err := p.parseDirectives()
			if err != nil {
				return nil, err
			}
			sub, err := p.parseSelectionSet()
			if err != nil {
				return nil, err
			}
			sels = append(sels, &InlineFragment{
				TypeCondition: typeCond,
				Directives:    dirs,
				Selections:    sub,
				Loc:           spreadLoc,
			})
			continue
		}

		field, err := p.parseField()
		if err != nil {
			return nil, err
		}
		sels = append(sels, field)
	}
	if err := p.expectPunct("}"); err != nil {
		return nil, err
	}
	return sels, nil
}

func (p *parser) parseField() (*FieldSel, error) {
	first, err := p.expectName()
	if err != nil {
		return nil, err
	}
	f := &FieldSel{Name: first.val, Loc: first.loc}
	if p.cur().kind == tokPunct && p.cur().val == ":" {
		p.next()
		realName, err := p.expectName()
		if err != nil {
			return nil, err
		}
		f.Alias = first.val
		f.Name = realName.val
	}
	if p.cur().kind == tokPunct && p.cur().val == "(" {
		args, err := p.parseArguments()
		if err != nil {
			return nil, err
		}
		f.Arguments = args
	}
	dirs, err := p.parseDirectives()
	if err != nil {
		return nil, err
	}
	f.Directives = dirs
	if p.cur().kind == tokPunct && p.cur().val == "{" {
		sub, err := p.parseSelectionSet()
		if err != nil {
			return nil, err
		}
		f.Selections = sub
	}
	return f, nil
}

func (p *parser) parseArguments() (map[string]Value, error) {
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	args := make(map[string]Value)
	for !(p.cur().kind == tokPunct && p.cur().val == ")") {
		nameTok, err := p.expectName()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(":"); err != nil {
			return nil, err
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		args[nameTok.val] = val
	}
	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}
	return args, nil
}

func (p *parser) parseDirectives() ([]*Directive, error) {
	var dirs []*Directive
	for p.cur().kind == tokPunct && p.cur().val == "@" {
		loc := p.next().loc
		nameTok, err := p.expectName()
		if err != nil {
			return nil, err
		}
		var args map[string]Value
		if p.cur().kind == tokPunct && p.cur().val == "(" {
			args, err = p.parseArguments()
			if err != nil {
				return nil, err
			}
		}
		dirs = append(dirs, &Directive{Name: nameTok.val, Arguments: args, Loc: loc})
	}
	return dirs, nil
}

func (p *parser) parseValue() (Value, error) {
	t := p.cur()
	switch t.kind {
	case tokPunct:
		switch t.val {
		case "$":
			p.next()
			nameTok, err := p.expectName()
			if err != nil {
				return Value{}, err
			}
			return Value{Kind: ValVariable, Raw: nameTok.val, Loc: t.loc}, nil
		case "[":
			p.next()
			var list []Value
			for !(p.cur().kind == tokPunct && p.cur().val == "]") {
				v, err := p.parseValue()
				if err != nil {
					return Value{}, err
				}
				list = append(list, v)
			}
			if err := p.expectPunct("]"); err != nil {
				return Value{}, err
			}
			return Value{Kind: ValList, Raw: list, Loc: t.loc}, nil
		case "{":
			p.next()
			obj := make(map[string]Value)
			for !(p.cur().kind == tokPunct && p.cur().val == "}") {
				k, err := p.expectName()
				if err != nil {
					return Value{}, err
				}
				if err := p.expectPunct(":"); err != nil {
					return Value{}, err
				}
				v, err := p.parseValue()
				if err != nil {
					return Value{}, err
				}
				obj[k.val] = v
			}
			if err := p.expectPunct("}"); err != nil {
				return Value{}, err
			}
			return Value{Kind: ValObject, Raw: obj, Loc: t.loc}, nil
		}
	case tokInt:
		p.next()
		n, err := strconv.ParseInt(t.val, 10, 64)
		if err != nil {
			return Value{}, err
		}
		return Value{Kind: ValInt, Raw: n, Loc: t.loc}, nil
	case tokFloat:
		p.next()
		f, err := strconv.ParseFloat(t.val, 64)
		if err != nil {
			return Value{}, err
		}
		return Value{Kind: ValFloat, Raw: f, Loc: t.loc}, nil
	case tokString:
		p.next()
		return Value{Kind: ValString, Raw: t.val, Loc: t.loc}, nil
	case tokName:
		p.next()
		switch t.val {
		case "true":
			return Value{Kind: ValBool, Raw: true, Loc: t.loc}, nil
		case "false":
			return Value{Kind: ValBool, Raw: false, Loc: t.loc}, nil
		case "null":
			return Value{Kind: ValNull, Raw: nil, Loc: t.loc}, nil
		default:
			return Value{Kind: ValEnum, Raw: t.val, Loc: t.loc}, nil
		}
	}
	return Value{}, fmt.Errorf("graphql: unexpected value token %q at %d:%d", t.val, t.loc.Line, t.loc.Column)
}
