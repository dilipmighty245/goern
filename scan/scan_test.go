//go:build cgo

package scan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"goern/frontend/python"
	"goern/passes"
	"goern/scan"
	"os"
	"path/filepath"
	"testing"
)

func TestCandidatesControlsAndSARIF(tester *testing.T) {
	source := "import subprocess\ndef handler(request):\n    value = request.form.get('q')\n    subprocess.Popen(value, shell=True)\n    subprocess.Popen(value, shell=False)\n    cursor.execute('SELECT 1', (value,))\n    eval(value)\n"
	filename := filepath.Join(tester.TempDir(), "test.py")
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), filename, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	defer store.Close()
	report, err := scan.Run(context.Background(), store, scan.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	if len(report.Findings) != 2 || report.SourceCount != 1 || report.Truncated {
		tester.Fatalf("scan: %+v", report)
	}
	for _, finding := range report.Findings {
		if len(finding.Elements) == 0 || finding.Elements[0].File != "test.py" || finding.Elements[0].Code == "" {
			tester.Fatal("JSON candidate lacks reviewable source evidence")
		}
	}
	var output bytes.Buffer
	if err := scan.WriteSARIF(&output, store, report, "test"); err != nil {
		tester.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(output.Bytes(), &document); err != nil {
		tester.Fatal(err)
	}
	run := document["runs"].([]any)[0].(map[string]any)
	if document["version"] != "2.1.0" || len(run["results"].([]any)) != 2 {
		tester.Fatalf("SARIF: %s", output.String())
	}
	bounded, err := scan.Run(context.Background(), store, scan.Options{MaxFindings: 1})
	if err != nil || len(bounded.Findings) != 1 || !bounded.Truncated {
		tester.Fatalf("bounded scan: %+v %v", bounded, err)
	}
}
