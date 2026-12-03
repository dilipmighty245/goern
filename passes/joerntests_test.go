//go:build cgo

package passes_test

// A query-level port of Joern's own data-flow tests (c2cpg and pysrc2cpg), transcribed by
// evaluation/compare/port_joern_tests.py into testdata/joern-tests-full.json.
//
// Every test of that file keeps its program (line numbers included), the Scala query expressions
// (`cpg.method.name("source").methodReturn`, `cpg.call("sink").argument(1)`, ...) and the assertion
// Joern's test makes. This file evaluates the query expressions over the Goern graph, runs
// taint.ReachableByFlows and compares the result with the assertion:
//
//	exact       the same verdict, the same flow count or the same set of (statement, line) lists
//	shorter     every flow Goern reports is a subsequence of one Joern's test lists, with the same first and last
//	            element (Joern keeps the longest path between a source and a sink, Goern the shortest)
//	subset      the flows Goern reports are among the ones Joern's test lists (Goern reports one shortest
//	            representative per source, sink and call context; Joern enumerates the paths)
//	shape       both find flows, but the elements differ (not a shorter path)
//	count       both find flows but a different number of them
//	mismatch    a different verdict or different flows
//
// Anything that is not "exact" must be listed in testdata/joern-tests-deviations.json with the class
// and the reason; a listed test that now agrees fails, so the table cannot go stale.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/c"
	"goern/frontend/python"
	"goern/passes"
	"goern/query/taint"
	"goern/semantics"
)

type joernTestFile struct {
	Name string `json:"name"`
	Code string `json:"code"`
}

type joernCheck struct {
	Kind     string        `json:"kind"`
	Sink     string        `json:"sink"`
	Source   string        `json:"source"`
	Query    string        `json:"query"`
	N        int           `json:"n"`
	Distinct bool          `json:"distinct"`
	Flows    [][]joernPair `json:"flows"`
}

// joernPair is (statement code, line) as in flowToResultPairs.
type joernPair [2]any

func (pair joernPair) String() string { return fmt.Sprintf("(%v, %v)", pair[0], pair[1]) }

type joernEntry struct {
	ID           string          `json:"id"`
	File         string          `json:"file"`
	Language     string          `json:"language"`
	Title        string          `json:"title"`
	Ignored      bool            `json:"ignored"`
	Status       string          `json:"status"`
	Note         string          `json:"note"`
	Semantics    string          `json:"semantics"`
	GoernSem     *joernSemantics `json:"-"`
	Files        []joernTestFile `json:"files"`
	Checks       []joernCheck    `json:"checks"`
	Untranscribe []string        `json:"untranscribed"`
}

type joernSemantics struct {
	Functions            []semantics.Function
	NoArgumentAssumption bool
}

type joernDeviation struct {
	Level  string `json:"level"`
	Class  string `json:"class"`
	Reason string `json:"reason"`
}

// joernRecord is what one check produced, written to the file named by GOERN_JOERN_TESTS_OUT.
type joernRecord struct {
	ID       string `json:"id"`
	Check    int    `json:"check"`
	Kind     string `json:"kind"`
	Level    string `json:"level"`
	Expected any    `json:"expected"`
	Goern    any    `json:"goern"`
	Detail   string `json:"detail,omitempty"`
}

func loadJoernEntries(tester testing.TB) []joernEntry {
	data, err := os.ReadFile(filepath.Join("testdata", "joern-tests-full.json"))
	if err != nil {
		tester.Fatal(err)
	}
	var entries []joernEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		tester.Fatal(err)
	}
	return entries
}

func loadJoernDeviations(tester testing.TB) map[string]joernDeviation {
	data, err := os.ReadFile(filepath.Join("testdata", "joern-tests-deviations.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]joernDeviation{}
		}
		tester.Fatal(err)
	}
	var result map[string]joernDeviation
	if err := json.Unmarshal(data, &result); err != nil {
		tester.Fatal(err)
	}
	return result
}

// ---- the Scala query expressions ----

type joernGraph struct {
	store  *graph.Graph
	parent map[schema.NodeID]schema.NodeID
	order  []schema.NodeID
}

func newJoernGraph(store *graph.Graph) *joernGraph {
	result := &joernGraph{store: store, parent: map[schema.NodeID]schema.NodeID{}}
	for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
		first, end := store.NodeRange(kind)
		for node := first; node < end; node++ {
			result.order = append(result.order, node)
			cursor := store.Out(node, schema.AST)
			for cursor.Next() {
				result.parent[cursor.Node()] = node
			}
		}
	}
	sort.Slice(result.order, func(i, j int) bool { return result.order[i] < result.order[j] })
	return result
}

