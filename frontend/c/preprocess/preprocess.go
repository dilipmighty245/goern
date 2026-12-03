package preprocess

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Define is a macro given on the command line or by a compilation database:
// Name may carry a parameter list ("MAX(a,b)"); Value is the replacement.
type Define struct{ Name, Value string }

// Config is the policy of a Preprocessor.
type Config struct {
	// Root is the project directory: relative include directories are relative to
	// it, and a header that no include path resolves is looked up by name below it.
	Root string
	// IncludeDirs, QuoteDirs and SystemDirs are searched in the order: the
	// including file's directory (quoted includes only), QuoteDirs, IncludeDirs,
	// SystemDirs, then the project.
	IncludeDirs []string
	QuoteDirs   []string
	SystemDirs  []string
	// Defines and Undefs apply after the built-in macros, in this order.
	Defines []Define
	Undefs  []string
	// KeepInactive keeps the text of inactive conditional branches (blanking only
	// the directives), as CDT does when no defines or compilation database are
	// given. Macros and includes of inactive branches never take effect.
	KeepInactive bool

	// Limits; zero selects the default.
	MaxIncludeDepth int   // 200
	MaxIncludeBytes int64 // 256 MiB of header text per translation unit
	MaxExpansions   int   // 8 million macro invocations per translation unit
	MaxTokens       int   // 64 million tokens read by expansion per translation unit
	MaxOutputBytes  int   // 32 times the source plus 1 MiB, at most 128 MiB
	MaxFileBytes    int64 // 64 MiB per included file
}

// FileFlags are the per-file additions of a compilation database.
type FileFlags struct {
	IncludeDirs []string
	QuoteDirs   []string
	SystemDirs  []string
	Defines     []Define
	Undefs      []string
}

// Diagnostic describes something the preprocessor tolerated: an include it
// could not find, an unbalanced conditional, a malformed directive.
type Diagnostic struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

// Result is the outcome of preprocessing one file.
type Result struct {
	// Text is the rewritten source, byte-for-byte aligned with the original
	// except after a macro expansion on the same line.
	Text []byte
	// Includes lists the headers read, each once, in order of first inclusion.
	Includes []string
	// Unresolved lists include names that no include path or project file matched.
	Unresolved  []string
	Expansions  int
	Diagnostics []Diagnostic
}

// Stats totals what a Preprocessor has done.
type Stats struct {
	Files               int `json:"files"`
	MacroExpansions     int `json:"macro_expansions"`
	IncludesResolved    int `json:"includes_resolved"`
	IncludesUnresolved  int `json:"includes_unresolved"`
	Diagnostics         int `json:"diagnostics"`
	LimitFailures       int `json:"limit_failures"`
	FilesWithExpansions int `json:"files_with_expansions"`
}

// Preprocessor preprocesses C files under a fixed Config. It is safe for
// concurrent use.
type Preprocessor struct {
	config Config

	indexOnce sync.Once
	index     map[string][]string

	cacheMu    sync.Mutex
	cache      map[string][]byte
	cacheBytes int64

	files, expansions, resolved, unresolved, diagnostics, limits, expanded atomic.Int64
}

const cacheLimit = 64 << 20

// New returns a Preprocessor. Relative directories in config are resolved
// against config.Root.
func New(config Config) *Preprocessor {
	if config.MaxIncludeDepth == 0 {
		config.MaxIncludeDepth = 200
	}
	if config.MaxIncludeBytes == 0 {
		config.MaxIncludeBytes = 256 << 20
	}
	if config.MaxExpansions == 0 {
		config.MaxExpansions = 8_000_000
	}
	if config.MaxTokens == 0 {
		config.MaxTokens = 64_000_000
	}
	if config.MaxFileBytes == 0 {
		config.MaxFileBytes = 64 << 20
	}
	p := &Preprocessor{config: config, cache: make(map[string][]byte)}
	p.config.IncludeDirs = p.absolute(config.IncludeDirs)
	p.config.QuoteDirs = p.absolute(config.QuoteDirs)
	p.config.SystemDirs = p.absolute(config.SystemDirs)
	return p
}

func (p *Preprocessor) absolute(dirs []string) []string {
	result := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(p.config.Root, dir)
		}
		result = append(result, filepath.Clean(dir))
	}
	return result
}

