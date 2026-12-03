package preprocess

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrLimit is returned when a file exceeds a configured bound: macro expansions,
// output size, include depth or included bytes.
var ErrLimit = errors.New("preprocess: limit exceeded")

type macro struct {
	name     string
	funcLike bool
	params   []string
	variadic bool
	// variadicName is the name of the variadic parameter: __VA_ARGS__ or a GNU named one.
	variadicName string
	body         []token
	builtin      builtinKind
}

type builtinKind uint8

const (
	notBuiltin builtinKind = iota
	builtinLine
	builtinFile
	builtinCounter
	builtinIncludeLevel
)

func (m *macro) paramIndex(name string) int {
	for i, p := range m.params {
		if p == name {
			return i
		}
	}
	if m.variadic && name == m.variadicName {
		return len(m.params)
	}
	return -1
}

// parseDefine builds a macro from the tokens after "#define". It returns false
// when the directive is malformed.
func parseDefine(tokens []token) (*macro, bool) {
	if len(tokens) == 0 || tokens[0].kind != kindIdent {
		return nil, false
	}
	m := &macro{name: tokens[0].text}
	rest := tokens[1:]
	if len(rest) > 0 && rest[0].kind == kindPunct && rest[0].text == "(" && !rest[0].space {
		m.funcLike = true
		i := 1
		for {
			if i >= len(rest) {
				return nil, false
			}
			t := rest[i]
			if t.kind == kindPunct && t.text == ")" {
				i++
				break
			}
			switch {
			case t.kind == kindPunct && t.text == "...":
				m.variadic, m.variadicName = true, "__VA_ARGS__"
				i++
			case t.kind == kindIdent:
				i++
				if i < len(rest) && rest[i].kind == kindPunct && rest[i].text == "..." {
					m.variadic, m.variadicName = true, t.text
					i++
				} else {
					m.params = append(m.params, t.text)
				}
			default:
				return nil, false
			}
			if i < len(rest) && rest[i].kind == kindPunct && rest[i].text == "," {
				if m.variadic {
					return nil, false
				}
				i++
			} else if i < len(rest) && !(rest[i].kind == kindPunct && rest[i].text == ")") {
				return nil, false
			}
		}
		rest = rest[i:]
	}
	m.body = make([]token, len(rest))
	copy(m.body, rest)
	for i := range m.body {
		m.body[i].start, m.body[i].end = -1, -1
		m.body[i].splice = false
	}
	if len(m.body) > 0 {
		m.body[0].space = false
	}
	return m, true
}

// frame is a macro replacement being rescanned.
type frame struct {
	tokens []token
	pos    int
	name   string
}

// expander rescans a token stream, replacing macro invocations. Its context
// stack implements the C rule that a macro's name is not expanded again inside
// its own expansion.
type expander struct {
	state    *state
	src      []token
	pos      int
	stack    []frame
	pending  []token
	disabled map[string]int
	// owed counts newline bytes of the source consumed by the last invocation.
	owed int
	// depth bounds nested argument pre-expansion.
	depth int
	// lastEnd is the end offset of the last source token read.
	lastEnd int
	// inCondition marks the expansion of a #if expression, where the operand of
	// defined is never expanded, even when defined itself comes from a macro.
	inCondition bool
}

func newExpander(s *state, src []token) *expander {
	return &expander{state: s, src: src, disabled: make(map[string]int)}
}

// read returns the next token of the stream, or false at its end.
func (x *expander) read() (token, bool) {
	if n := len(x.pending); n > 0 {
		t := x.pending[n-1]
		x.pending = x.pending[:n-1]
		if t.end > x.lastEnd {
			x.lastEnd = t.end
		}
		return t, true
	}
	for len(x.stack) > 0 {
		top := &x.stack[len(x.stack)-1]
		if top.pos < len(top.tokens) {
			t := top.tokens[top.pos]
			top.pos++
			return t, true
		}
		x.disabled[top.name]--
		x.stack = x.stack[:len(x.stack)-1]
	}
	if x.pos < len(x.src) {
		t := x.src[x.pos]
		x.pos++
		if t.end > x.lastEnd {
			x.lastEnd = t.end
		}
		return t, true
	}
	return token{}, false
}

