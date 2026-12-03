package preprocess

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// evaluate computes the value of a #if expression whose macros are expanded and
// whose "defined" and __has_include operators are resolved. An identifier that
// is left has the value 0. Arithmetic is on 64-bit signed integers.
func evaluate(tokens []token) (int64, error) {
	e := &evaluator{tokens: tokens}
	v, err := e.ternary()
	if err != nil {
		return 0, err
	}
	if e.pos != len(e.tokens) {
		return 0, fmt.Errorf("unexpected %q in expression", e.tokens[e.pos].text)
	}
	return v, nil
}

type evaluator struct {
	tokens []token
	pos    int
	depth  int
}

var errDivideByZero = errors.New("division by zero")

func (e *evaluator) peek() (token, bool) {
	if e.pos < len(e.tokens) {
		return e.tokens[e.pos], true
	}
	return token{}, false
}

func (e *evaluator) accept(text string) bool {
	if t, ok := e.peek(); ok && t.kind == kindPunct && t.text == text {
		e.pos++
		return true
	}
	return false
}

func (e *evaluator) ternary() (int64, error) {
	e.depth++
	defer func() { e.depth-- }()
	if e.depth > 200 {
		return 0, errors.New("expression nesting too deep")
	}
	condition, err := e.binary(0)
	if err != nil {
		return 0, err
	}
	if !e.accept("?") {
		return condition, nil
	}
	yes, err := e.ternary()
	if err != nil {
		return 0, err
	}
	if !e.accept(":") {
		return 0, errors.New("expected ':' in conditional expression")
	}
	no, err := e.ternary()
	if err != nil {
		return 0, err
	}
	if condition != 0 {
		return yes, nil
	}
	return no, nil
}

var precedence = map[string]int{
	"||": 1, "&&": 2, "|": 3, "^": 4, "&": 5, "==": 6, "!=": 6, "<": 7, ">": 7, "<=": 7, ">=": 7,
	"<<": 8, ">>": 8, "+": 9, "-": 9, "*": 10, "/": 10, "%": 10,
}

// binary parses operators of at least the given precedence, with the usual
// short-circuit: a division by zero on the unevaluated side of && or || is fine.
func (e *evaluator) binary(min int) (int64, error) {
	left, err := e.unary()
	if err != nil {
		return 0, err
	}
	for {
		t, ok := e.peek()
		if !ok || t.kind != kindPunct {
			return left, nil
		}
		prec, isOperator := precedence[t.text]
		if !isOperator || prec < min {
			return left, nil
		}
		e.pos++
		right, err := e.binary(prec + 1)
		if err != nil && !(errors.Is(err, errDivideByZero) && ((t.text == "&&" && left == 0) || (t.text == "||" && left != 0))) {
			return 0, err
		}
		switch t.text {
		case "||":
			left = boolean(left != 0 || right != 0)
		case "&&":
			left = boolean(left != 0 && right != 0)
		case "|":
			left |= right
		case "^":
			left ^= right
		case "&":
			left &= right
		case "==":
			left = boolean(left == right)
		case "!=":
			left = boolean(left != right)
		case "<":
			left = boolean(left < right)
		case ">":
			left = boolean(left > right)
		case "<=":
			left = boolean(left <= right)
		case ">=":
			left = boolean(left >= right)
		case "<<":
			left = shift(left, right, true)
		case ">>":
			left = shift(left, right, false)
		case "+":
			left += right
		case "-":
			left -= right
		case "*":
			left *= right
		case "/", "%":
			if right == 0 {
				return 0, errDivideByZero
			}
			if t.text == "/" {
				left /= right
			} else {
				left %= right
			}
		}
	}
}

func boolean(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func shift(value, by int64, left bool) int64 {
	if by < 0 {
		by, left = -by, !left
	}
	if by >= 64 {
		if left || value >= 0 {
			return 0
		}
		return -1
	}
	if left {
		return value << uint(by)
	}
	return value >> uint(by)
}

func (e *evaluator) unary() (int64, error) {
	t, ok := e.peek()
	if !ok {
		return 0, errors.New("unexpected end of expression")
	}
	e.pos++
	switch t.kind {
	case kindNumber:
		return parseNumber(t.text)
	case kindChar:
		return parseChar(t.text)
	case kindIdent:
		// true and false are keywords in C23; any other name is not a macro.
		if t.text == "true" {
			return 1, nil
		}
		return 0, nil
	case kindPunct:
		switch t.text {
		case "(":
			v, err := e.ternary()
			if err != nil {
				return 0, err
			}
			if !e.accept(")") {
				return 0, errors.New("missing ')' in expression")
			}
			return v, nil
		case "!":
			v, err := e.unary()
			return boolean(v == 0), err
		case "~":
			v, err := e.unary()
			return ^v, err
		case "-":
			v, err := e.unary()
			return -v, err
		case "+":
			return e.unary()
		}
	}
	return 0, fmt.Errorf("unexpected %q in expression", t.text)
}

// parseNumber reads an integer constant: decimal, octal, hex or binary, with
// any u and l suffixes. A floating constant is an error in #if.
func parseNumber(text string) (int64, error) {
	s := strings.ReplaceAll(strings.ToLower(text), "'", "")
	s = strings.TrimRight(s, "ul")
	if s == "" {
		return 0, fmt.Errorf("invalid number %q", text)
	}
	base := 10
	switch {
	case strings.HasPrefix(s, "0x"):
		base, s = 16, s[2:]
	case strings.HasPrefix(s, "0b"):
		base, s = 2, s[2:]
	case len(s) > 1 && s[0] == '0':
		base, s = 8, s[1:]
	}
	v, err := strconv.ParseUint(s, base, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", text)
	}
	return int64(v), nil
}

// parseChar evaluates a character constant such as 'a', '\n' or '\x41'.
func parseChar(text string) (int64, error) {
	i := strings.IndexByte(text, '\'')
	if i < 0 || len(text) < i+3 || text[len(text)-1] != '\'' {
		return 0, fmt.Errorf("invalid character constant %s", text)
	}
	body := text[i+1 : len(text)-1]
	var value int64
	for len(body) > 0 {
		var c int64
		if body[0] != '\\' {
			c = int64(body[0])
			body = body[1:]
		} else {
			if len(body) < 2 {
				return 0, fmt.Errorf("invalid character constant %s", text)
			}
			switch body[1] {
			case 'n':
				c, body = '\n', body[2:]
			case 't':
				c, body = '\t', body[2:]
			case 'r':
				c, body = '\r', body[2:]
			case 'a':
				c, body = 7, body[2:]
			case 'b':
				c, body = 8, body[2:]
			case 'f':
				c, body = 12, body[2:]
			case 'v':
				c, body = 11, body[2:]
			case 'x':
				j := 2
				for j < len(body) && strings.IndexByte("0123456789abcdefABCDEF", body[j]) >= 0 {
					j++
				}
				v, err := strconv.ParseUint(body[2:j], 16, 32)
				if err != nil {
					return 0, fmt.Errorf("invalid character constant %s", text)
				}
				c, body = int64(v), body[j:]
			case '0', '1', '2', '3', '4', '5', '6', '7':
				j := 1
				for j < len(body) && j < 4 && body[j] >= '0' && body[j] <= '7' {
					j++
				}
				v, _ := strconv.ParseUint(body[1:j], 8, 32)
				c, body = int64(v), body[j:]
			default:
				c, body = int64(body[1]), body[2:]
			}
		}
		value = value<<8 | c
	}
	return value, nil
}
