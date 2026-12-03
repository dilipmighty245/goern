package report

import (
	"strings"
	"testing"

	"goern/deps"
)

func slf4jSpec() Spec {
	loaded := spec()
	loaded.Sinks = []Sink{
		{FullNameRegex: "org[.]apache[.]logging[.]log4j.*[.]info:.*", Label: "log4j-logger"},
		{FullNameRegex: "org[.]slf4j[.]Logger[.]info:.*", Label: "slf4j-facade", RequiresBinding: []string{"org.apache.logging.log4j:log4j-slf4j-impl", "org.apache.logging.log4j:log4j-slf4j2-impl"}},
	}
	return loaded
}

const bindingTree = `runtimeClasspath - Runtime classpath of source set 'main'.
+--- org.springframework.boot:spring-boot-starter-web:2.5.0
\--- org.apache.logging.log4j:log4j-slf4j-impl:2.17.0 -> 2.17.1
`

const logbackTree = `runtimeClasspath - Runtime classpath of source set 'main'.
+--- org.springframework.boot:spring-boot-starter-web:2.5.0
|    \--- ch.qos.logback:logback-classic:1.2.3
\--- org.apache.logging.log4j:log4j-to-slf4j:2.14.1
     \--- org.apache.logging.log4j:log4j-api:2.14.1
`

func bindingFor(tester *testing.T, inventories ...deps.Inventory) BindingLine {
	tester.Helper()
	section := Dependencies(slf4jSpec(), inventories, nil, nil)
	if len(section.Bindings) != 1 || section.Bindings[0].Label != "slf4j-facade" {
		tester.Fatalf("one binding line for the one conditional sink: %+v", section.Bindings)
	}
	return section.Bindings[0]
}