func (x *expander) unread(tokens ...token) {
	for i := len(tokens) - 1; i >= 0; i-- {
		x.pending = append(x.pending, tokens[i])
	}
}

// next returns the next token after the expansion of macros: for an identifier
// that names a macro it consumes the invocation and pushes the replacement, so
// the caller sees the replacement's first token.
func (x *expander) next() (token, bool, error) {
	for {
		t, ok := x.read()
		if !ok {
			return token{}, false, nil
		}
		if t.kind != kindIdent || t.noExpand {
			return t, true, nil
		}
		if x.inCondition && t.text == "defined" {
			x.protectDefinedOperand()
			return t, true, nil
		}
		m := x.state.macros[t.text]
		if m == nil {
			return t, true, nil
		}
		if x.disabled[t.text] > 0 {
			t.noExpand = true
			return t, true, nil
		}
		expanded, err := x.invoke(t, m)
		if err != nil {
			return token{}, false, err
		}
		if !expanded {
			return t, true, nil
		}
	}
}

// protectDefinedOperand paints the name after "defined" or "defined (" so that it
// is not expanded.
func (x *expander) protectDefinedOperand() {
	first, ok := x.read()
	if !ok {
		return
	}
	taken := []token{first}
	target := 0
	if first.kind == kindPunct && first.text == "(" {
		second, ok := x.read()
		if ok {
			taken = append(taken, second)
			target = 1
		}
	}
	if taken[target].kind == kindIdent {
		taken[target].noExpand = true
	}
	x.unread(taken...)
}

// invoke expands the macro named by t and pushes its replacement. It reports
// false, having consumed nothing, when a function-like macro is not followed by
// an argument list.
func (x *expander) invoke(t token, m *macro) (bool, error) {
	if err := x.state.charge(); err != nil {
		return false, err
	}
	if m.builtin != notBuiltin {
		replacement := x.state.builtinToken(m, t)
		x.pushFrame(m.name, []token{replacement})
		return true, nil
	}
	if !m.funcLike {
		body := x.substitute(m, nil, t)
		x.pushFrame(m.name, body)
		return true, nil
	}
	// A function-like macro needs "(" next; newlines may lie between.
	var skipped []token
	var open token
	for {
		n, ok := x.read()
		if !ok {
			x.unread(skipped...)
			return false, nil
		}
		if n.kind == kindNewline {
			skipped = append(skipped, n)
			continue
		}
		if n.kind == kindPunct && n.text == "(" {
			open = n
			break
		}
		x.unread(append(skipped, n)...)
		return false, nil
	}
	args, consumed, ok, err := x.collectArguments(m)
	if err != nil {
		return false, err
	}
	if !ok {
		// A malformed call is left as written: the name stays, unexpanded, and the
		// rest is read again.
		x.unread(append(append(skipped, open), consumed...)...)
		return false, nil
	}
	x.owed += len(skipped) + newlines(consumed)
	body := x.substitute(m, args, t)
	x.pushFrame(m.name, body)
	return true, nil
}

func newlines(tokens []token) int {
	count := 0
	for _, t := range tokens {
		if t.kind == kindNewline {
			count++
		}
	}
	return count
}

func (x *expander) pushFrame(name string, tokens []token) {
	if len(tokens) == 0 {
		return
	}
	x.stack = append(x.stack, frame{tokens: tokens, name: name})
	x.disabled[name]++
}