// Stats reports totals over every file processed so far.
func (p *Preprocessor) Stats() Stats {
	return Stats{
		Files: int(p.files.Load()), MacroExpansions: int(p.expansions.Load()), IncludesResolved: int(p.resolved.Load()),
		IncludesUnresolved: int(p.unresolved.Load()), Diagnostics: int(p.diagnostics.Load()),
		LimitFailures: int(p.limits.Load()), FilesWithExpansions: int(p.expanded.Load()),
	}
}

type fileInfo struct {
	path    string
	display string
	dir     string
	level   int
	// found is the index in the include search list of the directory the file
	// was found in, or -1; #include_next continues after it.
	found int
}

// state is the preprocessing of one translation unit.
type state struct {
	p       *Preprocessor
	ctx     context.Context
	config  Config
	macros  map[string]*macro
	file    *fileInfo
	counter int
	// found is where the last resolved include was found, see fileInfo.found.
	found int

	keep         bool
	dirs, quotes []string
	system       []string

	expansions  int
	tokens      int
	includeSize int64
	once        map[string]bool
	stack       []string
	seen        map[string]bool
	result      Result
}

func (s *state) charge() error {
	s.expansions++
	if s.expansions > s.config.MaxExpansions {
		return fmt.Errorf("%w: more than %d macro expansions", ErrLimit, s.config.MaxExpansions)
	}
	return nil
}

func (s *state) chargeTokens(n int) error {
	s.tokens += n
	if s.tokens > s.config.MaxTokens {
		return fmt.Errorf("%w: more than %d tokens read by macro expansion", ErrLimit, s.config.MaxTokens)
	}
	return nil
}

func (s *state) diagnose(line int, format string, args ...any) {
	s.result.Diagnostics = append(s.result.Diagnostics, Diagnostic{File: s.file.display, Line: line, Message: fmt.Sprintf(format, args...)})
}

// Process preprocesses src, the contents of the file at path. display is the
// name that __FILE__ and diagnostics use. flags may be nil.
func (p *Preprocessor) Process(ctx context.Context, path, display string, src []byte, flags *FileFlags) (Result, error) {
	s := &state{
		p: p, ctx: ctx, config: p.config, macros: make(map[string]*macro, 256),
		keep: p.config.KeepInactive, dirs: p.config.IncludeDirs, quotes: p.config.QuoteDirs, system: p.config.SystemDirs,
		once: make(map[string]bool), seen: make(map[string]bool),
	}
	s.defineBuiltins()
	defines, undefs := p.config.Defines, p.config.Undefs
	if flags != nil {
		s.dirs = append(append([]string(nil), p.absolute(flags.IncludeDirs)...), s.dirs...)
		s.quotes = append(append([]string(nil), p.absolute(flags.QuoteDirs)...), s.quotes...)
		s.system = append(append([]string(nil), p.absolute(flags.SystemDirs)...), s.system...)
		defines = append(append([]Define(nil), defines...), flags.Defines...)
		undefs = append(append([]string(nil), undefs...), flags.Undefs...)
	}
	for _, define := range defines {
		s.define(define)
	}
	for _, name := range undefs {
		delete(s.macros, name)
	}
	limit := len(src)*32 + 1<<20
	if limit > 128<<20 {
		limit = 128 << 20
	}
	if s.config.MaxOutputBytes > 0 {
		limit = s.config.MaxOutputBytes
	}
	s.stack = []string{path}
	out, err := s.processFile(path, display, src, 0, true, limit, -1)
	p.files.Add(1)
	if err != nil {
		if strings.Contains(err.Error(), ErrLimit.Error()) {
			p.limits.Add(1)
		}
		return Result{}, err
	}
	s.result.Text = out
	s.result.Expansions = s.expansions
	p.expansions.Add(int64(s.expansions))
	if s.expansions > 0 {
		p.expanded.Add(1)
	}
	p.resolved.Add(int64(len(s.result.Includes)))
	p.unresolved.Add(int64(len(s.result.Unresolved)))
	p.diagnostics.Add(int64(len(s.result.Diagnostics)))
	return s.result, nil
}

type condFrame struct {
	parentActive bool
	active       bool
	taken        bool
	seenElse     bool
	line         int
}

func (f condFrame) all() bool { return f.parentActive && f.active }

