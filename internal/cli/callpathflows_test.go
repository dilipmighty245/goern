//go:build cgo

package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func callPathFlowFixture(tester *testing.T) string {
	tester.Helper()
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "Api.java"), `package app;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestParam;
class Symbols {
    static void decode(String label, String value) {}
    static void execute(String value) {}
}
class Api {
    @GetMapping("/alpha") void alpha(@RequestParam String input) {
        shared(input);
        Symbols.execute("constant");
        Symbols.decode("constant", "constant");
    }
    @GetMapping("/beta") void beta(@RequestParam String input) { shared("constant"); }
    @GetMapping("/overwritten") void overwritten(@RequestParam String input) {
        input = "constant";
        Symbols.execute(input);
    }
    @GetMapping("/missing") void missing() { Symbols.execute("constant"); }
    @GetMapping("/accessor") void accessor() { Symbols.execute(readExternal()); }
    String readExternal() { return "fixture"; }
    void shared(String value) { Symbols.decode("label", value); }
}`)
	path := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", path)
	return path
}

func TestCallPathFlowsCorrelateEntryAndArbitrarySinkSymbols(tester *testing.T) {
	path := callPathFlowFixture(tester)
	arguments := []string{"query", "callpaths", path, "--sink-full-name-regex", "app[.]Symbols[.](decode|execute):.*", "--with-flows"}
	output := requireSuccess(tester, arguments...)
	if again := requireSuccess(tester, arguments...); output != again {
		tester.Fatal("flow correlation and ranking must be deterministic")
	}
	records := decodeLines(tester, output)
	summary := records[len(records)-1]
	if summary["flow"].(map[string]any)["paths_with_flows"] != float64(1) {
		tester.Fatalf("only alpha's input reaches a selected argument: %s", output)
	}
	if records[0]["flow"].(map[string]any)["status"] != "flow_found" {
		tester.Fatalf("flow-backed candidates must sort first: %v", records[0])
	}
	seenBeta := false
	for _, record := range records[:len(records)-1] {
		entry := record["entry_point"].(map[string]any)["full_name"].(string)
		flow := record["flow"].(map[string]any)
		steps := record["steps"].([]any)
		if flow["route_verified"] != false {
			tester.Fatalf("entry/sink correlation must not claim verification of the displayed call route: %v", flow)
		}
		switch {
		case strings.Contains(entry, ".beta:"):
			seenBeta = true
			if flow["status"] != "no_flow_found" {
				tester.Fatalf("alpha's flow into the shared sink must not be attributed to beta: %v", record)
			}
		case strings.Contains(entry, ".overwritten:"):
			if flow["status"] != "no_flow_found" {
				tester.Fatalf("overwritten input is not a modeled flow: %v", record)
			}
		case strings.Contains(entry, ".missing:") || strings.Contains(entry, ".accessor:"):
			if flow["status"] != "no_selected_sources" {
				tester.Fatalf("the default annotation selector must not invent sources: %v", record)
			}
		case flow["status"] == "flow_found":
			if len(steps) != 2 || record["status"] != "CANDIDATE" {
				tester.Fatalf("keep candidate status and the helper call: %v", record)
			}
			witness := flow["witnesses"].([]any)[0].(map[string]any)
			if witness["argument_index"] != float64(2) || len(witness["nodes"].([]any)) == 0 {
				tester.Fatalf("show the actual second-argument flow witness: %v", witness)
			}
		}
	}
	if !seenBeta {
		tester.Fatal("the constant-calling handler must remain visible for review")
	}
	text := requireSuccess(tester, append(arguments, "--format", "text")...)
	if !strings.Contains(text, "flow_found") || !strings.Contains(text, "no_flow_found") || !strings.Contains(text, "argument 2") {
		tester.Fatalf("text output must include correlation status and the argument: %s", text)
	}
}

