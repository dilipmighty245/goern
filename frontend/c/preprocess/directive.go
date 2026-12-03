package preprocess

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// directive handles one preprocessing directive. tokens follow the "#".
func (s *state) directive(tokens []token, line int, frames *[]condFrame, active func() bool) error {
	if len(tokens) == 0 {
		return nil // the null directive
	}
	if tokens[0].kind != kindIdent {
		if active() {
			s.diagnose(line, "invalid preprocessing directive")
		}
		return nil
	}
	name, args := tokens[0].text, tokens[1:]
	switch name {
	case "if", "ifdef", "ifndef":
		parent := active()
		condition := false
		if parent {
			var err error
			condition, err = s.condition(name, args, line)
			if err != nil {
				return err
			}
		}
		*frames = append(*frames, condFrame{parentActive: parent, active: condition, taken: parent && condition, line: line})
	case "elif", "elifdef", "elifndef":
		top := s.top(frames, line, name)
		if top == nil {
			return nil
		}
		if top.seenElse {
			s.diagnose(line, "#%s after #else", name)
		}
		top.active = false
		if top.parentActive && !top.taken {
			condition, err := s.condition(name, args, line)
			if err != nil {
				return err
			}
			top.active, top.taken = condition, condition
		}
	case "else":
		top := s.top(frames, line, name)
		if top == nil {
			return nil
		}
		if top.seenElse {
			s.diagnose(line, "#else after #else")
		}
		top.seenElse = true
		top.active = top.parentActive && !top.taken
		top.taken = true
	case "endif":
		if s.top(frames, line, name) != nil {
			*frames = (*frames)[:len(*frames)-1]
		}
	default:
		if !active() {
			return nil
		}
		return s.activeDirective(name, args, line)
	}
	return nil
}

func (s *state) top(frames *[]condFrame, line int, name string) *condFrame {
	if len(*frames) == 0 {
		s.diagnose(line, "#%s without #if", name)
		return nil
	}
	return &(*frames)[len(*frames)-1]
}

// condition evaluates the controlling expression of an #if family directive.
// A malformed expression counts as false and is reported.
func (s *state) condition(name string, args []token, line int) (bool, error) {
	switch name {
	case "ifdef", "elifdef":
		return len(args) > 0 && args[0].kind == kindIdent && s.isDefined(args[0].text), nil
	case "ifndef", "elifndef":
		return len(args) > 0 && args[0].kind == kindIdent && !s.isDefined(args[0].text), nil
	}
	// "defined X" and the probes are resolved before macros are expanded, and again
	// afterwards: a macro whose replacement contains "defined" is common, and GCC
	// resolves it too.
	x := newExpander(s, s.resolveOperators(args, line))
	x.inCondition = true
	var expanded []token
	for {
		t, ok, err := x.next()
		if err != nil {
			return false, err
		}
		if !ok {
			break
		}
		expanded = append(expanded, t)
	}
	expanded = s.resolveOperators(expanded, line)
	value, err := evaluate(expanded)
	if err != nil {
		s.diagnose(line, "#%s: %v", name, err)
		return false, nil
	}
	return value != 0, nil
}

// compilerProbes are the function-like operators of GCC and Clang that ask about
// the compiler. None is known here, so each answers "no"; __is_identifier is true
// of any name that is not a keyword the probe knows.
var compilerProbes = map[string]string{
	"__has_attribute": "0", "__has_cpp_attribute": "0", "__has_c_attribute": "0", "__has_declspec_attribute": "0",
	"__has_builtin": "0", "__has_feature": "0", "__has_extension": "0", "__has_warning": "0", "__is_identifier": "1",
	"__building_module": "0",
}

func (s *state) isSpecial(name string) bool {
	if name == "__has_include" || name == "__has_include_next" {
		return true
	}
	_, probe := compilerProbes[name]
	return probe
}

// isDefined is the meaning of "defined X": a macro, or one of the operators the
// preprocessor answers itself.
func (s *state) isDefined(name string) bool {
	if s.macros[name] != nil {
		return true
	}
	if name == "__has_include" || name == "__has_include_next" {
		return true
	}
	_, probe := compilerProbes[name]
	return probe
}