// collectArguments reads the arguments of an invocation up to the matching ")".
// The opening parenthesis has been read. It returns the tokens it consumed, and
// reports false when the arguments are unterminated or their number does not
// match the macro's parameters.
func (x *expander) collectArguments(m *macro) (args [][]token, consumed []token, ok bool, err error) {
	var current []token
	depth := 0
	closed := false
	spaceNext := false
	for {
		t, more := x.read()
		if !more {
			break
		}
		consumed = append(consumed, t)
		if err := x.state.chargeTokens(1); err != nil {
			return nil, consumed, false, err
		}
		if t.kind == kindNewline {
			// A newline separates tokens like a space.
			spaceNext = true
			continue
		}
		if spaceNext {
			t.space, spaceNext = true, false
		}
		if t.kind == kindPunct {
			switch t.text {
			case "(":
				depth++
			case ")":
				if depth == 0 {
					closed = true
				} else {
					depth--
				}
			case ",":
				if depth == 0 && !(m.variadic && len(args) >= len(m.params)) {
					args = append(args, current)
					current = nil
					continue
				}
			}
		}
		if closed {
			break
		}
		current = append(current, t)
	}
	if !closed {
		return nil, consumed, false, nil
	}
	args = append(args, current)
	want := len(m.params)
	switch {
	case m.variadic:
		if len(args) == want {
			args = append(args, nil)
		}
		if len(args) != want+1 {
			return nil, consumed, false, nil
		}
	case want == 0 && len(args) == 1 && len(args[0]) == 0:
		args = nil
	case len(args) != want:
		return nil, consumed, false, nil
	}
	return args, consumed, true, nil
}

// expandList fully expands a token list as an argument is expanded before it is
// substituted: in a context where the macros being expanded stay disabled.
func (x *expander) expandList(tokens []token) ([]token, error) {
	if x.depth > 64 {
		return nil, fmt.Errorf("%w: macro argument nesting", ErrLimit)
	}
	sub := &expander{state: x.state, src: tokens, disabled: make(map[string]int, len(x.disabled)), depth: x.depth + 1, inCondition: x.inCondition}
	for name, count := range x.disabled {
		if count > 0 {
			sub.disabled[name] = count
		}
	}
	var out []token
	for {
		t, ok, err := sub.next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		out = append(out, t)
	}
}

// substitute builds the replacement of an invocation: parameters are replaced
// by their arguments, # stringifies, ## pastes. args is nil for an object-like
// macro. The invocation's source line is given to every token so __LINE__ is
// the line of the invocation.
func (x *expander) substitute(m *macro, args [][]token, invocation token) []token {
	var expanded [][]token
	expandedArg := func(i int) ([]token, error) {
		if expanded == nil {
			expanded = make([][]token, len(args))
		}
		if expanded[i] == nil {
			list, err := x.expandList(args[i])
			if err != nil {
				return nil, err
			}
			if list == nil {
				list = []token{}
			}
			expanded[i] = list
		}
		return expanded[i], nil
	}
	body := m.body
	var out []token
	isPaste := func(i int) bool {
		return i >= 0 && i < len(body) && body[i].kind == kindPunct && body[i].text == "##"
	}
	operand := func(i int, raw bool) ([]token, bool, error) {
		t := body[i]
		if t.kind == kindIdent && m.funcLike {
			if p := m.paramIndex(t.text); p >= 0 && p < len(args) {
				if raw {
					return args[p], true, nil
				}
				list, err := expandedArg(p)
				return list, true, err
			}
		}
		return []token{t}, false, nil
	}
	for i := 0; i < len(body); i++ {
		t := body[i]
		if m.funcLike && t.kind == kindPunct && t.text == "#" && i+1 < len(body) && body[i+1].kind == kindIdent {
			if p := m.paramIndex(body[i+1].text); p >= 0 && p < len(args) {
				out = append(out, token{kind: kindString, text: stringify(args[p]), start: -1, end: -1, space: t.space})
				i++
				continue
			}
		}
		if isPaste(i) {
			// A stray ## at the start or after another ## has nothing to its left.
			continue
		}
		left, wasParam, err := operand(i, isPaste(i+1))
		if err != nil {
			// Expansion limits surface through the state; keep the raw argument.
			left = []token{t}
			wasParam = false
		}
		if !isPaste(i + 1) {
			if wasParam {
				cp := make([]token, len(left))
				copy(cp, left)
				if len(cp) > 0 {
					cp[0].space = t.space
				}
				out = append(out, cp...)
			} else {
				out = append(out, left...)
			}
			continue
		}
		acc := append([]token(nil), left...)
		if wasParam && len(acc) > 0 {
			acc[0].space = t.space
		}
		j := i + 1
		for isPaste(j) && j+1 < len(body) {
			right, rightParam, _ := operand(j+1, true)
			dropComma := false
			if rightParam && m.variadic && body[j+1].text == m.variadicName && len(right) == 0 {
				dropComma = true
			}
			acc = paste(acc, right, dropComma)
			j += 2
		}
		out = append(out, acc...)
		i = j - 1
	}
	for i := range out {
		out[i].line = invocation.line
		out[i].start, out[i].end = -1, -1
		out[i].splice = false
	}
	if len(out) > 0 {
		out[0].space = invocation.space
	}
	return out
}

