//go:build cgo

package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func callPathsFixture(tester *testing.T, dataflow bool) string {
	tester.Helper()
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), `package app;
import org.springframework.web.bind.annotation.GetMapping;
import com.netflix.graphql.dgs.DgsQuery;
import org.slf4j.Logger;
class App {
    Logger log;
    @GetMapping("/user") void web() { helper(); }
    @DgsQuery void graphql() { helper(); }
    void helper() { cycle(); log.warn("first"); log.warn("second"); }
    void cycle() { helper(); }
    void unreachable() { log.error("unreachable"); }
    void helper(String value) { log.error("overload"); }
    void reference() { Runnable callback = this::unreachable; }
}
`)
	path := filepath.Join(root, "app.cpg")
	arguments := []string{"parse", root, "--language", "java", "-o", path}
	if dataflow {
		arguments = append(arguments, "--with-dataflow")
	}
	requireSuccess(tester, arguments...)
	return path
}

func TestJavaCallPaths(tester *testing.T) {
	path := callPathsFixture(tester, true)
	arguments := []string{"query", "callpaths", path, "--sink-full-name-regex", "org[.]slf4j[.]Logger[.](warn|error):.*"}
	first := requireSuccess(tester, arguments...)
	if second := requireSuccess(tester, arguments...); first != second {
		tester.Fatal("call paths must be deterministic")
	}
	records := decodeLines(tester, first)
	summary := records[len(records)-1]
	if len(records) != 5 || summary["paths"] != float64(4) || summary["truncated"] != false || summary["entry_points"] != float64(2) {
		tester.Fatalf("two handlers must each reach two distinct warn sites: %s", first)
	}
	if analysis := summary["analysis"].(map[string]any); analysis["language"] != "JAVASRC" || analysis["syntax_errors"] != float64(0) {
		tester.Fatalf("the summary must carry stored analysis diagnostics: %v", analysis)
	}
	for _, record := range records[:len(records)-1] {
		entry := record["entry_point"].(map[string]any)
		if entry["evidence"] != "framework-annotation" || record["status"] != "CANDIDATE" {
			tester.Fatalf("entry evidence and candidate status: %v", record)
		}
		steps := record["steps"].([]any)
		if len(steps) != 2 {
			tester.Fatalf("must retain the shortest path through helper, despite recursion: %v", steps)
		}
		call := steps[0].(map[string]any)
		sink := steps[1].(map[string]any)
		if call["resolved"] != true || call["evidence"] != "call-edge" || !strings.Contains(call["callee"].(string), "helper:void()") {
			tester.Fatalf("the internal call must link the correct overload: %v", call)
		}
		if sink["resolved"] != false || sink["evidence"] != "inferred-target" || sink["file"] != "App.java" || sink["line"] != float64(9) {
			tester.Fatalf("the external sink must retain uncertainty and source location: %v", sink)
		}
		if strings.Contains(sink["callee"].(string), "error") {
			tester.Fatalf("unreachable and other-overload sinks must not get paths: %v", record)
		}
	}
}

func TestJavaCallPathsDoNotClaimValueFlow(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "Web.java"), `package app;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.slf4j.Logger;
class Web {
    Logger log;
    @GetMapping("/value") void handle(@RequestParam String input) {
        input = "constant";
        log.warn(input);
    }
}`)
	path := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", path)
	paths := decodeLines(tester, requireSuccess(tester, "query", "callpaths", path,
		"--sink-full-name-regex", "org[.]slf4j[.]Logger[.]warn:.*"))
	if len(paths) != 2 || paths[0]["status"] != "CANDIDATE" || paths[1]["truncated"] != false {
		tester.Fatalf("an overwritten value still has a candidate call path: %v", paths)
	}
	flows := decodeLines(tester, requireSuccess(tester, "query", "flows", path, "--source-kind", "METHOD_PARAMETER_IN",
		"--source-code", "@RequestParam", "--sink-full-name-regex", "org[.]slf4j[.]Logger[.]warn:.*", "--sink-argument", "1"))[0]
	if len(flows["paths"].([]any)) != 0 {
		tester.Fatalf("the overwritten input must not flow to the constant sink argument: %v", flows)
	}
}

func TestJavaCallPathsSelectionAndBounds(tester *testing.T) {
	path := callPathsFixture(tester, true)
	base := []string{"query", "callpaths", path, "--sink-full-name-regex", "org[.]slf4j[.]Logger[.]warn:.*"}
	for _, test := range []struct {
		name, reason string
		flags        []string
	}{
		{"depth", "depth", []string{"--max-depth", "1"}},
		{"paths", "paths", []string{"--max-paths", "1"}},
		{"edges", "edges", []string{"--max-edges", "1"}},
		{"states", "states", []string{"--max-states", "1"}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			records := decodeLines(tester, requireSuccess(tester, append(append([]string{}, base...), test.flags...)...))
			summary := records[len(records)-1]
			if summary["truncated"] != true || !slices.Contains(summary["reasons"].([]any), any(test.reason)) {
				tester.Fatalf("a hit bound must be explicit: %v", summary)
			}
		})
	}
	selected := append(append([]string{}, base...), "--entry-full-name-regex", "app[.]App[.]web:.*")
	records := decodeLines(tester, requireSuccess(tester, selected...))
	if len(records) != 3 || records[0]["entry_point"].(map[string]any)["evidence"] != "selector" {
		tester.Fatalf("the explicit selector must choose one entry point: %v", records)
	}
	text := requireSuccess(tester, append(selected, "--format", "text")...)
	if !strings.Contains(text, "app.App.web:void()") || !strings.Contains(text, "inferred-target") || !strings.Contains(text, "CANDIDATE") {
		tester.Fatalf("text output must show the path and uncertainty: %s", text)
	}
}

func TestJavaCallPathsRejectMissingOverlayAndBadOptions(tester *testing.T) {
	path := callPathsFixture(tester, false)
	base := []string{"query", "callpaths", path, "--sink-full-name-regex", ".*warn.*"}
	if code, _, diagnostic := invoke(context.Background(), base...); code == 0 || !strings.Contains(diagnostic, "overlay") {
		tester.Fatalf("AST-only graphs must not silently report no paths: %d %s", code, diagnostic)
	}
	for _, flags := range [][]string{
		{"--max-depth", "0"}, {"--max-paths", "0"}, {"--max-states", "0"}, {"--max-edges", "0"},
		{"--entry-full-name-regex", "["}, {"--sink-full-name-regex", "["}, {"--format", "xml"}, {"--timeout", "0s"},
	} {
		if code, _, _ := invoke(context.Background(), append(append([]string{}, base...), flags...)...); code != 2 {
			tester.Fatalf("bad flags must be usage errors: %v, exit %d", flags, code)
		}
	}
}
