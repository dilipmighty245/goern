//go:build cgo

package passes_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/passes"
)

// jsCallees are the names of the functions that the call of a name on a line reaches, sorted.
func jsCallees(store *graph.Graph, name string, line uint32) []string {
	var result []string
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if store.String(call, schema.Name) != name || store.Uint(call, schema.LineNumber) != line {
			continue
		}
		cursor := store.Out(call, schema.CallEdge)
		for cursor.Next() {
			result = append(result, store.String(cursor.Node(), schema.Name))
		}
	}
	sort.Strings(result)
	return result
}

// jsRefLine is the line and kind of the declaration the identifier of a name on a line refers to.
func jsRefLine(tester testing.TB, store *graph.Graph, name string, line uint32) (uint32, schema.NodeKind) {
	tester.Helper()
	first, end := store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) != name || store.Uint(node, schema.LineNumber) != line {
			continue
		}
		cursor := store.Out(node, schema.Ref)
		if cursor.Next() {
			declaration := cursor.Node()
			return store.Uint(declaration, schema.LineNumber), store.NodeKind(declaration)
		}
	}
	tester.Fatalf("identifier %s on line %d has no REF", name, line)
	return 0, 0
}

func TestJavaScriptRefsFollowTheScopes(tester *testing.T) {
	store, _ := analyzeJS(tester, []sourceFile{{"a.js", "var top = 1;\n" + // 1
		"function f(p) {\n" + // 2
		"    var local = p;\n" + // 3
		"    var inner = function () {\n" + // 4
		"        return local + p + top;\n" + // 5
		"    };\n" +
		"    return later + inner();\n" + // 7
		"    var later = 2;\n" + // 8
		"}\n"}})
	for _, test := range []struct {
		name     string
		line     uint32
		wantLine uint32
		kind     schema.NodeKind
	}{
		{"p", 3, 2, schema.MethodParameterIn},
		{"local", 5, 3, schema.Local},
		{"p", 5, 2, schema.MethodParameterIn},
		{"top", 5, 1, schema.Local},
		{"later", 7, 8, schema.Local},
	} {
		line, kind := jsRefLine(tester, store, test.name, test.line)
		if line != test.wantLine || kind != test.kind {
			tester.Errorf("%s on line %d refers to a %v on line %d, want a %v on line %d", test.name, test.line, kind, line, test.kind, test.wantLine)
		}
	}
}

func TestJavaScriptCallsResolveByName(tester *testing.T) {
	store, report := analyzeJS(tester, []sourceFile{
		{"a.js", "function plain() { return 1; }\nclass Box {\n  constructor(v) { this.v = v; }\n  get() { return this.v; }\n}\n"},
		{"use.js", "var handler = function () { return 2; };\n" + // 1
			"function use(b) {\n" + // 2
			"    plain();\n" + // 3
			"    handler();\n" + // 4
			"    b.get();\n" + // 5
			"    new Box(1);\n" + // 6
			"    require('x');\n" + // 7
			"    lib.run();\n" + // 8
			"}\n"},
	})
	for _, test := range []struct {
		name string
		line uint32
		want []string
	}{
		{"plain", 3, []string{"plain"}},
		{"handler", 4, []string{"<lambda>0"}},
		{"get", 5, []string{"get"}},
		{"<operator>.new", 6, []string{"<init>"}},
		{"require", 7, nil},
		{"run", 8, nil},
	} {
		got := jsCallees(store, test.name, test.line)
		if len(got) != len(test.want) || (len(got) > 0 && !strings.HasPrefix(got[0], strings.TrimSuffix(test.want[0], "0"))) {
			tester.Errorf("%s on line %d reaches %v, want %v", test.name, test.line, got, test.want)
		}
	}
	if report.UnresolvedCalls < 2 {
		tester.Errorf("require and lib.run are unresolved calls, report: %+v", report)
	}
}

func TestJavaScriptCandidateCapLeavesACommonNameUnresolved(tester *testing.T) {
	var files []sourceFile
	for i := 0; i < 10; i++ {
		files = append(files, sourceFile{fmt.Sprintf("m%d.js", i), "function size() { return 1; }\n"})
	}
	files = append(files, sourceFile{"use.js", "function f() {\n    size();\n}\n"})
	store, report := analyzeJS(tester, files)
	if got := jsCallees(store, "size", 2); len(got) != 0 || report.CandidateCapHits == 0 {
		tester.Fatalf("a name with 10 functions reaches %v, cap hits %d", got, report.CandidateCapHits)
	}
	store, _ = analyzeJSWith(tester, files, passes.Options{MaxCandidates: 16})
	if got := jsCallees(store, "size", 2); len(got) != 10 {
		tester.Fatalf("with a cap of 16 the call reaches %d functions", len(got))
	}
}