// resolveOperators replaces "defined X", "defined(X)", __has_include and the
// compiler probes by their values.
func (s *state) resolveOperators(args []token, line int) []token {
	var resolved []token
	number := func(value string, at token) token {
		return token{kind: kindNumber, text: value, start: -1, end: -1, line: at.line}
	}
	balanced := func(from int) int {
		depth := 0
		for j := from; j < len(args); j++ {
			if args[j].text == "(" {
				depth++
			} else if args[j].text == ")" {
				depth--
				if depth == 0 {
					return j
				}
			}
		}
		return len(args)
	}
	for i := 0; i < len(args); i++ {
		t := args[i]
		if t.kind != kindIdent {
			resolved = append(resolved, t)
			continue
		}
		switch {
		case t.text == "defined":
			j := i + 1
			parens := j < len(args) && args[j].kind == kindPunct && args[j].text == "("
			if parens {
				j++
			}
			if j < len(args) && args[j].kind == kindIdent {
				value := "0"
				if s.isDefined(args[j].text) {
					value = "1"
				}
				resolved = append(resolved, number(value, t))
				if parens && j+1 < len(args) && args[j+1].text == ")" {
					j++
				}
				i = j
				continue
			}
		case (t.text == "__has_include" || t.text == "__has_include_next") && i+1 < len(args) && args[i+1].text == "(":
			end := balanced(i + 1)
			value := "0"
			if inner := args[i+2 : min(end, len(args))]; len(inner) > 0 {
				if path, _, found := s.findInclude(inner, line, false); found && path != "" {
					value = "1"
				}
			}
			resolved = append(resolved, number(value, t))
			i = end
			continue
		case compilerProbes[t.text] != "" && i+1 < len(args) && args[i+1].text == "(":
			end := balanced(i + 1)
			resolved = append(resolved, number(compilerProbes[t.text], t))
			i = end
			continue
		}
		resolved = append(resolved, t)
	}
	return resolved
}

func (s *state) activeDirective(name string, args []token, line int) error {
	switch name {
	case "define":
		m, ok := parseDefine(args)
		if !ok {
			s.diagnose(line, "malformed #define")
			return nil
		}
		if m.name == "defined" || s.isSpecial(m.name) {
			// The preprocessor answers these itself; a header that defines a
			// fallback for an older compiler must not replace them.
			return nil
		}
		s.macros[m.name] = m
	case "undef":
		if len(args) > 0 && args[0].kind == kindIdent {
			delete(s.macros, args[0].text)
		}
	case "include", "import":
		return s.include(args, line, false)
	case "include_next":
		return s.include(args, line, true)
	case "pragma":
		if len(args) > 0 && args[0].text == "once" {
			s.once[s.file.path] = true
		}
	case "error", "warning", "line", "ident", "sccs", "assert", "unassert":
	default:
		s.diagnose(line, "unknown directive #%s", name)
	}
	return nil
}

// include reads the named header for the macros it defines.
func (s *state) include(args []token, line int, next bool) error {
	path, display, found := s.findInclude(args, line, next)
	if !found || path == "" {
		return nil
	}
	index := s.found
	if s.once[path] {
		return nil
	}
	data, err := s.p.readFile(path)
	if err != nil {
		s.diagnose(line, "cannot read %s: %v", display, err)
		return nil
	}
	s.includeSize += int64(len(data))
	if s.includeSize > s.config.MaxIncludeBytes {
		return fmt.Errorf("%w: more than %d bytes of included files", ErrLimit, s.config.MaxIncludeBytes)
	}
	for _, open := range s.stack {
		if open == path {
			s.diagnose(line, "recursive include of %s", display)
			return nil
		}
	}
	if !s.seen[path] {
		s.seen[path] = true
		s.result.Includes = append(s.result.Includes, path)
	}
	s.stack = append(s.stack, path)
	_, err = s.processFile(path, display, data, s.file.level+1, false, 0, index)
	s.stack = s.stack[:len(s.stack)-1]
	return err
}