// paste joins the last token of left with the first of right (the ## operator),
// lexing the result again. With dropComma, a comma before an empty variadic
// argument is removed (the GNU ", ## __VA_ARGS__" extension).
func paste(left, right []token, dropComma bool) []token {
	if len(right) == 0 {
		if dropComma && len(left) > 0 && left[len(left)-1].kind == kindPunct && left[len(left)-1].text == "," {
			return left[:len(left)-1]
		}
		return left
	}
	if len(left) == 0 {
		return append([]token(nil), right...)
	}
	last, first := left[len(left)-1], right[0]
	joined := lex([]byte(last.text + first.text))
	out := append([]token(nil), left[:len(left)-1]...)
	if len(joined) == 0 {
		return append(out, right[1:]...)
	}
	for i, j := range joined {
		if j.kind == kindNewline {
			continue
		}
		j.start, j.end, j.line, j.splice = -1, -1, last.line, false
		if i == 0 {
			j.space = last.space
		} else {
			j.space = false
		}
		out = append(out, j)
	}
	return append(out, right[1:]...)
}

// stringify renders tokens as a string literal for the # operator: runs of
// whitespace between tokens become one space, and quotes and backslashes inside
// string and character literals are escaped.
func stringify(tokens []token) string {
	var b strings.Builder
	b.WriteByte('"')
	for i, t := range tokens {
		if i > 0 && t.space {
			b.WriteByte(' ')
		}
		if t.kind == kindString || t.kind == kindChar {
			for _, c := range []byte(t.text) {
				if c == '"' || c == '\\' {
					b.WriteByte('\\')
				}
				b.WriteByte(c)
			}
		} else {
			b.WriteString(t.text)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (s *state) builtinToken(m *macro, at token) token {
	switch m.builtin {
	case builtinLine:
		return token{kind: kindNumber, text: strconv.Itoa(int(at.line)), start: -1, end: -1, line: at.line, space: at.space}
	case builtinFile:
		return token{kind: kindString, text: strconv.Quote(s.file.display), start: -1, end: -1, line: at.line, space: at.space}
	case builtinCounter:
		s.counter++
		return token{kind: kindNumber, text: strconv.Itoa(s.counter - 1), start: -1, end: -1, line: at.line, space: at.space}
	default:
		return token{kind: kindNumber, text: strconv.Itoa(s.file.level), start: -1, end: -1, line: at.line, space: at.space}
	}
}

// render writes tokens as C text. A space separates two tokens when the source
// had one, or when joining them would read as a different token.
func render(tokens []token) string {
	var b strings.Builder
	for i, t := range tokens {
		if t.kind == kindNewline {
			continue
		}
		if i > 0 && b.Len() > 0 && (t.space || glues(prevText(tokens, i), t.text)) {
			b.WriteByte(' ')
		}
		b.WriteString(t.text)
	}
	return b.String()
}

func prevText(tokens []token, i int) string {
	for j := i - 1; j >= 0; j-- {
		if tokens[j].kind != kindNewline {
			return tokens[j].text
		}
	}
	return ""
}

// glues reports whether the last byte of a followed directly by b would not lex
// as two tokens.
func glues(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	x, y := a[len(a)-1], b[0]
	switch {
	case isIdentPart(x) && isIdentPart(y):
		return true
	case isIdentPart(x) && (y == '"' || y == '\''):
		return true
	case x == y && strings.IndexByte("+-<>&|=#", x) >= 0:
		return true
	case (x == '-' && y == '>') || (x == '/' && (y == '/' || y == '*')) || (y == '=' && strings.IndexByte("+-*/%&|^<>!=", x) >= 0):
		return true
	case x == '.' && isDigit(y), isDigit(x) && y == '.':
		return true
	}
	return false
}