func (g *joernGraph) kind(node schema.NodeID) schema.NodeKind { return g.store.NodeKind(node) }
func (g *joernGraph) name(node schema.NodeID) string          { return g.store.String(node, schema.Name) }
func (g *joernGraph) code(node schema.NodeID) string          { return g.store.String(node, schema.Code) }
func (g *joernGraph) line(node schema.NodeID) int             { return int(g.store.Uint(node, schema.LineNumber)) }

func (g *joernGraph) children(node schema.NodeID, kind schema.EdgeKind) []schema.NodeID {
	var out []schema.NodeID
	cursor := g.store.Out(node, kind)
	for cursor.Next() {
		out = append(out, cursor.Node())
	}
	return out
}

func (g *joernGraph) method(node schema.NodeID) schema.NodeID {
	for current := node; current != 0; current = g.parent[current] {
		if g.kind(current) == schema.Method && current != node {
			return current
		}
		if g.kind(current) == schema.Method && current == node {
			return current
		}
	}
	return 0
}

var genericMemberAccess = map[string]bool{
	"<operator>.memberAccess": true, "<operator>.indirectComputedMemberAccess": true, "<operator>.indirectMemberAccess": true,
	"<operator>.computedMemberAccess": true, "<operator>.indirection": true, "<operator>.addressOf": true,
	"<operator>.fieldAccess": true, "<operator>.indirectFieldAccess": true, "<operator>.indexAccess": true,
	"<operator>.indirectIndexAccess": true, "<operator>.pointerShift": true, "<operator>.getElementPtr": true,
}

func isExpression(kind schema.NodeKind) bool {
	switch kind {
	case schema.Call, schema.Identifier, schema.Literal, schema.Block, schema.ControlStructure, schema.Return, schema.MethodRef, schema.TypeRef, schema.FieldIdentifier, schema.Unknown:
		return true
	}
	return false
}

// parentExpression is Joern's AstNodeMethods.parentExpression.
func (g *joernGraph) parentExpression(node schema.NodeID) schema.NodeID {
	for current := g.parent[node]; current != 0; current = g.parent[current] {
		if g.kind(current) == schema.Call && genericMemberAccess[g.name(current)] {
			continue
		}
		if isExpression(g.kind(current)) {
			return current
		}
		return 0
	}
	return 0
}

// pairOf is Path.resultPairs for one element: (statement.repr, lineNumber).
func (g *joernGraph) pairOf(node schema.NodeID) joernPair {
	line := g.line(node)
	switch g.kind(node) {
	case schema.MethodParameterIn:
		method := g.method(node)
		var parameters []schema.NodeID
		for _, child := range g.children(method, schema.AST) {
			if g.kind(child) == schema.MethodParameterIn {
				parameters = append(parameters, child)
			}
		}
		sort.SliceStable(parameters, func(i, j int) bool {
			return g.store.Uint(parameters[i], schema.Order) < g.store.Uint(parameters[j], schema.Order)
		})
		codes := make([]string, 0, len(parameters))
		for _, parameter := range parameters {
			codes = append(codes, g.code(parameter))
		}
		return joernPair{g.name(method) + "(" + strings.Join(codes, ", ") + ")", line}
	case schema.MethodParameterOut:
		for _, child := range g.children(g.method(node), schema.AST) {
			if g.kind(child) == schema.MethodReturn {
				return joernPair{g.code(child), line}
			}
		}
	case schema.Identifier, schema.MethodRef, schema.TypeRef, schema.Literal:
		if parent := g.parentExpression(node); parent != 0 {
			return joernPair{g.code(parent), line}
		}
	case schema.Call:
		if genericMemberAccess[g.name(node)] {
			if parent := g.parentExpression(node); parent != 0 {
				return joernPair{g.code(parent), line}
			}
		}
	}
	return joernPair{g.code(node), line}
}

// ---- parser for the Scala expressions the tests use ----

type joernStep struct {
	name    string
	args    []joernArg
	hasArgs bool
}
type joernArg struct {
	text   string // string literal value
	number int
	kind   string // "string", "number", "lambda"
	lambda []joernStep
}

type joernParser struct {
	text string
	pos  int
}

func (p *joernParser) skipSpace() {
	for p.pos < len(p.text) && (p.text[p.pos] == ' ' || p.text[p.pos] == '\n' || p.text[p.pos] == '\t') {
		p.pos++
	}
}

func parseJoernUnion(text string) ([][]joernStep, error) {
	var chains [][]joernStep
	for _, part := range splitUnion(text) {
		parser := &joernParser{text: strings.TrimSpace(part)}
		steps, err := parser.chain()
		if err != nil {
			return nil, err
		}
		parser.skipSpace()
		if parser.pos != len(parser.text) {
			return nil, fmt.Errorf("unexpected %q", parser.text[parser.pos:])
		}
		chains = append(chains, steps)
	}
	return chains, nil
}