// findInclude resolves an include operand. found is false when the operand is
// malformed; path is empty when the header does not exist.
func (s *state) findInclude(args []token, line int, next bool) (path, display string, found bool) {
	if len(args) == 0 {
		s.diagnose(line, "#include expects a file name")
		return "", "", false
	}
	var name string
	var quoted bool
	switch {
	case args[0].kind == kindString:
		text := args[0].text
		if len(text) < 2 || text[0] != '"' {
			s.diagnose(line, "#include expects a file name")
			return "", "", false
		}
		name, quoted = text[1:len(text)-1], true
	case args[0].kind == kindPunct && args[0].text == "<":
		var b strings.Builder
		closed := false
		for _, t := range args[1:] {
			if t.kind == kindPunct && t.text == ">" {
				closed = true
				break
			}
			if t.space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(t.text)
		}
		if !closed {
			s.diagnose(line, "#include expects a file name")
			return "", "", false
		}
		name = b.String()
	default:
		// A macro that expands to one of the two forms.
		x := newExpander(s, args)
		var expanded []token
		for {
			t, ok, err := x.next()
			if err != nil || !ok {
				break
			}
			expanded = append(expanded, t)
		}
		if len(expanded) == 0 || (expanded[0].kind != kindString && !(expanded[0].kind == kindPunct && expanded[0].text == "<")) {
			s.diagnose(line, "#include expects a file name")
			return "", "", false
		}
		return s.findInclude(expanded, line, next)
	}
	if name == "" {
		s.diagnose(line, "#include expects a file name")
		return "", "", false
	}
	if resolved := s.resolve(name, quoted, next); resolved != "" {
		return resolved, name, true
	}
	s.result.Unresolved = appendUnique(s.result.Unresolved, name)
	return "", name, true
}

func appendUnique(list []string, value string) []string {
	for _, v := range list {
		if v == value {
			return list
		}
	}
	return append(list, value)
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// resolve finds a header: an absolute path, the including file's directory
// (quoted includes), the quote, include and system directories, then a unique
// header of that name or path suffix inside the project. With next (an
// #include_next) the search continues after the directory where the current
// header was found.
func (s *state) resolve(name string, quoted, next bool) string {
	if filepath.IsAbs(name) {
		if isRegular(name) {
			return filepath.Clean(name)
		}
		return ""
	}
	searched := make([]string, 0, len(s.dirs)+len(s.system))
	searched = append(searched, s.dirs...)
	searched = append(searched, s.system...)
	start := 0
	if next && s.file.found >= 0 {
		start = s.file.found + 1
	} else {
		var before []string
		if quoted {
			before = append(before, s.file.dir)
			before = append(before, s.quotes...)
		}
		for _, dir := range before {
			if path := filepath.Join(dir, name); isRegular(path) {
				s.found = -1
				return path
			}
		}
	}
	for i := start; i < len(searched); i++ {
		if path := filepath.Join(searched[i], name); isRegular(path) {
			s.found = i
			return path
		}
	}
	if next {
		return ""
	}
	s.found = -1
	return s.p.findInProject(name)
}

// findInProject looks for a header by name inside the project, as c2cpg's
// HeaderFileFinder does when an include does not resolve: the candidate whose
// path ends with the include path wins; ties break by the shortest, then
// alphabetically smallest, path.
func (p *Preprocessor) findInProject(name string) string {
	if p.config.Root == "" {
		return ""
	}
	p.indexOnce.Do(func() {
		p.index = make(map[string][]string)
		count := 0
		_ = filepath.WalkDir(p.config.Root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				switch entry.Name() {
				case ".git", ".hg", ".svn", "node_modules":
					return filepath.SkipDir
				}
				return nil
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".h", ".hh", ".hpp", ".hxx", ".inc":
				count++
				if count > 1_000_000 {
					return filepath.SkipAll
				}
				p.index[entry.Name()] = append(p.index[entry.Name()], path)
			}
			return nil
		})
		for _, paths := range p.index {
			sort.Strings(paths)
		}
	})
	clean := filepath.ToSlash(filepath.Clean(name))
	best := ""
	for _, path := range p.index[filepath.Base(clean)] {
		slash := filepath.ToSlash(path)
		if slash != clean && !strings.HasSuffix(slash, "/"+clean) {
			continue
		}
		if best == "" || len(path) < len(best) {
			best = path
		}
	}
	return best
}
