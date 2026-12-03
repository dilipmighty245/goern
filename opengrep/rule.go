// Package opengrep runs a subset of OpenGrep (Semgrep) taint rules against a code property graph.
//
// A rule is read from YAML, its source and sink patterns are translated into node selectors, and the
// bounded flow query of query/taint decides which sink calls a source reaches. The result has the shape of
// `opengrep scan --json`. Only the pattern forms listed in docs/opengrep.md are translated; any other key
// or pattern is rejected with its name instead of being ignored, because an ignored sanitizer or
// restriction would change what the rule means.
package opengrep

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
	"goern/cpg/schema"
)

const (
	maxRuleBytes   = 1 << 20
	maxRules       = 256
	maxPatternSize = 4096
)

// File is the top level of a rule file.
type File struct {
	Rules []Rule `yaml:"rules"`
}

// Rule is one taint rule.
type Rule struct {
	ID             string         `yaml:"id"`
	Mode           string         `yaml:"mode"`
	Languages      []string       `yaml:"languages"`
	Severity       string         `yaml:"severity"`
	Message        string         `yaml:"message"`
	Metadata       map[string]any `yaml:"metadata"`
	PatternSources []Pattern      `yaml:"pattern-sources"`
	PatternSinks   []Pattern      `yaml:"pattern-sinks"`
}

// Pattern is one node of a pattern tree: a pattern string, an alternative, a conjunction or a modifier.
type Pattern struct {
	Pattern          string       `yaml:"pattern"`
	Either           []Pattern    `yaml:"pattern-either"`
	Patterns         []Pattern    `yaml:"patterns"`
	Focus            string       `yaml:"focus-metavariable"`
	MetavariableType *MetavarType `yaml:"metavariable-type"`
}

// MetavarType is the metavariable-type modifier.
type MetavarType struct {
	Metavariable string `yaml:"metavariable"`
	Type         string `yaml:"type"`
}

// Selector is a translated source or sink pattern: the nodes it stands for.
type Selector struct {
	// Kind is schema.Call or schema.MethodParameterIn.
	Kind schema.NodeKind
	// Name is the called method name (Call) or empty.
	Name string
	// FullName is matched against METHOD_FULL_NAME of a call, as a whole.
	FullName *regexp.Regexp
	// Code is matched against the CODE of a call.
	Code *regexp.Regexp
	// Method restricts a parameter to the method of this name; empty means any method.
	Method string
	// Variable is the metavariable naming the parameter in a method pattern.
	Variable string
	// Annotations are the annotations a parameter must carry, all of them.
	Annotations []AnnotationMatch
	// Pattern is the pattern text the selector came from.
	Pattern string
}

// AnnotationMatch is one annotation a source parameter must carry.
type AnnotationMatch struct {
	// Name is the simple or qualified name; empty stands for any annotation (`@$ANNOTATION`).
	Name string
	// Parens is -1 for an annotation written without arguments in the pattern (`@A`), +1 for one with
	// (`@A(...)`) and 0 when the pattern is silent.
	Parens int
}

// Compiled is a rule with its patterns translated.
type Compiled struct {
	Rule    Rule
	Sources []Selector
	Sinks   []Selector
	// Language is the language of the CPG the rule was compiled for.
	Language string
}

// LoadFile reads and compiles every rule of a YAML file for a language.
func LoadFile(path, language string) ([]Compiled, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRuleBytes {
		return nil, fmt.Errorf("opengrep: rule file %s is not a regular file of at most %d bytes", path, maxRuleBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxRuleBytes+1))
	if err != nil {
		return nil, err
	}
	compiled, err := Parse(data, language)
	if err != nil {
		return nil, fmt.Errorf("opengrep: %s: %w", path, err)
	}
	return compiled, nil
}

// Parse decodes rule YAML and compiles the rules that apply to language. A rule that does not list the
// language is skipped; a file in which no rule applies is an error.
func Parse(data []byte, language string) ([]Compiled, error) {
	var file File
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("unsupported or malformed rule file: %w", err)
	}
	if len(file.Rules) == 0 {
		return nil, fmt.Errorf("no rules")
	}
	if len(file.Rules) > maxRules {
		return nil, fmt.Errorf("more than %d rules", maxRules)
	}
	var compiled []Compiled
	seen := map[string]bool{}
	for _, rule := range file.Rules {
		if rule.ID == "" {
			return nil, fmt.Errorf("a rule has no id")
		}
		if seen[rule.ID] {
			return nil, fmt.Errorf("rule id %q is used twice", rule.ID)
		}
		seen[rule.ID] = true
		if !listsLanguage(rule.Languages, language) {
			continue
		}
		one, err := Compile(rule, language)
		if err != nil {
			return nil, fmt.Errorf("rule %s: %w", rule.ID, err)
		}
		compiled = append(compiled, one)
	}
	if len(compiled) == 0 {
		return nil, fmt.Errorf("no rule lists language %q", language)
	}
	return compiled, nil
}