func splitUnion(text string) []string {
	var parts []string
	depth, last, quoted := 0, 0, false
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\' && quoted:
			i++
		case text[i] == '"':
			quoted = !quoted
		case quoted:
		case text[i] == '(':
			depth++
		case text[i] == ')':
			depth--
		case depth == 0 && strings.HasPrefix(text[i:], "++"):
			parts = append(parts, text[last:i])
			last = i + 2
			i++
		}
	}
	return append(parts, text[last:])
}

func (p *joernParser) chain() ([]joernStep, error) {
	var steps []joernStep
	p.skipSpace()
	if p.pos < len(p.text) && p.text[p.pos] == '_' {
		p.pos++
	} else if p.pos < len(p.text) && p.text[p.pos] == '(' {
		return nil, fmt.Errorf("parenthesized expression")
	}
	for {
		p.skipSpace()
		if p.pos < len(p.text) && p.text[p.pos] == '.' {
			p.pos++
		} else if len(steps) > 0 {
			return steps, nil
		}
		p.skipSpace()
		start := p.pos
		for p.pos < len(p.text) && (p.text[p.pos] == '_' || p.text[p.pos] >= '0' && p.text[p.pos] <= '9' || p.text[p.pos] >= 'a' && p.text[p.pos] <= 'z' || p.text[p.pos] >= 'A' && p.text[p.pos] <= 'Z') {
			p.pos++
		}
		if start == p.pos {
			return nil, fmt.Errorf("expected a name at %q", p.text[p.pos:])
		}
		step := joernStep{name: p.text[start:p.pos]}
		if p.pos < len(p.text) && p.text[p.pos] == '(' {
			step.hasArgs = true
			p.pos++
			for {
				p.skipSpace()
				if p.pos < len(p.text) && p.text[p.pos] == ')' {
					p.pos++
					break
				}
				argument, err := p.argument()
				if err != nil {
					return nil, err
				}
				step.args = append(step.args, argument)
				p.skipSpace()
				if p.pos < len(p.text) && p.text[p.pos] == ',' {
					p.pos++
				}
			}
		}
		steps = append(steps, step)
	}
}

func (p *joernParser) argument() (joernArg, error) {
	p.skipSpace()
	switch {
	case p.pos < len(p.text) && p.text[p.pos] == '"':
		var out strings.Builder
		p.pos++
		for p.pos < len(p.text) && p.text[p.pos] != '"' {
			if p.text[p.pos] == '\\' && p.pos+1 < len(p.text) {
				p.pos++
				switch p.text[p.pos] {
				case 'n':
					out.WriteByte('\n')
				case 't':
					out.WriteByte('\t')
				case '"', '\\':
					out.WriteByte(p.text[p.pos])
				default:
					// Scala string escape of a regex character is not valid; keep the backslash (never reached by the tests)
					out.WriteByte('\\')
					out.WriteByte(p.text[p.pos])
				}
			} else {
				out.WriteByte(p.text[p.pos])
			}
			p.pos++
		}
		p.pos++
		return joernArg{kind: "string", text: out.String()}, nil
	case p.pos < len(p.text) && (p.text[p.pos] >= '0' && p.text[p.pos] <= '9' || p.text[p.pos] == '-'):
		start := p.pos
		p.pos++
		for p.pos < len(p.text) && p.text[p.pos] >= '0' && p.text[p.pos] <= '9' {
			p.pos++
		}
		value, _ := strconv.Atoi(p.text[start:p.pos])
		return joernArg{kind: "number", number: value}, nil
	case p.pos < len(p.text) && p.text[p.pos] == '_':
		steps, err := p.chain()
		if err != nil {
			return joernArg{}, err
		}
		return joernArg{kind: "lambda", lambda: steps}, nil
	}
	return joernArg{}, fmt.Errorf("unsupported argument at %q", p.text[p.pos:])
}

func joernRegexp(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(`(?s)^(?:` + pattern + `)$`)
}

// joernEval evaluates a query expression.
func (g *joernGraph) eval(text string) ([]schema.NodeID, error) {
	chains, err := parseJoernUnion(text)
	if err != nil {
		return nil, err
	}
	var all []schema.NodeID
	for _, steps := range chains {
		nodes, err := g.evalChain(steps)
		if err != nil {
			return nil, err
		}
		all = append(all, nodes...)
	}
	return all, nil
}

func (g *joernGraph) ofKind(kinds ...schema.NodeKind) []schema.NodeID {
	var out []schema.NodeID
	for _, node := range g.order {
		for _, kind := range kinds {
			if g.kind(node) == kind {
				out = append(out, node)
			}
		}
	}
	return out
}