func TestBindingEvidence(tester *testing.T) {
	staticBuild := parse(tester, deps.KindStaticBuild, "build.gradle", "dependencies { runtimeOnly 'org.apache.logging.log4j:log4j-slf4j-impl:2.17.1' }\n")
	cases := []struct {
		name        string
		inventories []deps.Inventory
		status      string
		version     string
		reasonHas   string
	}{
		{"present in a resolved tree", []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", bindingTree)}, "present", "2.17.1", ""},
		{"absent with a full runtime tree", []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", directTree)}, "absent-in-input", "", "complete"},
		{"log4j-to-slf4j alone is not evidence", []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", logbackTree)}, "absent-in-input", "", "complete"},
		{"static build read is incomplete", []deps.Inventory{parse(tester, deps.KindStaticBuild, "build.gradle", "dependencies { implementation 'org.springframework.boot:spring-boot-starter-web:2.5.0' }\n")}, "unknown", "", "static"},
		{"static build that declares the binding is still unknown", []deps.Inventory{staticBuild}, "unknown", "", "declared"},
		{"no dependency input", nil, "unknown", "", "no dependency input"},
		{"compile classpath tree cannot show runtime-only bindings", []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", strings.ReplaceAll(directTree, "runtimeClasspath", "compileClasspath"))}, "unknown", "", "runtime"},
		{"insight output is not the whole tree", []deps.Inventory{parse(tester, deps.KindGradleInsight, "insight.txt", forcedInsight)}, "unknown", "", "complete"},
		{"binding only in a test configuration", []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", strings.Replace(bindingTree, "runtimeClasspath", "testRuntimeClasspath", 1))}, "unknown", "", "test"},
	}
	for _, current := range cases {
		line := bindingFor(tester, current.inventories...)
		if line.Status != current.status || (current.version != "" && (len(line.Found) != 1 || line.Found[0].Version != current.version)) ||
			!strings.Contains(strings.ToLower(line.Reason), current.reasonHas) {
			tester.Errorf("%s: %+v", current.name, line)
		}
	}
}

func TestBindingEvidenceAbsentWithoutRequirement(tester *testing.T) {
	section := Dependencies(spec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", directTree)}, nil, nil)
	if len(section.Bindings) != 0 {
		tester.Fatalf("a spec without requires_binding has no binding lines: %+v", section.Bindings)
	}
}

func reach(label string, reachable int) FlowSection {
	return FlowSection{Sinks: []SinkSummary{{Label: label, RequiresBinding: []string{"x:y"}, Calls: 1, Arguments: 1, Reachable: reachable}}}
}

func TestFacadeReachEstablishment(tester *testing.T) {
	presentDeps := Dependencies(slf4jSpec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", bindingTree)}, nil, nil)
	absentDeps := Dependencies(slf4jSpec(), []deps.Inventory{parse(tester, deps.KindGradleTree, "tree.txt", logbackTree)}, nil, nil)
	unknownDeps := Dependencies(slf4jSpec(), nil, nil, nil)
	cases := []struct {
		name     string
		section  DependencySection
		reach    int
		contains string
	}{
		{"present", presentDeps, 2, "SLF4J_FLOWS_REACH_LOG4J: possible (binding org.apache.logging.log4j:log4j-slf4j-impl:2.17.1 present; log4j configuration not checked)\n"},
		{"absent", absentDeps, 2, "SLF4J_FLOWS_REACH_LOG4J: not established"},
		{"unknown", unknownDeps, 2, "SLF4J_FLOWS_REACH_LOG4J: not established"},
		{"no reachable flow", presentDeps, 0, "SLF4J_FLOWS_REACH_LOG4J: not applicable"},
	}
	for _, current := range cases {
		var out strings.Builder
		report := New(slf4jSpec(), current.section, reach("slf4j-facade", current.reach))
		if err := report.WriteText(&out); err != nil {
			tester.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, current.contains) || !strings.Contains(text, "VERDICT: REVIEW\n") ||
			!strings.Contains(text, "BINDING_EVIDENCE_SLF4J_FACADE: ") || !strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE_SLF4J_FACADE: ") {
			tester.Errorf("%s:\n%s", current.name, text)
		}
		if current.name != "present" && strings.Contains(text, "possible") {
			tester.Errorf("%s must not say possible:\n%s", current.name, text)
		}
	}
}

func TestSinkRequiresBindingValidation(tester *testing.T) {
	base := func(binding string) string {
		return `{"cve":"C","component":{"group":"g","artifact":"a"},"sources":[{"kind":"CALL","name":"n"}],"sinks":[{"full_name_regex":"x","label":"l","requires_binding":` + binding + `}]}`
	}
	if parsed, err := ParseSpec("s.json", []byte(base(`["g:a","g:b"]`))); err != nil || len(parsed.Sinks[0].RequiresBinding) != 2 {
		tester.Fatalf("valid: %+v %v", parsed, err)
	}
	many := `["` + strings.Repeat(`g:a","`, 40) + `g:a"]`
	for name, binding := range map[string]string{"empty entry": `["g:a",""]`, "no colon": `["ga"]`, "empty artifact": `["g:"]`, "empty group": `[":a"]`,
		"three parts": `["g:a:1"]`, "too many": many, "wrong type": `"g:a"`, "long": `["g:` + strings.Repeat("a", 300) + `"]`} {
		if _, err := ParseSpec("s.json", []byte(base(binding))); err == nil {
			tester.Errorf("%s must be rejected", name)
		}
	}
	if _, err := ParseSpec("s.yaml", []byte("cve: C\ncomponent: {group: g, artifact: a}\nsources: [{kind: CALL, name: n}]\nsinks: [{full_name_regex: x, label: l, requires_binding: ['g:a']}]\n")); err != nil {
		tester.Errorf("yaml: %v", err)
	}
}

func TestShippedSpecCarriesFacadeSink(tester *testing.T) {
	loaded, err := LoadSpec("../specs/log4shell.json")
	if err != nil {
		tester.Fatal(err)
	}
	var found Sink
	for _, sink := range loaded.Sinks {
		if sink.Label == "slf4j-facade" {
			found = sink
		}
		if sink.Label == "log4j-logger" && len(sink.RequiresBinding) != 0 {
			tester.Error("the log4j logger sink needs no binding")
		}
	}
	if len(found.RequiresBinding) != 2 || !strings.Contains(found.FullNameRegex, "org[.]slf4j[.]Logger") {
		tester.Fatalf("slf4j sink: %+v", found)
	}
}