func listsLanguage(languages []string, language string) bool {
	for _, candidate := range languages {
		if canonicalLanguage(candidate) == canonicalLanguage(language) {
			return true
		}
	}
	return false
}

func canonicalLanguage(name string) string {
	switch strings.ToLower(name) {
	case "js", "javascript", "ts", "typescript":
		return "javascript"
	case "py", "python", "python3":
		return "python"
	case "golang", "go":
		return "go"
	}
	return strings.ToLower(name)
}

// Compile translates the patterns of a rule. The rule must be in taint mode.
func Compile(rule Rule, language string) (Compiled, error) {
	if rule.Mode != "taint" {
		return Compiled{}, fmt.Errorf("mode %q is not supported: only mode: taint", rule.Mode)
	}
	if len(rule.PatternSources) == 0 || len(rule.PatternSinks) == 0 {
		return Compiled{}, fmt.Errorf("pattern-sources and pattern-sinks are required")
	}
	switch strings.ToUpper(rule.Severity) {
	case "ERROR", "WARNING", "INFO", "INVENTORY", "EXPERIMENT", "CRITICAL", "HIGH", "MEDIUM", "LOW":
	default:
		return Compiled{}, fmt.Errorf("severity %q is not recognised", rule.Severity)
	}
	translator := translator{language: canonicalLanguage(language)}
	out := Compiled{Rule: rule, Language: translator.language}
	for index, pattern := range rule.PatternSources {
		selectors, err := translator.pattern(pattern, true)
		if err != nil {
			return Compiled{}, fmt.Errorf("pattern-sources[%d]: %w", index, err)
		}
		out.Sources = append(out.Sources, selectors...)
	}
	for index, pattern := range rule.PatternSinks {
		selectors, err := translator.pattern(pattern, false)
		if err != nil {
			return Compiled{}, fmt.Errorf("pattern-sinks[%d]: %w", index, err)
		}
		out.Sinks = append(out.Sinks, selectors...)
	}
	for _, selector := range out.Sinks {
		if selector.Kind != schema.Call {
			return Compiled{}, fmt.Errorf("a sink must be a call pattern, got %q", selector.Pattern)
		}
	}
	return out, nil
}

type translator struct{ language string }

// pattern translates one node of a pattern tree to selectors.
func (translate translator) pattern(pattern Pattern, source bool) ([]Selector, error) {
	set := 0
	for _, present := range []bool{pattern.Pattern != "", len(pattern.Either) > 0, len(pattern.Patterns) > 0} {
		if present {
			set++
		}
	}
	if set != 1 || pattern.Focus != "" || pattern.MetavariableType != nil {
		return nil, fmt.Errorf("a pattern entry must hold exactly one of pattern, pattern-either or patterns")
	}
	switch {
	case pattern.Pattern != "":
		return translate.leaf(pattern.Pattern)
	case len(pattern.Either) > 0:
		var all []Selector
		for _, one := range pattern.Either {
			selectors, err := translate.pattern(one, source)
			if err != nil {
				return nil, err
			}
			all = append(all, selectors...)
		}
		return all, nil
	}
	return translate.conjunction(pattern.Patterns, source)
}

// conjunction handles the one conjunction shape the engine supports: one base pattern (or alternative) with
// an optional focus-metavariable and an optional metavariable-type.
func (translate translator) conjunction(items []Pattern, source bool) ([]Selector, error) {
	var base []Selector
	var baseSeen bool
	var focus string
	var types []*MetavarType
	var metavariables []string
	for _, item := range items {
		switch {
		case item.Pattern != "" || len(item.Either) > 0:
			if item.Focus != "" || item.MetavariableType != nil || len(item.Patterns) > 0 {
				return nil, fmt.Errorf("a pattern entry mixes a pattern with a modifier")
			}
			if baseSeen {
				return nil, fmt.Errorf("a patterns list with more than one pattern is not supported")
			}
			baseSeen = true
			selectors, err := translate.pattern(Pattern{Pattern: item.Pattern, Either: item.Either}, source)
			if err != nil {
				return nil, err
			}
			base = selectors
			if item.Pattern != "" {
				metavariables = append(metavariables, receiverMetavariable(item.Pattern))
			} else {
				for _, one := range item.Either {
					metavariables = append(metavariables, receiverMetavariable(one.Pattern))
				}
			}
		case item.Focus != "":
			if focus != "" {
				return nil, fmt.Errorf("more than one focus-metavariable")
			}
			focus = item.Focus
		case item.MetavariableType != nil:
			types = append(types, item.MetavariableType)
		default:
			return nil, fmt.Errorf("a patterns entry is empty or nests patterns, which is not supported")
		}
	}
	if !baseSeen {
		return nil, fmt.Errorf("a patterns list has no pattern")
	}
	for _, selector := range base {
		if selector.Kind == schema.MethodParameterIn {
			if focus == "" {
				return nil, fmt.Errorf("a method pattern needs focus-metavariable naming the parameter (%q)", selector.Pattern)
			}
			if focus != selector.Variable {
				return nil, fmt.Errorf("focus-metavariable %s must be the parameter of %q", focus, selector.Pattern)
			}
		} else if focus != "" {
			return nil, fmt.Errorf("focus-metavariable is supported on a method pattern only")
		}
	}
	for _, kind := range types {
		var err error
		base, err = translate.typed(base, metavariables, kind)
		if err != nil {
			return nil, err
		}
	}
	return base, nil
}