func (g *joernGraph) evalChain(steps []joernStep) ([]schema.NodeID, error) {
	if len(steps) == 0 || steps[0].name != "cpg" && steps[0].name != "" {
		return nil, fmt.Errorf("query does not start at cpg")
	}
	var current []schema.NodeID
	started := false
	if steps[0].name == "cpg" {
		steps = steps[1:]
	} else {
		return nil, fmt.Errorf("lambda used as a query")
	}
	for index, step := range steps {
		next, err := g.apply(current, started, step)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", step.name, err)
		}
		current, started = next, true
		_ = index
	}
	return current, nil
}

func (g *joernGraph) filter(nodes []schema.NodeID, keep func(schema.NodeID) bool) []schema.NodeID {
	var out []schema.NodeID
	for _, node := range nodes {
		if keep(node) {
			out = append(out, node)
		}
	}
	return out
}

func (g *joernGraph) matchProperty(nodes []schema.NodeID, step joernStep, property func(schema.NodeID) string, exact bool) ([]schema.NodeID, error) {
	if len(step.args) != 1 || step.args[0].kind != "string" {
		return nil, fmt.Errorf("expects one string")
	}
	if exact {
		return g.filter(nodes, func(node schema.NodeID) bool { return property(node) == step.args[0].text }), nil
	}
	pattern, err := joernRegexp(step.args[0].text)
	if err != nil {
		return nil, err
	}
	return g.filter(nodes, func(node schema.NodeID) bool { return pattern.MatchString(property(node)) }), nil
}

func isAssignmentName(name string) bool {
	switch name {
	case "<operator>.assignment", "<operator>.assignmentPlus", "<operator>.assignmentMinus", "<operator>.assignmentMultiplication",
		"<operator>.assignmentDivision", "<operator>.assignmentExponentiation", "<operator>.assignmentModulo", "<operator>.assignmentShiftLeft",
		"<operator>.assignmentLogicalShiftRight", "<operator>.assignmentArithmeticShiftRight", "<operator>.assignmentAnd", "<operator>.assignmentOr",
		"<operator>.assignmentXor", "<operator>.assignmentAnd.", "<operator>.assignmentOr.":
		return true
	}
	return false
}

func (g *joernGraph) argumentOf(call schema.NodeID, index int) []schema.NodeID {
	var out []schema.NodeID
	for _, argument := range g.children(call, schema.Argument) {
		if int(g.store.Int(argument, schema.ArgumentIndex)) == index {
			out = append(out, argument)
		}
	}
	return out
}

