package preprocess

import "unicode/utf8"

type kind uint8

const (
	kindIdent kind = iota + 1
	kindNumber
	kindString
	kindChar
	kindPunct
	kindOther
	kindNewline
)

// token is a preprocessing token. start and end index the source text it was
// lexed from; tokens built by macro expansion have start == end == -1.
type token struct {
	kind  kind
	text  string
	start int
	end   int
	line  int32
	// space reports whether whitespace or a comment precedes the token.
	space bool
	// splice marks a newline token that does not end a logical line: one inside
	// a block comment or after a backslash.
	splice bool
	// noExpand paints an identifier that names a macro being expanded.
	noExpand bool
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

var punctuators3 = []string{"...", "<<=", ">>="}
var punctuators2 = []string{"->", "++", "--", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "##"}

// lex splits C source into preprocessing tokens. Comments and backslash-newlines
// are whitespace; the newlines inside them are returned as splice tokens so that
// line numbers stay exact. It never fails: bytes that start no token become
// kindOther tokens, and an unterminated literal runs to the end of its line.
func lex(src []byte) []token {
	tokens := make([]token, 0, len(src)/4+8)
	line := int32(1)
	space := false
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			tokens = append(tokens, token{kind: kindNewline, text: "\n", start: i, end: i + 1, line: line, space: space})
			line++
			i++
			space = false
		case c == '\r' || c == ' ' || c == '\t' || c == '\f' || c == '\v':
			i++
			space = true
		case c == '\\' && i+1 < len(src) && (src[i+1] == '\n' || (src[i+1] == '\r' && i+2 < len(src) && src[i+2] == '\n')):
			end := i + 2
			if src[i+1] == '\r' {
				end++
			}
			tokens = append(tokens, token{kind: kindNewline, text: "\n", start: i, end: end, line: line, splice: true})
			line++
			i = end
			space = true
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			// A line comment runs to the newline, which stays a real one unless a
			// backslash splices it onto the next line.
			i += 2
			for i < len(src) && src[i] != '\n' {
				if src[i] == '\\' && i+1 < len(src) && (src[i+1] == '\n' || (src[i+1] == '\r' && i+2 < len(src) && src[i+2] == '\n')) {
					end := i + 2
					if src[i+1] == '\r' {
						end++
					}
					tokens = append(tokens, token{kind: kindNewline, text: "\n", start: i, end: end, line: line, splice: true})
					line++
					i = end
					continue
				}
				i++
			}
			space = true
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i < len(src) && !(src[i] == '*' && i+1 < len(src) && src[i+1] == '/') {
				if src[i] == '\n' {
					tokens = append(tokens, token{kind: kindNewline, text: "\n", start: i, end: i + 1, line: line, splice: true})
					line++
				}
				i++
			}
			if i < len(src) {
				i += 2
			}
			space = true
		case isIdentStart(c):
			start := i
			i++
			for i < len(src) && isIdentPart(src[i]) {
				i++
			}
			text := string(src[start:i])
			if i < len(src) && (src[i] == '"' || src[i] == '\'') && (text == "L" || text == "u" || text == "U" || text == "u8") {
				i = scanQuoted(src, i)
				kindOfLiteral := kindString
				if src[start+len(text)] == '\'' {
					kindOfLiteral = kindChar
				}
				tokens = append(tokens, token{kind: kindOfLiteral, text: string(src[start:i]), start: start, end: i, line: line, space: space})
			} else {
				tokens = append(tokens, token{kind: kindIdent, text: text, start: start, end: i, line: line, space: space})
			}
			space = false
		case isDigit(c) || (c == '.' && i+1 < len(src) && isDigit(src[i+1])):
			start := i
			i++
			for i < len(src) {
				d := src[i]
				if (d == '+' || d == '-') && (src[i-1] == 'e' || src[i-1] == 'E' || src[i-1] == 'p' || src[i-1] == 'P') {
					i++
				} else if isIdentPart(d) || d == '.' || d == '\'' && i+1 < len(src) && isIdentPart(src[i+1]) {
					i++
				} else {
					break
				}
			}
			tokens = append(tokens, token{kind: kindNumber, text: string(src[start:i]), start: start, end: i, line: line, space: space})
			space = false
		case c == '"' || c == '\'':
			start := i
			i = scanQuoted(src, i)
			k := kindString
			if c == '\'' {
				k = kindChar
			}
			tokens = append(tokens, token{kind: k, text: string(src[start:i]), start: start, end: i, line: line, space: space})
			space = false
		default:
			start := i
			length := 1
			matched := false
			for _, p := range punctuators3 {
				if hasPrefix(src[i:], p) {
					length, matched = 3, true
					break
				}
			}
			if !matched {
				for _, p := range punctuators2 {
					if hasPrefix(src[i:], p) {
						length, matched = 2, true
						break
					}
				}
			}
			k := kindPunct
			if !matched {
				if c >= 0x80 {
					_, size := utf8.DecodeRune(src[i:])
					length = size
					k = kindOther
				} else if !isPunctByte(c) {
					k = kindOther
				}
			}
			i += length
			tokens = append(tokens, token{kind: k, text: string(src[start:i]), start: start, end: i, line: line, space: space})
			space = false
		}
	}
	return tokens
}

func hasPrefix(src []byte, prefix string) bool {
	if len(src) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if src[i] != prefix[i] {
			return false
		}
	}
	return true
}

func isPunctByte(c byte) bool {
	switch c {
	case '!', '#', '%', '&', '(', ')', '*', '+', ',', '-', '.', '/', ':', ';', '<', '=', '>', '?', '[', ']', '^', '{', '|', '}', '~':
		return true
	}
	return false
}

// scanQuoted returns the index after the string or character literal that opens
// at src[i]. An unterminated literal ends at the newline.
func scanQuoted(src []byte, i int) int {
	quote := src[i]
	i++
	for i < len(src) && src[i] != '\n' {
		switch src[i] {
		case '\\':
			if i+1 < len(src) && src[i+1] != '\n' {
				i++
			}
		case quote:
			return i + 1
		}
		i++
	}
	return i
}
