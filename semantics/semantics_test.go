package semantics_test

import (
	"goern/semantics"
	"strings"
	"testing"
)

func TestJSONYAMLAndValidation(tester *testing.T) {
	jsonText := `{"version":1,"functions":[{"name":"decode","flows":[{"from":1,"to":-1}]},{"name":"clean","flows":[]}]}`
	yamlText := "version: 1\nfunctions:\n  - name: decode\n    flows: [{from: 1, to: -1}]\n  - name: clean\n    flows: []\n"
	left, err := semantics.Load(strings.NewReader(jsonText), "json")
	if err != nil {
		tester.Fatal(err)
	}
	right, err := semantics.Load(strings.NewReader(yamlText), "yaml")
	if err != nil {
		tester.Fatal(err)
	}
	if left.Digest() != right.Digest() {
		tester.Fatal("equivalent rules have different digest")
	}
	flows, ok := left.Match("package.decode", "decode")
	if !ok || len(flows) != 1 || flows[0].From != 1 {
		tester.Fatal("missing flow")
	}
	flows, ok = left.Match("", "clean")
	if !ok || len(flows) != 0 {
		tester.Fatal("empty rule lost")
	}
	for _, text := range []string{`{"version":2}`, `{"version":1,"other":1}`, `{"version":1} {}`, `{"version":1,"functions":[{"name":"bad","flows":[{"from":1,"to":257}]}]}`, `{"version":1,"functions":[{"name":"bad","flows":[{"from":1,"to":-2}]}]}`, `{"version":1,"functions":[{"name":"bad","flows":[{"from":-3,"to":0}]}]}`, `{"version":1,"functions":[{"name":"[","regex":true}]}`} {
		if _, err := semantics.Load(strings.NewReader(text), "json"); err == nil {
			tester.Fatalf("accepted %s", text)
		}
	}
	for _, text := range []string{"version: 1\nother: true\n", "version: 1\nfunctions: &anchor []\n", "version: 1\n---\nversion: 1\n"} {
		if _, err := semantics.Load(strings.NewReader(text), "yaml"); err == nil {
			tester.Fatalf("accepted %s", text)
		}
	}
}

func TestArgumentToArgumentFlowsAndTheBuiltInMutators(tester *testing.T) {
	text := `{"version":1,"functions":[{"name":"store","flows":[{"from":1,"to":0},{"from":-2,"to":2}]}]}`
	set, err := semantics.Load(strings.NewReader(text), "json")
	if err != nil {
		tester.Fatal(err)
	}
	flows, ok := set.Match("", "store")
	if !ok || len(flows) != 2 || flows[0].To != 0 || flows[1].From != semantics.AnyArgument {
		tester.Fatalf("flows=%v", flows)
	}
	defaults := semantics.Defaults()
	if defaults.Digest() == "none" {
		tester.Fatal("built-in set has no digest")
	}
	for name, want := range map[string]semantics.Flow{"append": {From: semantics.AnyArgument, To: 0}, "insert": {From: 2, To: 0}, "extend": {From: semantics.AnyArgument, To: 0}} {
		flows, ok := defaults.Match("", name)
		if !ok || len(flows) == 0 || flows[0] != want {
			tester.Fatalf("%s: flows=%v ok=%v", name, flows, ok)
		}
	}
	if _, ok := defaults.Match("", "frobnicate"); ok {
		tester.Fatal("unknown method matched")
	}
}