func TestJavaScriptRunsAreDeterministicAndNameTheLinker(tester *testing.T) {
	code := jsCases[len(jsCases)-6].code
	var reports []string
	for i := 0; i < 2; i++ {
		store, report := analyzeJS(tester, []sourceFile{{"a.js", code}})
		report.Limitations = nil
		reports = append(reports, fmt.Sprintf("%+v %+v", report, store.Stats()))
	}
	if reports[0] != reports[1] {
		tester.Fatalf("two runs differ:\n%s\n%s", reports[0], reports[1])
	}
	store, report := analyzeJS(tester, []sourceFile{{"a.js", "function f() { }\n"}})
	provenance, err := passes.ReadProvenance(store)
	if err != nil {
		tester.Fatal(err)
	}
	if provenance.Report.Language != "JSSRC" || report.Language != "JSSRC" || provenance.Passes[0] != "js-linker" {
		tester.Fatalf("provenance: %+v", provenance)
	}
}

// cfgSuccessors are the lines of the nodes that the nodes of a code on a line flow to.
func jsFlowLines(store *graph.Graph, from string, line uint32) []uint32 {
	var result []uint32
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if store.String(call, schema.Name) != from || store.Uint(call, schema.LineNumber) != line {
			continue
		}
		cursor := store.Out(call, schema.CFG)
		for cursor.Next() {
			result = append(result, store.Uint(cursor.Node(), schema.LineNumber))
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result
}

func TestJavaScriptSwitchJumpsToEveryCase(tester *testing.T) {
	store, _ := analyzeJS(tester, []sourceFile{{"a.js", "function f(n) {\n" + // 1
		"    switch (n) {\n" + // 2
		"    case 1:\n" + // 3
		"        one();\n" + // 4
		"        break;\n" + // 5
		"    case 2:\n" + // 6
		"        two();\n" + // 7
		"    default:\n" + // 8
		"        other();\n" + // 9
		"    }\n" + // 10
		"}\n"}})
	if got := jsFlowLines(store, "two", 7); len(got) != 1 || got[0] != 8 {
		tester.Errorf("two() flows to %v, want the default on line 8", got)
	}
	if got := jsFlowLines(store, "one", 4); len(got) == 0 {
		tester.Errorf("one() has no successor")
	}
}

// jsMethodFiles are the files of the functions that the call of a name on a line of a file reaches.
func jsCalleeFiles(store *graph.Graph, file, name string, line uint32) []string {
	var result []string
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if store.String(call, schema.Name) != name || store.Uint(call, schema.LineNumber) != line || !strings.HasSuffix(store.String(call, schema.Filename), file) {
			continue
		}
		cursor := store.Out(call, schema.CallEdge)
		for cursor.Next() {
			result = append(result, store.String(cursor.Node(), schema.Filename))
		}
	}
	sort.Strings(result)
	return result
}

func TestJavaScriptModulesRestrictTheCallees(tester *testing.T) {
	store, _ := analyzeJS(tester, []sourceFile{
		{"lib/a.js", "function run() {}\nfunction other() {}\nmodule.exports = { run, other };\n"},
		{"lib/b.js", "function run() {}\nfunction other() {}\n"},
		{"lib/index.js", "function boot() {}\n"},
		{"main.js", "import { run as go } from './lib/a';\n" + // 1
			"import * as b from './lib/b.js';\n" + // 2
			"import boot from './lib';\n" + // 3
			"import { run } from 'a-package';\n" + // 4
			"const { other } = require('./lib/a');\n" + // 5
			"const lib = require('./lib/b');\n" + // 6
			"go();\n" + // 7
			"b.run();\n" + // 8
			"boot();\n" + // 9
			"run();\n" + // 10
			"other();\n" + // 11
			"lib.other();\n" + // 12
			"require('./lib/a').run();\n" + // 13
			"function local() {}\nlocal();\n"}, // 14, 15
	})
	for _, test := range []struct {
		name string
		line uint32
		want []string
	}{
		{"go", 7, []string{"lib/a.js"}},
		{"run", 8, []string{"lib/b.js"}},
		{"boot", 9, []string{"lib/index.js"}},
		{"run", 10, nil},
		{"other", 11, []string{"lib/a.js"}},
		{"other", 12, []string{"lib/b.js"}},
		{"run", 13, []string{"lib/a.js"}},
		{"local", 15, []string{"main.js"}},
	} {
		got := jsCalleeFiles(store, "main.js", test.name, test.line)
		for i := range got {
			got[i] = strings.TrimPrefix(got[i], "./")
		}
		if fmt.Sprint(got) != fmt.Sprint(test.want) {
			tester.Errorf("%s on line %d reaches %v, want %v", test.name, test.line, got, test.want)
		}
	}
}