func (g *joernGraph) apply(current []schema.NodeID, started bool, step joernStep) ([]schema.NodeID, error) {
	name := step.name
	stringArg := step.hasArgs && len(step.args) == 1 && step.args[0].kind == "string"
	if !started {
		var nodes []schema.NodeID
		switch name {
		case "call":
			nodes = g.ofKind(schema.Call)
		case "identifier":
			nodes = g.ofKind(schema.Identifier)
		case "literal":
			nodes = g.ofKind(schema.Literal)
		case "member":
			nodes = g.ofKind(schema.Member)
		case "local":
			nodes = g.ofKind(schema.Local)
		case "method":
			nodes = g.ofKind(schema.Method)
		case "ret":
			nodes = g.ofKind(schema.Return)
		case "assignment":
			nodes = g.filter(g.ofKind(schema.Call), func(n schema.NodeID) bool { return isAssignmentName(g.name(n)) })
		default:
			return nil, fmt.Errorf("unsupported root traversal")
		}
		if stringArg && name == "literal" {
			return g.matchProperty(nodes, step, g.code, false)
		}
		if stringArg {
			return g.matchProperty(nodes, step, g.name, false)
		}
		if step.hasArgs {
			return nil, fmt.Errorf("unsupported root arguments")
		}
		return nodes, nil
	}
	switch name {
	case "l", "toList", "toSet", "toSetMutable", "dedup", "distinct", "iterator":
		return current, nil
	case "head":
		if len(current) == 0 {
			return nil, fmt.Errorf("head of an empty traversal")
		}
		return current[:1], nil
	case "name":
		return g.matchProperty(current, step, g.name, false)
	case "nameExact":
		return g.matchProperty(current, step, g.name, true)
	case "code":
		return g.matchProperty(current, step, g.code, false)
	case "codeExact":
		return g.matchProperty(current, step, g.code, true)
	case "methodFullName":
		return g.matchProperty(current, step, func(n schema.NodeID) string { return g.store.String(n, schema.MethodFullName) }, false)
	case "argumentName":
		return g.matchProperty(current, step, func(n schema.NodeID) string { return g.store.String(n, schema.ArgumentName) }, true)
	case "lineNumber":
		var wanted []int
		for _, argument := range step.args {
			wanted = append(wanted, argument.number)
		}
		return g.filter(current, func(n schema.NodeID) bool {
			for _, line := range wanted {
				if g.line(n) == line {
					return true
				}
			}
			return false
		}), nil
	case "where":
		if len(step.args) != 1 || step.args[0].kind != "lambda" {
			return nil, fmt.Errorf("expects a lambda")
		}
		var out []schema.NodeID
		for _, node := range current {
			result, err := g.evalLambda([]schema.NodeID{node}, step.args[0].lambda)
			if err != nil {
				return nil, err
			}
			if len(result) > 0 {
				out = append(out, node)
			}
		}
		return out, nil
	case "method":
		var out []schema.NodeID
		for _, node := range current {
			if method := g.method(node); method != 0 {
				out = append(out, method)
			}
		}
		return out, nil
	case "call":
		// the calls of a method (cpg.method.name("f").call("g")) or, for a call traversal with a name, a filter
		var out []schema.NodeID
		for _, node := range current {
			if g.kind(node) != schema.Method {
				return nil, fmt.Errorf("call of a non-method")
			}
			for _, candidate := range g.ofKind(schema.Call) {
				if g.method(candidate) == node {
					out = append(out, candidate)
				}
			}
		}
		if stringArg {
			return g.matchProperty(out, step, g.name, false)
		}
		return out, nil
	case "parameter":
		var out []schema.NodeID
		for _, node := range current {
			for _, child := range g.children(node, schema.AST) {
				if g.kind(child) == schema.MethodParameterIn {
					out = append(out, child)
				}
			}
		}
		return out, nil
	case "index":
		if len(step.args) != 1 {
			return nil, fmt.Errorf("expects a number")
		}
		return g.filter(current, func(n schema.NodeID) bool { return int(g.store.Uint(n, schema.Order)) == step.args[0].number }), nil
	case "order":
		return g.filter(current, func(n schema.NodeID) bool { return int(g.store.Uint(n, schema.Order)) == step.args[0].number }), nil
	case "methodReturn":
		var out []schema.NodeID
		for _, node := range current {
			for _, child := range g.children(node, schema.AST) {
				if g.kind(child) == schema.MethodReturn {
					out = append(out, child)
				}
			}
		}
		return out, nil
	case "ast":
		var out []schema.NodeID
		var walk func(schema.NodeID)
		walk = func(node schema.NodeID) {
			out = append(out, node)
			for _, child := range g.children(node, schema.AST) {
				walk(child)
			}
		}
		for _, node := range current {
			walk(node)
		}
		return out, nil
	case "isReturn":
		return g.filter(current, func(n schema.NodeID) bool { return g.kind(n) == schema.Return }), nil
	case "isLiteral":
		return g.filter(current, func(n schema.NodeID) bool { return g.kind(n) == schema.Literal }), nil
	case "isIdentifier":
		return g.filter(current, func(n schema.NodeID) bool { return g.kind(n) == schema.Identifier }), nil
	case "isAssignment":
		return g.filter(current, func(n schema.NodeID) bool { return g.kind(n) == schema.Call && isAssignmentName(g.name(n)) }), nil
	case "receiver":
		var out []schema.NodeID
		for _, node := range current {
			out = append(out, g.children(node, schema.Receiver)...)
		}
		return out, nil
	case "inCall":
		var out []schema.NodeID
		for _, node := range current {
			if parent := g.parent[node]; parent != 0 && g.kind(parent) == schema.Call {
				out = append(out, parent)
			}
		}
		return out, nil
	case "target", "source":
		index := 1
		if name == "source" {
			index = 2
		}
		var out []schema.NodeID
		for _, node := range current {
			out = append(out, g.argumentOf(node, index)...)
		}
		return out, nil
	case "referencingIdentifiers":
		locals := map[schema.NodeID]bool{}
		for _, node := range current {
			locals[node] = true
		}
		return g.filter(g.ofKind(schema.Identifier), func(n schema.NodeID) bool {
			for _, target := range g.children(n, schema.Ref) {
				if locals[target] {
					return true
				}
			}
			return false
		}), nil
	case "argument":
		var out []schema.NodeID
		for _, node := range current {
			switch g.kind(node) {
			case schema.Call:
				arguments := g.children(node, schema.Argument)
				sort.SliceStable(arguments, func(i, j int) bool {
					return g.store.Int(arguments[i], schema.ArgumentIndex) < g.store.Int(arguments[j], schema.ArgumentIndex)
				})
				for _, argument := range arguments {
					if len(step.args) == 0 || int(g.store.Int(argument, schema.ArgumentIndex)) == step.args[0].number {
						out = append(out, argument)
					}
				}
			case schema.MethodParameterIn:
				// the arguments passed for the parameter at the call sites of its method
				method := g.method(node)
				for _, call := range g.ofKind(schema.Call) {
					for _, callee := range g.children(call, schema.CallEdge) {
						if callee == method {
							out = append(out, g.argumentOf(call, int(g.store.Uint(node, schema.Order)))...)
						}
					}
				}
			default:
				return nil, fmt.Errorf("argument of %s", g.kind(node))
			}
		}
		return out, nil
	case "argumentIndex":
		return g.filter(current, func(n schema.NodeID) bool { return int(g.store.Int(n, schema.ArgumentIndex)) == step.args[0].number }), nil
	case "argumentIndexGte":
		return g.filter(current, func(n schema.NodeID) bool { return int(g.store.Int(n, schema.ArgumentIndex)) >= step.args[0].number }), nil
	}
	return nil, fmt.Errorf("unsupported step")
}

