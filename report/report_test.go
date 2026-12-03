package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/advisory"
	"goern/deps"
)

const directTree = `runtimeClasspath - Runtime classpath of source set 'main'.
+--- org.springframework.boot:spring-boot-starter-web:2.5.0
\--- org.apache.logging.log4j:log4j-core:2.14.1
     \--- org.apache.logging.log4j:log4j-api:2.14.1
`

const forcedTree = `runtimeClasspath - Runtime classpath of source set 'main'.
+--- org.springframework.boot:spring-boot-starter-log4j2:3.5.0
|    \--- org.apache.logging.log4j:log4j-core:2.25.4 -> 2.14.1
`

const forcedInsight = `org.apache.logging.log4j:log4j-core:2.14.1
   Selection reasons:
      - Forced

org.apache.logging.log4j:log4j-core:2.25.4 -> 2.14.1
\--- org.springframework.boot:spring-boot-starter-log4j2:3.5.0
     \--- runtimeClasspath
`

func spec() Spec {
	return Spec{CVE: "CVE-2021-44228", Component: Component{Group: "org.apache.logging.log4j", Artifact: "log4j-core"}}
}

func advisories(tester *testing.T) []advisory.Advisory {
	tester.Helper()
	loaded, err := advisory.Load("../advisory/testdata")
	if err != nil {
		tester.Fatal(err)
	}
	return loaded
}

func parse(tester *testing.T, kind deps.Kind, name, text string) deps.Inventory {
	tester.Helper()
	inventory, err := deps.Parse(kind, name, []byte(text))
	if err != nil {
		tester.Fatal(err)
	}
	return inventory
}

func TestDirectAffected(tester *testing.T) {
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "deps.txt", directTree)}, advisories(tester), nil)
	if !section.Present || section.Relationship != "DIRECT" || section.ResolvedVersion != "2.14.1" || section.Evidence != "resolved" ||
		section.Affected != "yes" || section.MatchedRange != "[2.13.0,2.15.0)" || strings.Join(section.FixedVersions, ",") != "2.3.1,2.12.2,2.15.0" || section.AdvisoryID != "GHSA-jfh8-c2jp-5v3q" {
		tester.Fatalf("direct: %+v", section)
	}
}

func TestTransitiveForcedAffected(tester *testing.T) {
	section := Dependencies(spec(), []deps.Inventory{
		parse(tester, deps.KindGradleTree, "tree.txt", forcedTree), parse(tester, deps.KindGradleInsight, "insight.txt", forcedInsight),
	}, advisories(tester), nil)
	if section.Relationship != "TRANSITIVE" || section.ResolvedVersion != "2.14.1" || section.RequestedVersion != "2.25.4" || section.Affected != "yes" ||
		!strings.Contains(section.SelectionReason, "Forced") || strings.Join(section.Path, " > ") != "org.springframework.boot:spring-boot-starter-log4j2" {
		tester.Fatalf("forced: %+v", section)
	}
}

func TestFixedVersionNotAffected(tester *testing.T) {
	tree := strings.ReplaceAll(directTree, "2.14.1", "2.17.0")
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "deps.txt", tree)}, advisories(tester), nil)
	if section.Affected != "no" || section.ResolvedVersion != "2.17.0" || section.MatchedRange != "" {
		tester.Fatalf("fixed: %+v", section)
	}
}

func TestComponentAbsentSaysSo(tester *testing.T) {
	tree := "runtimeClasspath - x\n+--- org.example:other:1.0\n"
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "deps.txt", tree)}, advisories(tester), nil)
	if section.Present || section.Relationship != "NOT_FOUND" || section.Affected != "unknown" || !strings.Contains(strings.ToLower(section.Summary), "not found") {
		tester.Fatalf("absent: %+v", section)
	}
}

