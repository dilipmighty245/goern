package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reportTestSpec = `{"cve":"CVE-2021-44228","component":{"group":"org.apache.logging.log4j","artifact":"log4j-core"},
"sources":[{"kind":"METHOD_PARAMETER_IN","code_regex":"@(RequestParam|RequestBody)\\b"},{"kind":"CALL","name":"getParameter"}],
"sinks":[{"full_name_regex":"org[.]apache[.]logging[.]log4j.*[.](warn|info):.*","label":"log4j-logger"}]}`

func TestReportDependenciesOnly(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "spec.json"), reportTestSpec)
	writeFile(tester, filepath.Join(root, "tree.txt"), "runtimeClasspath - Runtime classpath of source set 'main'.\n\\--- org.apache.logging.log4j:log4j-core:2.14.1\n")
	output := requireSuccess(tester, "report", "--spec", filepath.Join(root, "spec.json"), "--deps", filepath.Join(root, "tree.txt"), "--advisories", "../../advisory/testdata")
	for _, want := range []string{"DEPENDENCY_RELATIONSHIP: DIRECT", "RESOLVED_RUNTIME_VERSION: 2.14.1 (evidence=resolved)", "AFFECTED: yes", "VERDICT: REVIEW", "not a safe verdict"} {
		if !strings.Contains(output, want) {
			tester.Fatalf("missing %q in:\n%s", want, output)
		}
	}
	if strings.Contains(output, "BINDING_EVIDENCE") || strings.Contains(output, "_FLOWS_REACH_LOG4J") {
		tester.Fatalf("a spec without requires_binding prints no binding lines:\n%s", output)
	}
	rendered := decodeLines(tester, requireSuccess(tester, "report", "--spec", filepath.Join(root, "spec.json"), "--format", "json"))[0]
	if rendered["verdict"] != "REVIEW" {
		tester.Fatalf("json: %v", rendered)
	}
	if code, _, _ := invoke(tester.Context(), "report", "--spec", filepath.Join(root, "missing.json")); code == 0 {
		tester.Fatal("a missing spec succeeded")
	}
}

const reportSecondSpec = `{"cve":"CVE-0000-0001","component":{"group":"org.example","artifact":"other-lib"},
"sources":[{"kind":"CALL","name":"getParameter"}],
"sinks":[{"full_name_regex":"org[.]example[.]Other[.]run:.*","label":"other-run"}]}`

func writeTwoSpecs(tester *testing.T) (root string) {
	tester.Helper()
	root = tester.TempDir()
	for _, directory := range []string{"specs", "empty"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o755); err != nil {
			tester.Fatal(err)
		}
	}
	writeFile(tester, filepath.Join(root, "specs", "a-first.json"), reportTestSpec)
	writeFile(tester, filepath.Join(root, "specs", "b-second.json"), reportSecondSpec)
	writeFile(tester, filepath.Join(root, "specs", "notes.txt"), "not a spec")
	writeFile(tester, filepath.Join(root, "tree.txt"), "runtimeClasspath - Runtime classpath of source set 'main'.\n\\--- org.apache.logging.log4j:log4j-core:2.14.1\n")
	return root
}

func TestReportMultipleSpecsOneBlockEachInOrderGiven(tester *testing.T) {
	root := writeTwoSpecs(tester)
	first, second := filepath.Join(root, "specs", "a-first.json"), filepath.Join(root, "specs", "b-second.json")
	common := []string{"--deps", filepath.Join(root, "tree.txt"), "--advisories", "../../advisory/testdata"}
	single := func(spec string, extra ...string) string {
		return requireSuccess(tester, append(append([]string{"report", "--spec", spec}, common...), extra...)...)
	}
	onlyFirst, onlySecond := single(first), single(second)
	both := requireSuccess(tester, append([]string{"report", "--spec", first, "--spec", second}, common...)...)
	if want := onlyFirst + "\n" + onlySecond; both != want {
		tester.Fatalf("two specs must print each single-spec block, separated by one blank line:\n--- got\n%s\n--- want\n%s", both, want)
	}
	reversed := requireSuccess(tester, append([]string{"report", "--spec", second, "--spec", first}, common...)...)
	if want := onlySecond + "\n" + onlyFirst; reversed != want {
		tester.Fatalf("blocks must follow the order given:\n%s", reversed)
	}
	if strings.Index(both, "CVE: CVE-2021-44228") > strings.Index(both, "CVE: CVE-0000-0001") {
		tester.Fatalf("first spec first:\n%s", both)
	}
	lines := decodeLines(tester, requireSuccess(tester, append([]string{"report", "--spec", first, "--spec", second, "--format", "json"}, common...)...))
	if len(lines) != 2 || lines[0]["cve"] != "CVE-2021-44228" || lines[1]["cve"] != "CVE-0000-0001" {
		tester.Fatalf("json is one object per spec in order given: %v", lines)
	}
	singleJSON := requireSuccess(tester, append([]string{"report", "--spec", first, "--format", "json"}, common...)...)
	bothJSON := requireSuccess(tester, append([]string{"report", "--spec", first, "--spec", second, "--format", "json"}, common...)...)
	if !strings.HasPrefix(bothJSON, singleJSON) {
		tester.Fatalf("first json line differs from the single-spec output:\n%s\n%s", singleJSON, bothJSON)
	}
}