func (g *joernGraph) evalLambda(current []schema.NodeID, steps []joernStep) ([]schema.NodeID, error) {
	var err error
	for _, step := range steps {
		current, err = g.apply(current, true, step)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return current, nil
}

// ---- running one test ----

func analyzeJoernEntry(tester *testing.T, entry joernEntry) (*graph.Graph, error) {
	root := tester.TempDir()
	for _, file := range entry.Files {
		path := filepath.Join(root, filepath.FromSlash(file.Name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(file.Code), 0o600); err != nil {
			return nil, err
		}
	}
	var options passes.Options
	if entry.GoernSem != nil {
		set, err := entry.goernSemantics()
		if err != nil {
			return nil, err
		}
		options.Semantics = set
		options.NoArgumentAssumption = entry.GoernSem.NoArgumentAssumption
	}
	var base *graph.Graph
	var err error
	if entry.Language == "python" {
		base, _, err = python.Parse(context.Background(), root, python.Options{Workers: 2})
	} else {
		base, _, err = c.Parse(context.Background(), root, c.Options{Options: frontend.Options{Workers: 2}})
	}
	if err != nil {
		return nil, err
	}
	store, _, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		return nil, err
	}
	tester.Cleanup(func() { store.Close() })
	return store, nil
}

func (entry joernEntry) goernSemantics() (*semantics.Set, error) {
	data, err := json.Marshal(map[string]any{"version": 1, "functions": entry.GoernSem.Functions})
	if err != nil {
		return nil, err
	}
	return semantics.Load(strings.NewReader(string(data)), "json")
}

func joernPairs(g *joernGraph, path taint.Path) []joernPair {
	var pairs []joernPair
	for _, node := range path.Nodes {
		pair := g.pairOf(node)
		if len(pairs) > 0 && pairs[len(pairs)-1] == pair {
			continue
		}
		pairs = append(pairs, pair)
	}
	return pairs
}

func samePair(a, b joernPair) bool { return pairKey([]joernPair{a}) == pairKey([]joernPair{b}) }

func isSubsequence(small, large []joernPair) bool {
	position := 0
	for _, pair := range large {
		if position < len(small) && samePair(pair, small[position]) {
			position++
		}
	}
	return position == len(small)
}

func pairKey(pairs []joernPair) string {
	parts := make([]string, len(pairs))
	for i, pair := range pairs {
		parts[i] = fmt.Sprintf("%v@%v", pair[0], int(asFloat(pair[1])))
	}
	return strings.Join(parts, " -> ")
}

func asFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	}
	return -1
}

func flowRun(g *joernGraph, sink, source string) ([]taint.Path, error) {
	sinks, err := g.eval(sink)
	if err != nil {
		return nil, fmt.Errorf("sink %q: %w", sink, err)
	}
	sources, err := g.eval(source)
	if err != nil {
		return nil, fmt.Errorf("source %q: %w", source, err)
	}
	result, err := taint.ReachableByFlows(context.Background(), g.store, dedupNodes(sinks), dedupNodes(sources), taint.Options{MaxPaths: 10000, MaxStates: 2_000_000, MaxScratchBytes: 1 << 30})
	if err != nil {
		return nil, err
	}
	return result.Paths, nil
}

func dedupNodes(nodes []schema.NodeID) []schema.NodeID {
	seen := map[schema.NodeID]bool{}
	var out []schema.NodeID
	for _, node := range nodes {
		if !seen[node] {
			seen[node] = true
			out = append(out, node)
		}
	}
	return out
}