// processFile preprocesses one file. With emit false (an included file) only the
// directives matter, and no text is produced.
func (s *state) processFile(path, display string, src []byte, level int, emit bool, limit int, found int) ([]byte, error) {
	if level > s.config.MaxIncludeDepth {
		return nil, fmt.Errorf("%w: includes nested deeper than %d", ErrLimit, s.config.MaxIncludeDepth)
	}
	clean := stripComments(src)
	tokens := lex(clean)
	saved := s.file
	s.file = &fileInfo{path: path, display: display, dir: filepath.Dir(path), level: level, found: found}
	defer func() { s.file = saved }()

	var out []byte
	if emit {
		out = make([]byte, 0, len(clean))
	}
	copied := 0
	var frames []condFrame
	active := func() bool { return len(frames) == 0 || frames[len(frames)-1].all() }
	atLineStart := true
	segment := 0
	flush := func(end int) error {
		if segment >= end {
			return nil
		}
		if emit {
			var err error
			out, copied, err = s.segment(out, clean, copied, tokens[segment:end], active(), limit)
			return err
		}
		return nil
	}
	for i := 0; i < len(tokens); {
		if i&1023 == 0 {
			if err := s.ctx.Err(); err != nil {
				return nil, err
			}
		}
		t := tokens[i]
		if atLineStart && t.kind == kindPunct && t.text == "#" {
			if err := flush(i); err != nil {
				return nil, err
			}
			j := i + 1
			for j < len(tokens) && !(tokens[j].kind == kindNewline && !tokens[j].splice) {
				j++
			}
			directive := make([]token, 0, j-i-1)
			for _, d := range tokens[i+1 : j] {
				if d.kind != kindNewline {
					directive = append(directive, d)
				}
			}
			end := len(clean)
			if j < len(tokens) {
				end = tokens[j].end
			}
			if err := s.directive(directive, int(t.line), &frames, active); err != nil {
				return nil, err
			}
			if emit {
				// The directive's bytes become blanks; its line breaks stay.
				gap := clean[copied:t.start]
				out = append(out, gap...)
				out = appendBlank(out, clean[t.start:end])
				copied = end
			}
			i = j + 1
			segment = i
			atLineStart = true
			continue
		}
		switch {
		case t.kind == kindNewline && !t.splice:
			atLineStart = true
		case t.kind == kindNewline:
		default:
			atLineStart = false
		}
		i++
	}
	if err := flush(len(tokens)); err != nil {
		return nil, err
	}
	if len(frames) > 0 {
		s.diagnose(frames[len(frames)-1].line, "unterminated conditional directive")
	}
	if emit {
		out = append(out, clean[copied:]...)
	}
	return out, nil
}

// appendBlank appends b with every byte but a newline replaced by a space.
func appendBlank(out, b []byte) []byte {
	for _, c := range b {
		if c == '\n' || c == '\r' {
			out = append(out, c)
		} else {
			out = append(out, ' ')
		}
	}
	return out
}

// segment appends the text of a run of non-directive tokens: expanded when its
// region is active (or inactive text is kept), blank otherwise.
func (s *state) segment(out, clean []byte, copied int, tokens []token, active bool, limit int) ([]byte, int, error) {
	first := tokens[0].start
	last := tokens[len(tokens)-1].end
	if !active && !s.keep {
		out = append(out, clean[copied:first]...)
		out = appendBlank(out, clean[first:last])
		return out, last, nil
	}
	x := newExpander(s, tokens)
	afterExpansion := false
	for {
		unit, ok, err := x.nextUnit()
		if err != nil {
			return nil, copied, err
		}
		if !ok {
			break
		}
		out = append(out, clean[copied:unit.start]...)
		if unit.passthrough {
			out = append(out, clean[unit.start:unit.end]...)
			afterExpansion = false
		} else {
			text := render(unit.tokens)
			if len(out) > 0 && (copied == unit.start || afterExpansion) && glues(string(out[len(out)-1:]), text) {
				out = append(out, ' ')
			}
			out = append(out, text...)
			// The line breaks of a multi-line invocation, then blanks up to the
			// column where it ended, so what follows stays where it was.
			if unit.owed > 0 {
				for i := 0; i < unit.owed; i++ {
					out = append(out, '\n')
				}
				region := clean[unit.start:unit.end]
				tail := len(region) - bytes.LastIndexByte(region, '\n') - 1
				for i := 0; i < tail; i++ {
					out = append(out, ' ')
				}
			}
			afterExpansion = true
		}
		copied = unit.end
		if len(out) > limit {
			return nil, copied, fmt.Errorf("%w: output larger than %d bytes", ErrLimit, limit)
		}
	}
	return out, copied, nil
}

