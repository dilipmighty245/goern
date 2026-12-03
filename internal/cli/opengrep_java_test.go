//go:build cgo

package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const opengrepApp = `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void body(@RequestBody String x) {
        LOGGER.warn("got {}", x);
    }
    void param(@RequestParam("q") String q) {
        LOGGER.info("got {}", q);
    }
    void servlet(javax.servlet.http.HttpServletRequest request) {
        String v = request.getHeader("h");
        LOGGER.error("got {}", v);
    }
    void constant(@RequestBody String y) {
        LOGGER.debug("constant");
    }
}
`

func opengrepFixture(tester *testing.T, gradle string) (root string) {
	tester.Helper()
	root = tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), opengrepApp)
	if gradle != "" {
		writeFile(tester, filepath.Join(root, "build.gradle"), gradle)
	}
	return root
}

func opengrepRules(tester *testing.T, name string) string {
	tester.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "opengrep", "testdata", name))
	if err != nil {
		tester.Fatal(err)
	}
	path := filepath.Join(tester.TempDir(), name)
	writeFile(tester, path, string(data))
	return path
}

func TestOpengrepScanDocumentedRules(tester *testing.T) {
	for _, name := range []string{"log4j-reachability.yaml", "java-taint-path.yaml"} {
		root := opengrepFixture(tester, "")
		out := requireSuccess(tester, "opengrep", "scan", root, "--config", opengrepRules(tester, name), "--workers", "1")
		var report struct {
			Results []struct {
				CheckID string             `json:"check_id"`
				Path    string             `json:"path"`
				Start   struct{ Line int } `json:"start"`
				Extra   struct {
					Lines         string         `json:"lines"`
					Severity      string         `json:"severity"`
					Metadata      map[string]any `json:"metadata"`
					DataflowTrace map[string]any `json:"dataflow_trace"`
				} `json:"extra"`
			} `json:"results"`
		}
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			tester.Fatalf("%s: %v\n%s", name, err, out)
		}
		lines := map[int]bool{}
		for _, result := range report.Results {
			lines[result.Start.Line] = true
			if !strings.HasSuffix(result.Path, "App.java") || result.Extra.Severity != "ERROR" || result.Extra.DataflowTrace["taint_source"] == nil {
				tester.Errorf("%s: malformed result %+v", name, result)
			}
		}
		if !lines[6] || !lines[9] || !lines[13] || lines[16] || len(report.Results) != 3 {
			tester.Fatalf("%s: want findings at lines 6, 9 and 13 only, got %v\n%s", name, lines, out)
		}
	}
}

func TestOpengrepScanSkipsWithoutDependency(tester *testing.T) {
	root := opengrepFixture(tester, "dependencies {\n  implementation 'org.apache.logging.log4j:log4j-core:2.17.1'\n}\n")
	rules := opengrepRules(tester, "log4j-reachability.yaml")
	code, stdout, stderr := invoke(context.Background(), "opengrep", "scan", root, "--config", rules, "--workers", "1", "--require-dependency", "org.apache.logging.log4j:log4j-core:2.14.1")
	if code != 0 || !strings.Contains(stderr, "skipping sink reachability") {
		tester.Fatalf("exit %d stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, `"results":[]`) || !strings.Contains(stdout, "scan skipped") {
		tester.Fatalf("stdout: %s", stdout)
	}
}

func TestOpengrepScanRunsWithDependency(tester *testing.T) {
	root := opengrepFixture(tester, "dependencies {\n  implementation 'org.apache.logging.log4j:log4j-core:2.14.1'\n}\n")
	out := requireSuccess(tester, "opengrep", "scan", root, "--config", opengrepRules(tester, "log4j-reachability.yaml"), "--workers", "1", "--require-dependency", "org.apache.logging.log4j:log4j-core:2.14.1")
	if strings.Count(out, `"check_id"`) != 3 {
		tester.Fatalf("stdout: %s", out)
	}
}

func TestOpengrepScanRejectsBadInput(tester *testing.T) {
	root := opengrepFixture(tester, "")
	if code, _, _ := invoke(context.Background(), "opengrep", "scan", root); code != 2 {
		tester.Errorf("missing --config: exit %d", code)
	}
	if code, _, _ := invoke(context.Background(), "opengrep", "scan", root, "--config", filepath.Join(root, "absent.yaml")); code == 0 {
		tester.Errorf("absent rule file accepted")
	}
}