// judge runs one check and returns the level, the Goern observation and a detail line.
func judge(g *joernGraph, check joernCheck) (level string, observed any, expected any, detail string, err error) {
	switch check.Kind {
	case "size":
		nodes, err := g.eval(check.Query)
		if err != nil {
			return "", nil, nil, "", err
		}
		level = "exact"
		if len(nodes) != check.N {
			level = "mismatch"
		}
		return level, len(nodes), check.N, "", nil
	case "count", "reachableBy", "nonempty":
		paths, err := flowRun(g, check.Sink, check.Source)
		if err != nil {
			return "", nil, nil, "", err
		}
		number := len(paths)
		if check.Kind == "count" && check.Distinct {
			distinct := map[string]bool{}
			for _, path := range paths {
				distinct[pairKey(joernPairs(g, path))] = true
			}
			number = len(distinct)
		}
		want := check.N
		if check.Kind == "nonempty" {
			want = -1
		}
		switch {
		case want == -1 && number > 0, want == number:
			level = "exact"
		case (want == 0) != (number == 0):
			level = "mismatch"
		default:
			level = "count"
		}
		return level, number, want, "", nil
	case "set", "list":
		paths, err := flowRun(g, check.Sink, check.Source)
		if err != nil {
			return "", nil, nil, "", err
		}
		var found [][]joernPair
		foundKeys := map[string]bool{}
		for _, path := range paths {
			pairs := joernPairs(g, path)
			if key := pairKey(pairs); !foundKeys[key] {
				foundKeys[key] = true
				found = append(found, pairs)
			}
		}
		wantKeys := map[string]bool{}
		for _, flow := range check.Flows {
			wantKeys[pairKey(flow)] = true
		}
		subset := len(found) > 0
		equal := len(foundKeys) == len(wantKeys)
		for key := range foundKeys {
			if !wantKeys[key] {
				subset = false
				equal = false
			}
		}
		for key := range wantKeys {
			if !foundKeys[key] {
				equal = false
			}
		}
		// shorter: every flow Goern found is a subsequence of one Joern's test lists with the same first and last
		// element, and every listed (first, last) is found. Joern keeps the longest path between a source and a sink.
		shorter := len(found) > 0
		covered := map[string]bool{}
		for _, flow := range found {
			matched := false
			for _, want := range check.Flows {
				if len(want) > 0 && len(flow) > 0 && samePair(want[0], flow[0]) && samePair(want[len(want)-1], flow[len(flow)-1]) && isSubsequence(flow, want) {
					matched = true
					covered[pairKey([]joernPair{want[0], want[len(want)-1]})] = true
				}
			}
			if !matched {
				shorter = false
			}
		}
		for _, want := range check.Flows {
			if len(want) > 0 && !covered[pairKey([]joernPair{want[0], want[len(want)-1]})] {
				shorter = false
			}
		}
		switch {
		case equal:
			level = "exact"
		case subset:
			level = "subset"
		case shorter:
			level = "shorter"
		case len(found) > 0 && len(check.Flows) > 0:
			level = "shape"
		default:
			level = "mismatch"
		}
		render := func(flows [][]joernPair) []string {
			var out []string
			for _, flow := range flows {
				out = append(out, pairKey(flow))
			}
			sort.Strings(out)
			return out
		}
		return level, render(found), render(check.Flows), "", nil
	}
	return "", nil, nil, "", fmt.Errorf("unknown check kind %q", check.Kind)
}

func TestGoernAgainstJoernsOwnTestsFull(tester *testing.T) {
	entries := loadJoernEntries(tester)
	deviations := loadJoernDeviations(tester)
	var records []joernRecord
	used := map[string]bool{}
	for _, entry := range entries {
		if len(entry.Checks) == 0 {
			continue
		}
		entry := entry
		tester.Run(entry.ID, func(tester *testing.T) {
			if entry.Semantics != "" {
				set, dropped, ok := translateSemantics(entry.Semantics)
				if dropped {
					tester.Logf("some semantics rules have no counterpart in Goern's rule files and were dropped")
				}
				if !ok {
					key := entry.ID + "#0"
					used[key] = true
					deviation, listed := deviations[key]
					if !listed || deviation.Level != "unsupported" {
						tester.Fatalf("custom semantics %q cannot be expressed in Goern's rule files and the test is not listed as unsupported", entry.Semantics)
					}
					records = append(records, joernRecord{ID: entry.ID, Check: 0, Kind: "semantics", Level: "unsupported", Detail: deviation.Reason})
					return
				}
				entry.GoernSem = set
			}
			store, err := analyzeJoernEntry(tester, entry)
			if err != nil {
				tester.Fatal(err)
			}
			g := newJoernGraph(store)
			for index, check := range entry.Checks {
				level, observed, expected, detail, err := judge(g, check)
				key := fmt.Sprintf("%s#%d", entry.ID, index)
				if err != nil {
					level, detail = "unsupported", err.Error()
				}
				records = append(records, joernRecord{ID: entry.ID, Check: index, Kind: check.Kind, Level: level, Expected: expected, Goern: observed, Detail: detail})
				deviation, listed := deviations[key]
				used[key] = true
				switch {
				case level == "exact" && listed:
					tester.Errorf("check %d (%s) agrees with Joern's test now; remove %q from joern-tests-deviations.json", index, check.Kind, key)
				case level != "exact" && !listed:
					tester.Errorf("check %d (%s) %s: %s\n  expected %v\n  goern    %v", index, check.Kind, level, detail, expected, observed)
				case level != "exact" && deviation.Level != level:
					tester.Errorf("check %d (%s) is %s, the deviations file says %s\n  expected %v\n  goern    %v", index, check.Kind, level, deviation.Level, expected, observed)
				}
			}
		})
	}
	if tester.Failed() || os.Getenv("GOERN_JOERN_TESTS_OUT") == "" {
		if !tester.Failed() {
			for key := range deviations {
				if !used[key] {
					tester.Errorf("deviation %q does not match any check", key)
				}
			}
		}
	}
	if out := os.Getenv("GOERN_JOERN_TESTS_OUT"); out != "" {
		sort.Slice(records, func(i, j int) bool {
			if records[i].ID != records[j].ID {
				return records[i].ID < records[j].ID
			}
			return records[i].Check < records[j].Check
		})
		data, _ := json.MarshalIndent(records, "", " ")
		if err := os.WriteFile(out, data, 0o644); err != nil {
			tester.Error(err)
		}
	}
}

