package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCallPathFlowsGoSymbols(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "app.go"), `package example
func Entry(input string) { Dangerous(input) }
func Other(input string) { Dangerous("constant") }
func Dangerous(value string) {}
`)
	path := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "go", "--with-dataflow", "-o", path)
	records := decodeLines(tester, requireSuccess(tester, "query", "callpaths", path, "--with-flows",
		"--entry-full-name-regex", ".*[.](Entry|Other).*", "--sink-full-name-regex", ".*[.]Dangerous.*", "--flow-source-name", "input"))
	if len(records) != 3 || records[2]["flow"].(map[string]any)["paths_with_flows"] != float64(1) {
		tester.Fatalf("generic method/argument selectors must correlate Go symbols: %v", records)
	}
	if !strings.Contains(records[0]["entry_point"].(map[string]any)["full_name"].(string), ".Entry") ||
		records[1]["flow"].(map[string]any)["status"] != "no_flow_found" {
		tester.Fatalf("input-bearing symbols must rank before constant-only calls: %v", records)
	}
}