func TestReportSpecDirectoryIsSortedByNameAndSkipsOtherFiles(tester *testing.T) {
	root := writeTwoSpecs(tester)
	first, second := filepath.Join(root, "specs", "a-first.json"), filepath.Join(root, "specs", "b-second.json")
	common := []string{"--deps", filepath.Join(root, "tree.txt"), "--advisories", "../../advisory/testdata"}
	fromDirectory := requireSuccess(tester, append([]string{"report", "--spec", filepath.Join(root, "specs")}, common...)...)
	listed := requireSuccess(tester, append([]string{"report", "--spec", first, "--spec", second}, common...)...)
	if fromDirectory != listed {
		tester.Fatalf("a directory is its spec files in name order:\n%s", fromDirectory)
	}
	empty := filepath.Join(root, "empty")
	writeFile(tester, filepath.Join(empty, "readme.txt"), "x")
	if code, _, stderr := invoke(tester.Context(), "report", "--spec", empty); code == 0 || !strings.Contains(stderr, "no spec files") {
		tester.Fatalf("a directory without specs must fail, code %d stderr %q", code, stderr)
	}
}

func TestReportInvalidSpecAmongSeveralPrintsNothing(tester *testing.T) {
	root := writeTwoSpecs(tester)
	writeFile(tester, filepath.Join(root, "bad.json"), `{"cve":"CVE-1"}`)
	code, stdout, stderr := invoke(tester.Context(), "report", "--spec", filepath.Join(root, "specs", "a-first.json"), "--spec", filepath.Join(root, "bad.json"))
	if code == 0 || stdout != "" || !strings.Contains(stderr, "bad.json") {
		tester.Fatalf("every spec is loaded before any block is printed: code %d stdout %q stderr %q", code, stdout, stderr)
	}
}

func TestReportShippedSpring4ShellSpecAndFixture(tester *testing.T) {
	root := tester.TempDir()
	for version, want := range map[string]string{
		"5.3.17": "AFFECTED: yes (advisory=CVE-2022-22965 range=[5.3.0,5.3.18)",
		"5.3.18": "AFFECTED: no",
		"5.2.19": "AFFECTED: yes (advisory=CVE-2022-22965 range=[0,5.2.20)",
		"5.2.20": "AFFECTED: no",
	} {
		tree := filepath.Join(root, version+".txt")
		writeFile(tester, tree, "runtimeClasspath - Runtime classpath of source set 'main'.\n\\--- org.springframework:spring-beans:"+version+"\n")
		output := requireSuccess(tester, "report", "--spec", "../../specs/spring4shell.json", "--deps", tree, "--advisories", "../../advisory/testdata/spring4shell")
		for _, text := range []string{"CVE: CVE-2022-22965", "COMPONENT: org.springframework:spring-beans", want, "VERDICT: REVIEW"} {
			if !strings.Contains(output, text) {
				tester.Errorf("%s: missing %q in:\n%s", version, text, output)
			}
		}
	}
}

func TestDepsCommandListsDirectAndTransitive(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "pylock.toml"), "[[packages]]\nname = \"requests\"\nversion = \"2.31.0\"\ndependencies = [{name = \"urllib3\"}]\n[[packages]]\nname = \"urllib3\"\nversion = \"2.0.7\"\n")
	writeFile(tester, filepath.Join(root, "pyproject.toml"), "[project]\nname = \"demo\"\ndependencies = [\"requests\"]\n")
	text := requireSuccess(tester, "deps", root)
	for _, want := range []string{"DEPENDENCIES: 2 (direct 1, transitive 1, unknown 0)", "DIRECT", "requests", "TRANSITIVE", "urllib3", "pylock.toml"} {
		if !strings.Contains(text, want) {
			tester.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	record := decodeLines(tester, requireSuccess(tester, "deps", root, "--format", "json", "--relationship", "transitive"))[0]
	entries, _ := record["entries"].([]any)
	if len(entries) != 1 || entries[0].(map[string]any)["artifact"] != "urllib3" {
		tester.Fatalf("transitive filter: %v", record)
	}
	shorthand := decodeLines(tester, requireSuccess(tester, "deps", root, "--json", "--relationship", "transitive"))[0]
	if entries, _ := shorthand["entries"].([]any); len(entries) != 1 {
		tester.Fatalf("--json must equal --format json: %v", shorthand)
	}
	if code, _, _ := invoke(tester.Context(), "deps", root, "--json", "--format", "text"); code != 2 {
		tester.Fatalf("--json with --format text exit code = %d, want 2", code)
	}
	if summary, _ := record["summary"].(map[string]any); summary["total"] != float64(2) {
		tester.Fatalf("summary must count entries before the filter: %v", record["summary"])
	}
}

func TestDepsCommandExplicitFilesAndUsageErrors(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "tree.txt"), "runtimeClasspath - Runtime classpath of source set 'main'.\n\\--- org.apache.logging.log4j:log4j-core:2.14.1\n")
	if text := requireSuccess(tester, "deps", "--deps", filepath.Join(root, "tree.txt")); !strings.Contains(text, "org.apache.logging.log4j:log4j-core") {
		tester.Fatalf("explicit file not listed:\n%s", text)
	}
	for _, arguments := range [][]string{{"deps"}, {"deps", root, "--format", "xml"}, {"deps", root, "--relationship", "sideways"}} {
		if code, _, _ := invoke(tester.Context(), arguments...); code != 2 {
			tester.Fatalf("%v exit code = %d, want 2", arguments, code)
		}
	}
	if code, _, _ := invoke(tester.Context(), "deps", filepath.Join(root, "missing")); code != 1 {
		tester.Fatalf("a missing directory must be an operational failure, got %d", code)
	}
}