// translateSemantics turns the FlowSemantic expressions of Joern's test fixtures into Goern rule-file entries
// when they only use (from, to) positional mappings. Rules with named-argument mappings, `-1`-based named
// mappings and PassThroughMapping have no counterpart in Goern's rule files: they are dropped and `dropped` is
// reported, and a test that then disagrees is recorded as unsupported. A test with no usable rule at all but
// custom semantics is reported as not translatable.
func translateSemantics(text string) (set *joernSemantics, dropped bool, ok bool) {
	if strings.Contains(text, "PassThroughMapping") || strings.Contains(text, "FlowMapping(-1") || strings.Contains(text, `"A"`) {
		return nil, true, false
	}
	var functions []semantics.Function
	noArgumentAssumption := false
	switch {
	case strings.HasPrefix(text, "NilSemantics()"):
		// no summary for anything and no cross-taint: an empty rule for every external name
		functions = append(functions, semantics.Function{Name: ".*", Regex: true, Flows: []semantics.Flow{}})
		noArgumentAssumption = true
	case strings.HasPrefix(text, "NoCrossTaintSemantics"):
		// Joern limits it by `where(_.fullName.contains(...))`; Goern's switch is global
		noArgumentAssumption = true
		dropped = true
	case text == "NoSemantics" || text == "DefaultSemantics()":
		return &joernSemantics{}, false, true
	}
	for _, match := range regexp.MustCompile(`NilSemantics\.where\(List\("([^"]+)"\)\)`).FindAllStringSubmatch(text, -1) {
		functions = append(functions, semantics.Function{Name: unqualified(match[1]), Flows: []semantics.Flow{}})
	}
	for _, match := range regexp.MustCompile(`FlowSemantic\("([^"]+)",\s*List\(FlowMapping\((\d+),\s*(\d+)\)\)\)`).FindAllStringSubmatch(text, -1) {
		from, _ := strconv.Atoi(match[2])
		to, _ := strconv.Atoi(match[3])
		functions = append(functions, semantics.Function{Name: unqualified(match[1]), Flows: []semantics.Flow{{From: int32(from), To: int32(to)}}})
	}
	tuple := regexp.MustCompile(`\((\d+),\s*(\d+)\)`)
	for _, match := range regexp.MustCompile(`FlowSemantic\s*\.from\(\s*"((?:[^"\\]|\\.)*)",\s*List\(((?:\([^()]*\),?\s*)+)\)(,\s*regex\s*=\s*true)?\s*\)`).FindAllStringSubmatch(text, -1) {
		if strings.Contains(match[2], `"`) {
			dropped = true
			continue
		}
		var flows []semantics.Flow
		for _, pair := range tuple.FindAllStringSubmatch(match[2], -1) {
			from, _ := strconv.Atoi(pair[1])
			to, _ := strconv.Atoi(pair[2])
			flows = append(flows, semantics.Flow{From: int32(from), To: int32(to)})
		}
		functions = append(functions, semantics.Function{Name: strings.ReplaceAll(match[1], `\\`, `\`), Regex: match[3] != "", Flows: flows})
	}
	if !strings.HasPrefix(text, "NilSemantics()") && strings.Count(text, "FlowSemantic") > len(functions) {
		dropped = true
	}
	if len(functions) == 0 && !noArgumentAssumption {
		return nil, dropped, false
	}
	return &joernSemantics{Functions: functions, NoArgumentAssumption: noArgumentAssumption}, dropped, true
}

// unqualified turns pysrc2cpg's full name of an imported or module-level function ("helpers.py:<module>.foo")
// into the name Goern matches rules by: Goern does no type recovery, so the call of an imported function has no
// full name and a rule can only match its unqualified name.
func unqualified(name string) string {
	if position := strings.LastIndex(name, ":<module>."); position >= 0 {
		return name[position+len(":<module>."):]
	}
	return name
}