type unit struct {
	tokens      []token
	passthrough bool
	start, end  int
	owed        int
}

// nextUnit returns the next piece of the segment: one source token to copy as
// written, or the complete expansion of an outermost macro invocation.
func (x *expander) nextUnit() (unit, bool, error) {
	t, ok := x.read()
	if !ok {
		return unit{}, false, nil
	}
	pass := unit{tokens: []token{t}, passthrough: true, start: t.start, end: t.end}
	if t.kind != kindIdent || t.noExpand || t.start < 0 {
		return pass, true, nil
	}
	m := x.state.macros[t.text]
	if m == nil || x.disabled[t.text] > 0 {
		return pass, true, nil
	}
	x.owed = 0
	x.lastEnd = t.end
	expanded, err := x.invoke(t, m)
	if err != nil {
		return unit{}, false, err
	}
	if !expanded {
		return pass, true, nil
	}
	var produced []token
	for !x.drained() {
		u, ok, err := x.next()
		if err != nil {
			return unit{}, false, err
		}
		if !ok {
			break
		}
		produced = append(produced, u)
	}
	end := x.lastEnd
	if end < t.end {
		end = t.end
	}
	return unit{tokens: produced, start: t.start, end: end, owed: x.owed}, true, nil
}

// drained pops exhausted replacement frames and reports whether none is left.
func (x *expander) drained() bool {
	for len(x.stack) > 0 {
		top := &x.stack[len(x.stack)-1]
		if top.pos < len(top.tokens) {
			return false
		}
		x.disabled[top.name]--
		x.stack = x.stack[:len(x.stack)-1]
	}
	return true
}

// stripComments replaces every comment by blanks of the same length, keeping
// newlines. It is aware of string and character literals and of line splices.
func stripComments(src []byte) []byte {
	out := make([]byte, len(src))
	copy(out, src)
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '"' || c == '\'':
			i = scanQuoted(src, i)
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				if src[i] == '\\' && i+1 < len(src) && (src[i+1] == '\n' || (src[i+1] == '\r' && i+2 < len(src) && src[i+2] == '\n')) {
					out[i] = ' '
					i++
					if src[i] == '\r' {
						out[i] = ' '
						i++
					}
					i++ // the newline stays
					continue
				}
				out[i] = ' '
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < len(src) && !(src[i] == '*' && i+1 < len(src) && src[i+1] == '/') {
				if src[i] != '\n' && src[i] != '\r' {
					out[i] = ' '
				}
				i++
			}
			if i < len(src) {
				out[i], out[i+1] = ' ', ' '
				i += 2
			}
		default:
			i++
		}
	}
	return out
}

func (s *state) defineBuiltins() {
	for name, kind := range map[string]builtinKind{"__LINE__": builtinLine, "__FILE__": builtinFile, "__COUNTER__": builtinCounter, "__INCLUDE_LEVEL__": builtinIncludeLevel} {
		s.macros[name] = &macro{name: name, builtin: kind}
	}
	for _, d := range defaultDefines {
		s.define(d)
	}
}

// define adds a macro from a command-line style definition.
func (s *state) define(d Define) {
	text := d.Name + " " + d.Value
	var tokens []token
	for _, t := range lex([]byte(text)) {
		if t.kind != kindNewline {
			tokens = append(tokens, t)
		}
	}
	if m, ok := parseDefine(tokens); ok {
		s.macros[m.name] = m
	}
}

// readFile reads an include file, which must be a regular file of bounded size.
func (p *Preprocessor) readFile(path string) ([]byte, error) {
	p.cacheMu.Lock()
	data, ok := p.cache[path]
	p.cacheMu.Unlock()
	if ok {
		return data, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("preprocess: %s is not a regular file", path)
	}
	if info.Size() > p.config.MaxFileBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrLimit, path, p.config.MaxFileBytes)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p.cacheMu.Lock()
	if p.cacheBytes+int64(len(data)) <= cacheLimit {
		p.cache[path] = data
		p.cacheBytes += int64(len(data))
	}
	p.cacheMu.Unlock()
	return data, nil
}