func (translate translator) typed(base []Selector, metavariables []string, kind *MetavarType) ([]Selector, error) {
	if kind.Metavariable == "" || kind.Type == "" {
		return nil, fmt.Errorf("metavariable-type needs metavariable and type")
	}
	if translate.language != "java" {
		return nil, fmt.Errorf("metavariable-type is supported for java only (the %s frontend does not give receivers a checked type)", translate.language)
	}
	if !typeName.MatchString(kind.Type) {
		return nil, fmt.Errorf("metavariable-type %q is not a plain class name", kind.Type)
	}
	out := make([]Selector, len(base))
	copy(out, base)
	for index, selector := range out {
		if selector.Kind != schema.Call || index >= len(metavariables) || metavariables[index] != kind.Metavariable {
			return nil, fmt.Errorf("metavariable-type %s does not name the receiver of %q", kind.Metavariable, selector.Pattern)
		}
		out[index].FullName = typedFullName(kind.Type, selector.Name)
		out[index].Code = nil
	}
	return out, nil
}

// typedFullName matches the METHOD_FULL_NAME the Java frontend gives a call on a receiver of the type
// (`org.apache.logging.log4j.Logger.info:<signature>`). A type without a package matches any package.
func typedFullName(typeText, name string) *regexp.Regexp {
	prefix := `^` + regexp.QuoteMeta(typeText)
	if !strings.Contains(typeText, ".") {
		prefix = `^(?:.*[.])?` + regexp.QuoteMeta(typeText)
	}
	return regexp.MustCompile(prefix + `[.]` + regexp.QuoteMeta(name) + `:.*$`)
}

var (
	typeName     = regexp.MustCompile(`^[A-Za-z_][\w$]*(?:\.[A-Za-z_][\w$]*)*$`)
	identifier   = `[A-Za-z_][\w$]*`
	typedCall    = regexp.MustCompile(`^\(\s*(` + identifier + `(?:\.` + identifier + `)*)\s+(\$[A-Z_][A-Z0-9_]*)\s*\)\s*\.\s*(` + identifier + `)\s*\(\s*\.\.\.\s*\)$`)
	receiverCall = regexp.MustCompile(`^(\$[A-Z_][A-Z0-9_]*)\s*\.\s*(` + identifier + `)\s*\(\s*\.\.\.\s*\)$`)
	qualified    = regexp.MustCompile(`^(` + identifier + `(?:\s*\.\s*` + identifier + `)*)\s*\.\s*(` + identifier + `)\s*\(\s*\.\.\.\s*\)$`)
	freeCall     = regexp.MustCompile(`^(` + identifier + `)\s*\(\s*\.\.\.\s*\)$`)
	methodDecl   = regexp.MustCompile(`(?s)^(\$[A-Z_][A-Z0-9_]*|` + identifier + `)\s+(\$[A-Z_][A-Z0-9_]*|` + identifier + `)\s*\((.*)\)\s*\{\s*\.\.\.\s*\}$`)
	paramItem    = regexp.MustCompile(`^((?:@\S+?(?:\(\s*\.\.\.\s*\))?\s+)*)(\$[A-Z_][A-Z0-9_]*)\s+(\$[A-Z_][A-Z0-9_]*)$`)
	annotation   = regexp.MustCompile(`^@(\$[A-Z_][A-Z0-9_]*|` + identifier + `(?:\.` + identifier + `)*)(\(\s*\.\.\.\s*\))?$`)
)

// receiverMetavariable returns the metavariable that stands for the receiver of a call pattern, or "".
func receiverMetavariable(pattern string) string {
	text := strings.TrimSpace(pattern)
	if match := typedCall.FindStringSubmatch(text); match != nil {
		return match[2]
	}
	if match := receiverCall.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return ""
}