func TestStaticOnlyIsDeclaredWithWarning(tester *testing.T) {
	build := "dependencies {\n  implementation 'org.apache.logging.log4j:log4j-core:2.14.1'\n}\nconfigurations.all { resolutionStrategy { force 'org.apache.logging.log4j:log4j-core:2.17.1' } }\n"
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindStaticBuild, "build.gradle", build)}, advisories(tester), nil)
	if section.Evidence != "declared" || !strings.HasPrefix(section.ResolvedVersion, "UNKNOWN") || section.Affected != "unknown" {
		tester.Fatalf("static: %+v", section)
	}
	warnings := strings.ToLower(strings.Join(section.Warnings, "\n"))
	if !strings.Contains(warnings, "resolved version is unknown") || !strings.Contains(warnings, "resolutionstrategy") {
		tester.Fatalf("warnings: %v", section.Warnings)
	}
}

func TestDeclaredAffectedStaysUnresolved(tester *testing.T) {
	build := "dependencies { implementation 'org.apache.logging.log4j:log4j-core:2.14.1' }\n"
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindStaticBuild, "build.gradle", build)}, advisories(tester), nil)
	if section.Affected != "yes-declared" || section.Evidence != "declared" || section.RequestedVersion != "2.14.1" {
		tester.Fatalf("declared affected: %+v", section)
	}
}

func TestNoAdvisoryIsNotSafe(tester *testing.T) {
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "deps.txt", directTree)}, nil, nil)
	if section.Affected != "unknown" || !strings.Contains(section.AdvisoryNote, "no advisory") {
		tester.Fatalf("no advisory: %+v", section)
	}
}

func TestVulnerableMethodsAgainstJar(tester *testing.T) {
	root := tester.TempDir()
	dir := filepath.Join(root, "modules-2", "files-2.1", "org.apache.logging.log4j", "log4j-core", "2.14.1", "hash")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "log4j-core-2.14.1.jar"), []byte("not a zip"), 0o600)
	withMethods := spec()
	withMethods.VulnerableMethods = []VulnerableMethod{{Class: "org.apache.logging.log4j.core.lookup.JndiLookup", Method: "lookup"}}
	inventory := []deps.Inventory{parse(tester, deps.KindGradleTree, "deps.txt", directTree)}
	section := Dependencies(withMethods, inventory, advisories(tester), []string{root})
	if len(section.Methods) != 1 || section.Methods[0].Status != "jar unreadable" {
		tester.Fatalf("a broken jar is reported, not hidden: %+v", section.Methods)
	}
	missing := Dependencies(withMethods, inventory, advisories(tester), []string{tester.TempDir()})
	if missing.Methods[0].Status != "jar not found" {
		tester.Fatalf("jar not found must say so: %+v", missing.Methods)
	}
	unchecked := Dependencies(withMethods, inventory, advisories(tester), nil)
	if !strings.HasPrefix(unchecked.Methods[0].Status, "not checked") {
		tester.Fatalf("no jar root: %+v", unchecked.Methods)
	}
}