func TestCallPathFlowsSelectorsAndLimits(tester *testing.T) {
	path := callPathFlowFixture(tester)
	base := []string{"query", "callpaths", path, "--sink-full-name-regex", "app[.]Symbols[.](decode|execute):.*", "--with-flows"}
	for _, test := range []struct {
		name, reason string
		flags        []string
	}{
		{"states", "states", []string{"--flow-max-states", "1"}},
		{"paths", "paths", []string{"--flow-max-paths", "1"}},
		{"depth", "path_depth", []string{"--flow-max-depth", "1"}},
		{"scratch", "scratch_bytes", []string{"--flow-scratch-bytes", "1024"}},
		{"deadline", "deadline", []string{"--flow-timeout", "1ns"}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			records := decodeLines(tester, requireSuccess(tester, append(append([]string{}, base...), test.flags...)...))
			flow := records[len(records)-1]["flow"].(map[string]any)
			if flow["truncated"] != true || !slices.Contains(flow["reasons"].([]any), any(test.reason)) {
				tester.Fatalf("flow limits must be explicit: %v", flow)
			}
			for _, record := range records[:len(records)-1] {
				if record["flow"].(map[string]any)["status"] == "no_flow_found" {
					tester.Fatalf("truncated zero must stay not_established: %v", record)
				}
			}
		})
	}
	argumentOne := append(append([]string{}, base...), "--flow-sink-argument", "1")
	records := decodeLines(tester, requireSuccess(tester, argumentOne...))
	if records[len(records)-1]["flow"].(map[string]any)["paths_with_flows"] != float64(0) {
		tester.Fatalf("decode's first argument is constant: %v", records)
	}
	accessor := append(append([]string{}, base...), "--flow-source-kind", "CALL", "--flow-source-name", "readExternal")
	records = decodeLines(tester, requireSuccess(tester, accessor...))
	if records[len(records)-1]["flow"].(map[string]any)["paths_with_flows"] != float64(1) {
		tester.Fatalf("explicit call-result source selectors must work for non-logging symbols: %v", records)
	}
	for _, flags := range [][]string{{"--flow-source-kind", "INVALID"}, {"--flow-source-code", "["}, {"--flow-sink-argument", "-1"}, {"--flow-max-states", "-1"}, {"--flow-timeout", "0s"}} {
		if code, _, _ := invoke(context.Background(), append(append([]string{}, base...), flags...)...); code != 2 {
			tester.Fatalf("invalid flow options must be usage errors: %v, exit %d", flags, code)
		}
	}
	if code, _, diagnostic := invoke(context.Background(), "query", "callpaths", path, "--sink-full-name-regex", ".*", "--flow-max-states", "10"); code != 2 || !strings.Contains(diagnostic, "requires --with-flows") {
		tester.Fatalf("flow flags must not be silently ignored: %d %s", code, diagnostic)
	}
}

func TestCallPathFlowsRetainAssumptionsAndRankModeledWitnesses(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "Api.java"), `package app;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestParam;
class Symbols { static void execute(String value) {} }
class Api {
    @GetMapping("/assumed") void aAssumed(@RequestParam String input) { Symbols.execute(transform(input)); }
    @GetMapping("/direct") void zDirect(@RequestParam String input) { Symbols.execute(input); }
}`)
	path := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", path)
	records := decodeLines(tester, requireSuccess(tester, "query", "callpaths", path,
		"--sink-full-name-regex", "app[.]Symbols[.]execute:.*", "--with-flows"))
	if len(records) != 3 || !strings.Contains(records[0]["entry_point"].(map[string]any)["full_name"].(string), ".zDirect:") {
		tester.Fatalf("the direct modeled flow must rank above the assumed wrapper flow: %v", records)
	}
	flow := records[1]["flow"].(map[string]any)
	if flow["status"] != "flow_found" {
		tester.Fatalf("the unresolved wrapper has modeled assumed propagation: %v", flow)
	}
	witness := flow["witnesses"].([]any)[0].(map[string]any)
	if len(witness["uncertain_calls"].([]any)) == 0 {
		tester.Fatalf("the unresolved call must remain visible in the witness: %v", witness)
	}
}

func TestCallPathFlowsExternalInstanceAndConstructorSymbols(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "Api.java"), `package app;
import vendor.codec.Parser;
class Api {
    Parser parser;
    void handle(String input) {
        parser.decode("label", input);
        new Parser(input);
    }
}`)
	path := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", path)
	records := decodeLines(tester, requireSuccess(tester, "query", "callpaths", path, "--with-flows",
		"--entry-full-name-regex", "app[.]Api[.]handle:.*", "--flow-source-name", "input",
		"--sink-full-name-regex", "vendor[.]codec[.]Parser[.](decode|<init>):.*"))
	if len(records) != 3 || records[2]["flow"].(map[string]any)["paths_with_flows"] != float64(2) {
		tester.Fatalf("both external instance and constructor arguments must be supported: %v", records)
	}
	for _, record := range records[:2] {
		steps := record["steps"].([]any)
		if len(steps) != 1 || steps[0].(map[string]any)["evidence"] != "inferred-target" || record["status"] != "CANDIDATE" {
			tester.Fatalf("external symbol inference must remain explicit: %v", record)
		}
	}
}