func (translate translator) leaf(text string) ([]Selector, error) {
	if len(text) > maxPatternSize {
		return nil, fmt.Errorf("a pattern is longer than %d bytes", maxPatternSize)
	}
	trimmed := strings.TrimSpace(text)
	if strings.Contains(trimmed, "{") {
		return translate.method(trimmed)
	}
	flat := strings.Join(strings.Fields(trimmed), " ")
	if match := typedCall.FindStringSubmatch(flat); match != nil {
		if translate.language != "java" {
			return nil, fmt.Errorf("a typed receiver pattern %q is supported for java only", flat)
		}
		return []Selector{{Kind: schema.Call, Name: match[3], FullName: typedFullName(match[1], match[3]), Pattern: flat}}, nil
	}
	if match := receiverCall.FindStringSubmatch(flat); match != nil {
		return []Selector{{Kind: schema.Call, Name: match[2], Pattern: flat}}, nil
	}
	if match := qualified.FindStringSubmatch(flat); match != nil {
		qualifier := strings.ReplaceAll(match[1], " ", "")
		code := regexp.MustCompile(`^` + regexp.QuoteMeta(qualifier) + `\s*\.\s*` + regexp.QuoteMeta(match[2]) + `\s*\(`)
		return []Selector{{Kind: schema.Call, Name: match[2], Code: code, Pattern: flat}}, nil
	}
	if match := freeCall.FindStringSubmatch(flat); match != nil {
		code := regexp.MustCompile(`^` + regexp.QuoteMeta(match[1]) + `\s*\(`)
		return []Selector{{Kind: schema.Call, Name: match[1], Code: code, Pattern: flat}}, nil
	}
	return nil, fmt.Errorf("pattern %q is not supported (supported: $X.name(...), qualified.name(...), name(...), (pkg.Type $V).name(...) and an annotated-parameter method declaration)", flat)
}

// method translates `$RET $METHOD(..., @A $TYPE $PARAM, ...) { ... }`.
func (translate translator) method(text string) ([]Selector, error) {
	flat := strings.Join(strings.Fields(text), " ")
	if translate.language != "java" {
		return nil, fmt.Errorf("a method declaration pattern is supported for java only")
	}
	match := methodDecl.FindStringSubmatch(flat)
	if match == nil {
		return nil, fmt.Errorf("method pattern %q is not supported (want: $RET $METHOD(..., @Annotation $TYPE $PARAM, ...) { ... })", flat)
	}
	if !strings.HasPrefix(match[1], "$") {
		return nil, fmt.Errorf("method pattern %q: a literal return type is not supported, use a metavariable", flat)
	}
	method := ""
	if !strings.HasPrefix(match[2], "$") {
		method = match[2]
	}
	var variable string
	var annotations []AnnotationMatch
	for _, item := range splitTopLevel(match[3]) {
		item = strings.TrimSpace(item)
		if item == "..." {
			continue
		}
		if variable != "" {
			return nil, fmt.Errorf("method pattern %q: only one parameter may be named", flat)
		}
		parts := paramItem.FindStringSubmatch(item)
		if parts == nil {
			return nil, fmt.Errorf("method pattern %q: parameter %q is not supported (want: [@Annotation ...] $TYPE $PARAM)", flat, item)
		}
		variable = parts[3]
		for _, word := range splitAnnotations(parts[1]) {
			one := annotation.FindStringSubmatch(word)
			if one == nil {
				return nil, fmt.Errorf("method pattern %q: annotation %q is not supported", flat, word)
			}
			entry := AnnotationMatch{Parens: -1}
			if one[2] != "" {
				entry.Parens = 1
			}
			if !strings.HasPrefix(one[1], "$") {
				entry.Name = one[1]
			}
			annotations = append(annotations, entry)
		}
	}
	if variable == "" {
		return nil, fmt.Errorf("method pattern %q names no parameter", flat)
	}
	return []Selector{{Kind: schema.MethodParameterIn, Method: method, Annotations: annotations, Variable: variable, Pattern: flat}}, nil
}

// splitTopLevel splits a parameter list at the commas outside parentheses.
func splitTopLevel(text string) []string {
	var parts []string
	depth, start := 0, 0
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, text[start:index])
				start = index + 1
			}
		}
	}
	return append(parts, text[start:])
}

// splitAnnotations splits `@A(...) @B ` into its annotations.
func splitAnnotations(text string) []string {
	var words []string
	depth, start := 0, -1
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '@':
			if depth == 0 && start < 0 {
				start = index
			}
		case '(':
			depth++
		case ')':
			depth--
		case ' ':
			if depth == 0 && start >= 0 {
				words = append(words, strings.TrimSpace(text[start:index]))
				start = -1
			}
		}
	}
	if start >= 0 {
		words = append(words, strings.TrimSpace(text[start:]))
	}
	return words
}

// RuleIDs lists the ids of rules in order.
func RuleIDs(rules []Compiled) []string {
	ids := make([]string, len(rules))
	for index, rule := range rules {
		ids[index] = rule.Rule.ID
	}
	sort.Strings(ids)
	return ids
}