func TestSpecFormatsAndValidation(tester *testing.T) {
	jsonSpec := `{"cve":"CVE-1","component":{"group":"g","artifact":"a"},"vulnerable_methods":[{"class":"p.C","method":"m"}],
	 "sources":[{"kind":"METHOD_PARAMETER_IN","code_regex":"@RequestBody"}],"sinks":[{"full_name_regex":"org\\.x\\.Log.*:.*","label":"log"}],"flow":{"max_paths":7}}`
	yamlSpec := "cve: CVE-1\ncomponent: {group: g, artifact: a}\nsources:\n  - {kind: CALL, name: getParameter}\nsinks:\n  - {full_name_regex: 'x.*', label: log}\nflow: {max_paths: 7}\n"
	fromJSON, err := ParseSpec("s.json", []byte(jsonSpec))
	if err != nil || fromJSON.Flow.MaxPaths != 7 || fromJSON.Sinks[0].Label != "log" || fromJSON.VulnerableMethods[0].Method != "m" {
		tester.Fatalf("json: %+v %v", fromJSON, err)
	}
	fromYAML, err := ParseSpec("s.yaml", []byte(yamlSpec))
	if err != nil || fromYAML.Flow.MaxPaths != 7 || fromYAML.Sources[0].Name != "getParameter" {
		tester.Fatalf("yaml: %+v %v", fromYAML, err)
	}
	for name, text := range map[string]string{
		"unknown field": `{"cve":"C","component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"x","label":"l"}],"sources":[{"kind":"CALL","name":"n"}],"bogus":1}`,
		"no cve":        `{"component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"x","label":"l"}],"sources":[{"kind":"CALL","name":"n"}]}`,
		"bad regex":     `{"cve":"C","component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"(","label":"l"}],"sources":[{"kind":"CALL","name":"n"}]}`,
		"bad kind":      `{"cve":"C","component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"x","label":"l"}],"sources":[{"kind":"NOPE","name":"n"}]}`,
		"empty source":  `{"cve":"C","component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"x","label":"l"}],"sources":[{"kind":"CALL"}]}`,
		"no sinks":      `{"cve":"C","component":{"group":"g","artifact":"a"},"sources":[{"kind":"CALL","name":"n"}]}`,
		"bad budget":    `{"cve":"C","component":{"group":"g","artifact":"a"},"sinks":[{"full_name_regex":"x","label":"l"}],"sources":[{"kind":"CALL","name":"n"}],"flow":{"max_paths":-1}}`,
	} {
		if _, err := ParseSpec("s.json", []byte(text)); err == nil {
			tester.Errorf("%s must be rejected", name)
		}
	}
	if _, err := ParseSpec("s.txt", []byte(jsonSpec)); err == nil {
		tester.Error("unknown extension must be rejected")
	}
}

func TestShippedLog4ShellSpecLoads(tester *testing.T) {
	loaded, err := LoadSpec("../specs/log4shell.json")
	if err != nil {
		tester.Fatal(err)
	}
	if loaded.CVE != "CVE-2021-44228" || loaded.Component.Artifact != "log4j-core" || len(loaded.Sinks) == 0 || len(loaded.Sources) < 2 {
		tester.Fatalf("spec: %+v", loaded)
	}
	servlet := false
	for _, source := range loaded.Sources {
		servlet = servlet || (source.Kind == "CALL" && strings.Contains(source.Name+source.CodeRegex, "getParameter"))
	}
	if !servlet {
		tester.Fatal("the shipped spec carries the servlet call-result source example (gap G8)")
	}
}

func TestWriteTextKeepsMultiLineCodeOnOneLine(tester *testing.T) {
	flow := FlowSection{Sources: []Line{{File: "A.java", Line: 3, Code: "List<X>\n            input", Evidence: "cpg-syntactic"}}}
	var out strings.Builder
	if err := New(Spec{CVE: "CVE-1"}, DependencySection{}, flow).WriteText(&out); err != nil {
		tester.Fatal(err)
	}
	if !strings.Contains(out.String(), "SOURCE | A.java | line=3 | List<X> input | evidence=cpg-syntactic\n") {
		tester.Errorf("source line was not collapsed:\n%s", out.String())
	}
}

func truncatedFlow() FlowSection {
	yes := true
	return FlowSection{
		Sources:       []Line{{File: "A.java", Line: 3, Code: "x", Evidence: "cpg-syntactic"}},
		SinkCalls:     []Line{},
		SinkArguments: []Line{{File: "A.java", Line: 9, Code: "x", Evidence: "cpg-resolved", Label: "a", FlowTruncated: &yes, Reachable: &yes}},
		Sinks: []SinkSummary{
			{Label: "a", Calls: 1, Arguments: 1, Reachable: 1, Truncated: true, TruncationReasons: []string{"states"}, ReachableStatus: "lower_bound"},
			{Label: "b", Calls: 1, Arguments: 1, Reachable: 0, Truncated: true, TruncationReasons: []string{"paths", "deadline"}, ReachableStatus: "not_established"},
			{Label: "c", Calls: 1, Arguments: 1, Reachable: 0},
		},
		Reachable: 1, SourceSinkPair: 1, Truncated: true, ReachableStatus: "lower_bound",
		Truncation: &Truncation{Reasons: []string{"deadline", "paths", "states"}, TruncatedQueries: 2, Queries: 3},
	}
}

