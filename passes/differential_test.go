//go:build cgo

package passes_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// casesFile is the table that evaluation/compare runs through Joern and Goern.
var casesFile = filepath.Join("..", "evaluation", "compare", "cases.json")

// TestDifferentialCasesAreCurrent fails when cases.json no longer matches the
// tables in this package; GOERN_WRITE_CASES=1 go test ./passes -run Differential
// rewrites it.
func TestDifferentialCasesAreCurrent(tester *testing.T) {
	want, err := json.MarshalIndent(exportedCases(), "", " ")
	if err != nil {
		tester.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv("GOERN_WRITE_CASES") != "" {
		if err := os.WriteFile(casesFile, want, 0o644); err != nil {
			tester.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(casesFile)
	if err != nil {
		tester.Fatal(err)
	}
	if string(got) != string(want) {
		tester.Fatalf("%s is stale: run GOERN_WRITE_CASES=1 go test ./passes -run Differential", casesFile)
	}
}
