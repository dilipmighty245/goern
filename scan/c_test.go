//go:build cgo

package scan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"goern/frontend"
	"goern/frontend/c"
	"goern/passes"
	"goern/scan"
)

func scanC(tester testing.TB, code string) (scan.Report, func() []byte) {
	tester.Helper()
	return scanCOptions(tester, code, scan.Options{})
}

func scanCOptions(tester testing.TB, code string, options scan.Options) (scan.Report, func() []byte) {
	tester.Helper()
	root := tester.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.c"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := c.Parse(context.Background(), root, c.Options{Options: frontend.Options{Workers: 1}})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	report, err := scan.Run(context.Background(), store, options)
	if err != nil {
		tester.Fatal(err)
	}
	return report, func() []byte {
		var output bytes.Buffer
		if err := scan.WriteSARIF(&output, store, report, "test"); err != nil {
			tester.Fatal(err)
		}
		return output.Bytes()
	}
}

func ruleIDs(report scan.Report) string {
	var ids []string
	for _, finding := range report.Findings {
		ids = append(ids, finding.RuleID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func TestCFunctionsFlaggedByName(tester *testing.T) {
	for _, test := range []struct {
		name, code, want string
	}{
		{"gets", "void f(char *b) { gets(b); }", "c.call-to-gets"},
		{"gets_ignores_case", "void f(char *b) { GETS(b); }", "c.call-to-gets"},
		{"not_a_prefix_match", "void f(char *b) { fgets(b, 4, 0); getsx(b); }", ""},
		{"printf_variable_format", "void f(char *s) { printf(s); }", "c.format-controlled-printf"},
		{"printf_literal_format", "void f(char *s) { printf(\"%s\", s); }", ""},
		{"sprintf_checks_the_second_argument", "void f(char *b, char *s) { sprintf(b, s); sprintf(b, \"%s\", s); }", "c.format-controlled-printf"},
		{"scanf", "void f(int *x) { scanf(\"%d\", x); }", "c.call-to-scanf"},
		{"strcat_and_strncat", "void f(char *a, char *b) { strcat(a, b); strncat(a, b, 2); }", "c.call-to-strcat,c.call-to-strcat"},
		{"strcpy_and_strncpy", "void f(char *a, char *b) { strcpy(a, b); strncpy(a, b, 2); }", "c.call-to-strcpy,c.call-to-strcpy"},
		{"strtok", "void f(char *a) { strtok(a, \",\"); }", "c.call-to-strtok"},
		{"getwd", "void f(char *a) { getwd(a); }", "c.call-to-getwd"},
		{"an_operator_is_not_a_call_of_a_function", "void f(int a) { a = a + 1; }", ""},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			report, _ := scanC(tester, test.code)
			if got := ruleIDs(report); got != test.want {
				tester.Fatalf("got %q want %q", got, test.want)
			}
			for _, finding := range report.Findings {
				if finding.Kind != "call" || len(finding.Elements) != 1 || finding.Elements[0].Line == 0 {
					tester.Fatalf("finding: %+v", finding)
				}
			}
		})
	}
}

func TestCInputFlows(tester *testing.T) {
	for _, test := range []struct {
		name, code, want string
	}{
		// Joern's getenv-to-strcpy: the result of getenv reaches strcpy's source buffer.
		{"getenv_to_strcpy_source", "void f(char *dst) {\n    char *v = getenv(\"X\");\n    strcpy(dst, v);\n}\n", "c.call-to-strcpy,c.getenv-to-strcpy"},
		{"getenv_to_strcpy_destination_only", "void f(char *dst) {\n    char *v = getenv(\"X\");\n    strcpy(v, \"constant\");\n}\n", "c.call-to-strcpy"},
		{"constant_to_strcpy", "void f(char *dst) {\n    getenv(\"X\");\n    strcpy(dst, \"constant\");\n}\n", "c.call-to-strcpy"},
		{"getenv_through_a_helper", "char *name(void) {\n    return getenv(\"X\");\n}\nvoid f(char *dst) {\n    strcpy(dst, name());\n}\n", "c.call-to-strcpy,c.getenv-to-strcpy"},
		{"fgets_buffer_to_system", "void f(void) {\n    char line[64];\n    fgets(line, 64, 0);\n    system(line);\n}\n", "c.input-to-system"},
		{"constant_command", "void f(void) {\n    char line[64];\n    fgets(line, 64, 0);\n    system(\"ls\");\n}\n", ""},
		{"argv_to_system", "int main(int argc, char *argv[]) {\n    system(argv[1]);\n    return 0;\n}\n", "c.input-to-system"},
		{"argc_is_not_input_text", "int main(int argc, char *argv[]) {\n    system(\"ls\");\n    return argc;\n}\n", ""},
		{"argv_to_a_format", "int main(int argc, char *argv[]) {\n    printf(argv[1]);\n    return 0;\n}\n", "c.format-controlled-printf,c.input-to-format"},
		{"popen_with_getenv", "void f(void) {\n    popen(getenv(\"CMD\"), \"r\");\n}\n", "c.input-to-system"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			report, _ := scanC(tester, test.code)
			if got := ruleIDs(report); got != test.want {
				tester.Fatalf("got %q want %q", got, test.want)
			}
		})
	}
}

func TestCSarifCarriesCallAndFlowFindings(tester *testing.T) {
	report, sarif := scanC(tester, "void f(char *dst) {\n    char *v = getenv(\"X\");\n    strcpy(dst, v);\n    gets(dst);\n}\n")
	if report.Language != "c" || len(report.Findings) != 3 {
		tester.Fatalf("report: %+v", report)
	}
	var document map[string]any
	if err := json.Unmarshal(sarif(), &document); err != nil {
		tester.Fatal(err)
	}
	run := document["runs"].([]any)[0].(map[string]any)
	if len(run["results"].([]any)) != 3 {
		tester.Fatalf("results: %v", run["results"])
	}
	for _, rule := range run["tool"].(map[string]any)["driver"].(map[string]any)["rules"].([]any) {
		if id := rule.(map[string]any)["id"].(string); !strings.HasPrefix(id, "c.") {
			tester.Fatalf("a Python rule %s is listed for a C run", id)
		}
	}
}