func TestWriteTextMarksTruncatedCountsAsLowerBounds(tester *testing.T) {
	var out strings.Builder
	if err := New(Spec{CVE: "CVE-1"}, DependencySection{}, truncatedFlow()).WriteText(&out); err != nil {
		tester.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"SOURCE_TO_APPLICATION_SINK_REACHABLE_A: 1 (LOWER BOUND: flow search truncated by max_states)\n",
		"SOURCE_TO_APPLICATION_SINK_REACHABLE_B: NOT ESTABLISHED (flow search truncated by max_paths, deadline; no path reported before the bound)\n",
		"SOURCE_TO_APPLICATION_SINK_REACHABLE_C: 0\n",
		"SOURCE_TO_APPLICATION_SINK_REACHABLE: 1 (LOWER BOUND: flow search truncated by max_states, max_paths, deadline)\n",
		"SOURCE_SINK_PAIRS: 1 (LOWER BOUND)\n",
		"TRUNCATION: 2 of 3 flow queries truncated; bounds hit: deadline, max_paths, max_states; raise flow.max_paths and flow.max_states in the spec, and --timeout\n",
	} {
		if !strings.Contains(text, want) {
			tester.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestWriteTextUntruncatedHasNoMarkers(tester *testing.T) {
	flow := truncatedFlow()
	flow.Truncated, flow.Truncation, flow.ReachableStatus = false, nil, ""
	flow.Sinks = []SinkSummary{{Label: "a", Calls: 1, Arguments: 1, Reachable: 1}}
	var out strings.Builder
	if err := New(Spec{CVE: "CVE-1"}, DependencySection{}, flow).WriteText(&out); err != nil {
		tester.Fatal(err)
	}
	for _, not := range []string{"LOWER BOUND", "NOT ESTABLISHED", "TRUNCATION:"} {
		if strings.Contains(out.String(), not) {
			tester.Errorf("untruncated report must not contain %q:\n%s", not, out.String())
		}
	}
	data, err := json.Marshal(flow)
	if err != nil || strings.Contains(string(data), "truncation") || strings.Contains(string(data), "reachable_status") {
		tester.Errorf("untruncated json gained fields: %s %v", data, err)
	}
}

func TestBindingFlowIsNotEstablishedWhenTruncated(tester *testing.T) {
	withBinding := Spec{CVE: "C", Sinks: []Sink{{Label: "facade", RequiresBinding: []string{"g:a"}}}}
	flow := FlowSection{Sinks: []SinkSummary{{Label: "facade", Reachable: 0, Truncated: true, TruncationReasons: []string{"states"}, ReachableStatus: "not_established"}}}
	lines := reachLines(withBinding, DependencySection{}, flow)
	if len(lines) != 1 || lines[0].Status != "not established" || !strings.Contains(lines[0].Detail, "truncated") {
		tester.Fatalf("a truncated 0 is not 'not applicable': %+v", lines)
	}
}

func TestWriteTextSaysUnlabelledTotalsLeaveOutBindingConditionalSinks(tester *testing.T) {
	flow := FlowSection{Sinks: []SinkSummary{
		{Label: "facade", RequiresBinding: []string{"g:binding"}, Calls: 3, Arguments: 4, Reachable: 1},
		{Label: "quiet", RequiresBinding: []string{"g:other"}},
	}}
	var out strings.Builder
	if err := New(Spec{CVE: "CVE-1"}, DependencySection{}, flow).WriteText(&out); err != nil {
		tester.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "NOTE: the unlabelled totals above leave out sink facade (needs a binding: g:binding)") {
		tester.Errorf("missing note:\n%s", text)
	}
	if strings.Contains(text, "leave out sink quiet") {
		tester.Errorf("a conditional sink without calls needs no note:\n%s", text)
	}
}
