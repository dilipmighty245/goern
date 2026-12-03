//go:build cgo

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reportOn(tester *testing.T, source string) (string, map[string]any) {
	tester.Helper()
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), source)
	cpg := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--workers", "1", "-o", cpg)
	spec := filepath.Join(root, "spec.json")
	writeFile(tester, spec, reportTestSpec)
	text := requireSuccess(tester, "report", "--cpg", cpg, "--spec", spec)
	return text, decodeLines(tester, requireSuccess(tester, "report", "--cpg", cpg, "--spec", spec, "--format", "json"))[0]
}

func TestReportEndToEndRequestBodyToLog4j(tester *testing.T) {
	text, rendered := reportOn(tester, `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void handle(@RequestBody String x) {
        LOGGER.warn("got {}", x);
    }
}
`)
	if !strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 1") || !strings.Contains(text, "VERDICT: REVIEW") {
		tester.Fatalf("report:\n%s", text)
	}
	flow := rendered["flow"].(map[string]any)
	if flow["source_to_application_sink_reachable"].(float64) != 1 {
		tester.Fatalf("flow: %v", flow)
	}
}

func TestReportServletCallResultSource(tester *testing.T) {
	text, _ := reportOn(tester, `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void handle(javax.servlet.http.HttpServletRequest request) {
        String v = request.getParameter("q");
        LOGGER.info("got {}", v);
    }
}
`)
	tester.Logf("%s", text)
	if !strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 1") {
		tester.Fatalf("call-result source did not reach the sink:\n%s", text)
	}
}

func TestReportZeroIsNotSafe(tester *testing.T) {
	text, _ := reportOn(tester, `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void handle(@RequestBody String x) {
        LOGGER.warn("constant");
    }
}
`)
	if !strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 0") || !strings.Contains(text, "does not establish that the code is safe") || !strings.Contains(text, "VERDICT: REVIEW") {
		tester.Fatalf("report:\n%s", text)
	}
}

const slf4jApp = `import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
class App {
    private static final Logger log = LoggerFactory.getLogger(App.class);
    void handle(@RequestParam String q) {
        log.info("got {}", q);
    }
}
`

func shippedSpecReport(tester *testing.T, source string, extra ...string) (string, map[string]any) {
	tester.Helper()
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), source)
	cpg := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--workers", "1", "-o", cpg)
	arguments := append([]string{"report", "--cpg", cpg, "--spec", "../../specs/log4shell.json"}, extra...)
	text := requireSuccess(tester, arguments...)
	return text, decodeLines(tester, requireSuccess(tester, append(arguments, "--format", "json")...))[0]
}

func TestReportSlf4jFacadeBindingEvidence(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "present.txt"), "runtimeClasspath - Runtime classpath of source set 'main'.\n+--- org.springframework.boot:spring-boot-starter-web:2.5.0\n\\--- org.apache.logging.log4j:log4j-slf4j-impl:2.14.1\n")
	writeFile(tester, filepath.Join(root, "absent.txt"), "runtimeClasspath - Runtime classpath of source set 'main'.\n+--- org.springframework.boot:spring-boot-starter-web:2.5.0\n\\--- org.apache.logging.log4j:log4j-to-slf4j:2.14.1\n")
	writeFile(tester, filepath.Join(root, "build.gradle"), "dependencies { implementation 'org.springframework.boot:spring-boot-starter-web:2.5.0' }\n")
	for _, current := range []struct {
		name  string
		extra []string
		want  []string
		not   []string
	}{
		{"binding present", []string{"--deps", filepath.Join(root, "present.txt")},
			[]string{"BINDING_EVIDENCE_SLF4J_FACADE: present (org.apache.logging.log4j:log4j-slf4j-impl:2.14.1", "SLF4J_FLOWS_REACH_LOG4J: possible (binding org.apache.logging.log4j:log4j-slf4j-impl:2.14.1 present; log4j configuration not checked)"}, nil},
		{"log4j-to-slf4j alone, full tree", []string{"--deps", filepath.Join(root, "absent.txt")},
			[]string{"BINDING_EVIDENCE_SLF4J_FACADE: absent-in-input", "SLF4J_FLOWS_REACH_LOG4J: not established"}, []string{"possible"}},
		{"static build read", []string{"--deps", filepath.Join(root, "build.gradle")},
			[]string{"BINDING_EVIDENCE_SLF4J_FACADE: unknown", "SLF4J_FLOWS_REACH_LOG4J: not established"}, []string{"possible"}},
		{"no dependency input", nil,
			[]string{"BINDING_EVIDENCE_SLF4J_FACADE: unknown", "SLF4J_FLOWS_REACH_LOG4J: not established"}, []string{"possible"}},
	} {
		text, rendered := shippedSpecReport(tester, slf4jApp, current.extra...)
		wants := append([]string{"SOURCE_TO_APPLICATION_SINK_REACHABLE_SLF4J_FACADE: 1", "APPLICATION_SINK_CALLS_SLF4J_FACADE: 1", "APPLICATION_SINK_CALLS: 0\n",
			"APPLICATION_SINK_CALLS_LOG4J_LOGGER: 0", "SOURCE_TO_APPLICATION_SINK_REACHABLE: 0\n", "VERDICT: REVIEW\n"}, current.want...)
		for _, want := range wants {
			if !strings.Contains(text, want) {
				tester.Errorf("%s: missing %q in:\n%s", current.name, want, text)
			}
		}
		for _, not := range current.not {
			if strings.Contains(text, not) {
				tester.Errorf("%s: must not contain %q", current.name, not)
			}
		}
		flows := rendered["binding_dependent_flows"].([]any)
		bindings := rendered["dependencies"].(map[string]any)["binding_evidence"].([]any)
		if len(flows) != 1 || len(bindings) != 1 || rendered["verdict"] != "REVIEW" {
			tester.Errorf("%s: json lacks the binding fields: %v", current.name, rendered)
		}
	}
}

func TestReportLog4jCountsUnchangedBySlf4jSink(tester *testing.T) {
	text, _ := shippedSpecReport(tester, `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void handle(@RequestBody String x) {
        LOGGER.warn("got {}", x);
    }
}
`)
	for _, want := range []string{"APPLICATION_SINK_CALLS: 1\n", "SOURCE_TO_APPLICATION_SINK_REACHABLE: 1\n", "SOURCE_TO_APPLICATION_SINK_REACHABLE_LOG4J_LOGGER: 1", "SOURCE_TO_APPLICATION_SINK_REACHABLE_SLF4J_FACADE: 0",
		"SLF4J_FLOWS_REACH_LOG4J: not applicable"} {
		if !strings.Contains(text, want) {
			tester.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func reportWithSpec(tester *testing.T, source, specText string, extra ...string) (string, map[string]any) {
	tester.Helper()
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), source)
	cpg := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--workers", "1", "-o", cpg)
	spec := filepath.Join(root, "spec.json")
	writeFile(tester, spec, specText)
	arguments := append([]string{"report", "--cpg", cpg, "--spec", spec}, extra...)
	text := requireSuccess(tester, arguments...)
	return text, decodeLines(tester, requireSuccess(tester, append(arguments, "--format", "json")...))[0]
}

const truncationApp = `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    void handle(@RequestBody String x) {
        String y = x.trim();
        LOGGER.warn("got {}", y);
    }
}
`

func TestReportTruncatedFlowIsNeverPrintedAsPlainCount(tester *testing.T) {
	budgeted := strings.Replace(reportTestSpec, `"label":"log4j-logger"}]`, `"label":"log4j-logger"}],"flow":{"max_states":1}`, 1)
	text, rendered := reportWithSpec(tester, truncationApp, budgeted)
	for _, want := range []string{"SOURCE_TO_APPLICATION_SINK_REACHABLE_LOG4J_LOGGER: NOT ESTABLISHED (flow search truncated by max_states; no path reported before the bound)\n",
		"SOURCE_TO_APPLICATION_SINK_REACHABLE: NOT ESTABLISHED (flow search truncated by max_states; no path reported before the bound)\n",
		"TRUNCATION: 1 of 1 flow queries truncated; bounds hit: max_states; raise flow.max_states in the spec\n", "VERDICT: REVIEW\n"} {
		if !strings.Contains(text, want) {
			tester.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 0") || strings.Contains(text, "REACHABLE_LOG4J_LOGGER: 0") {
		tester.Errorf("a truncated 0 must not print as a plain 0:\n%s", text)
	}
	flow := rendered["flow"].(map[string]any)
	truncation, _ := flow["truncation"].(map[string]any)
	sinks := flow["sinks"].([]any)
	if flow["flow_truncated"] != true || flow["reachable_status"] != "not_established" || truncation == nil || truncation["queries"].(float64) != 1 || truncation["truncated_queries"].(float64) != 1 ||
		sinks[0].(map[string]any)["reachable_status"] != "not_established" || sinks[0].(map[string]any)["flow_truncated"] != true {
		tester.Errorf("json lacks the truncation fields: %v", flow)
	}
}

func TestReportUntruncatedOutputHasNoTruncationFields(tester *testing.T) {
	text, rendered := reportWithSpec(tester, truncationApp, reportTestSpec)
	if strings.Contains(text, "LOWER BOUND") || strings.Contains(text, "NOT ESTABLISHED") || strings.Contains(text, "TRUNCATION:") || !strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 1\n") {
		tester.Errorf("untruncated report changed:\n%s", text)
	}
	flow := rendered["flow"].(map[string]any)
	if _, present := flow["truncation"]; present || flow["flow_truncated"] != false {
		tester.Errorf("untruncated json: %v", flow)
	}
}

func TestReportScratchBudgetIsATruncationNotAFailure(tester *testing.T) {
	budgeted := strings.Replace(reportTestSpec, `"label":"log4j-logger"}]`, `"label":"log4j-logger"}],"flow":{"scratch_bytes":1024}`, 1)
	text, _ := reportWithSpec(tester, truncationApp, budgeted)
	for _, want := range []string{"REACHABLE_LOG4J_LOGGER: NOT ESTABLISHED (flow search truncated by scratch_bytes", "raise flow.scratch_bytes in the spec"} {
		if !strings.Contains(text, want) {
			tester.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func servletApp(body string) string {
	return `import org.apache.logging.log4j.Logger;
import org.apache.logging.log4j.LogManager;
import javax.servlet.http.HttpServletRequest;
class App {
    private static final Logger LOGGER = LogManager.getLogger(App.class);
    static String helper(String s) { return s + "!"; }
    void handle(HttpServletRequest request) throws Exception {
` + body + `
    }
}
`
}

func TestReportServletCallResultSourcesReachLog4j(tester *testing.T) {
	for _, current := range []struct {
		name, body string
		reachable  bool
	}{
		{"getParameter", `String id = request.getParameter("id"); LOGGER.info(id);`, true},
		{"getHeader", `String ua = request.getHeader("User-Agent"); LOGGER.info(ua);`, true},
		{"getParameter concatenation", `String id = request.getParameter("id"); LOGGER.info("user " + id);`, true},
		{"getParameter as direct argument", `LOGGER.info(request.getParameter("id"));`, true},
		{"helper method hop", `String id = request.getParameter("id"); String again = helper(id); LOGGER.info(again);`, true},
		{"replace is not a sanitiser", `String id = request.getParameter("id"); LOGGER.info(id.replace("${", ""));`, true},
		{"constant", `String id = request.getParameter("id"); LOGGER.info("constant");`, false},
		{"overwritten before the sink", `String id = request.getParameter("id"); id = "constant"; LOGGER.info(id);`, false},
	} {
		text, rendered := shippedSpecReport(tester, servletApp(current.body))
		flow := rendered["flow"].(map[string]any)
		got := flow["source_to_application_sink_reachable"].(float64) == 1
		if got != current.reachable || flow["flow_truncated"] != false {
			tester.Errorf("%s: reachable=%t want %t:\n%s", current.name, got, current.reachable, text)
		}
		if !current.reachable && (!strings.Contains(text, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 0\n") || !strings.Contains(text, "does not establish that the code is safe")) {
			tester.Errorf("%s: a 0 must carry the not-safe note:\n%s", current.name, text)
		}
	}
}

func TestReportMoreServletCallResultSources(tester *testing.T) {
	for _, current := range []struct {
		name, body string
	}{
		{"getQueryString", `String q = request.getQueryString(); LOGGER.info(q);`},
		{"getParameterValues", `String[] v = request.getParameterValues("id"); LOGGER.info(v[0]);`},
		{"getParameterMap", `java.util.Map<String, String[]> m = request.getParameterMap(); LOGGER.info(m.toString());`},
		{"getCookies", `javax.servlet.http.Cookie[] cs = request.getCookies(); LOGGER.info(cs[0].getValue());`},
		{"getReader", `java.io.BufferedReader r = request.getReader(); String line = r.readLine(); LOGGER.info(line);`},
		{"getInputStream", `java.io.InputStream in = request.getInputStream(); LOGGER.info(new String(in.readAllBytes()));`},
	} {
		text, rendered := shippedSpecReport(tester, servletApp(current.body))
		flow := rendered["flow"].(map[string]any)
		if flow["source_to_application_sink_reachable"].(float64) != 1 {
			tester.Errorf("%s: no flow:\n%s", current.name, text)
		}
	}
}

func TestReportSeveralSpecsShareOneCPG(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), truncationApp)
	cpg := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--workers", "1", "-o", cpg)
	other := filepath.Join(root, "other.json")
	writeFile(tester, other, `{"cve":"CVE-0000-0001","component":{"group":"org.example","artifact":"other-lib"},
"sources":[{"kind":"METHOD_PARAMETER_IN","code_regex":"@RequestBody\\b"}],
"sinks":[{"full_name_regex":"org[.]example[.]Other[.]run:.*","label":"other-run"}]}`)
	shipped := "../../specs/log4shell.json"
	single := func(spec string, extra ...string) string {
		return requireSuccess(tester, append([]string{"report", "--cpg", cpg, "--spec", spec}, extra...)...)
	}
	both := requireSuccess(tester, "report", "--cpg", cpg, "--spec", shipped, "--spec", other)
	if want := single(shipped) + "\n" + single(other); both != want {
		tester.Fatalf("each block must equal its single-spec report on the same CPG:\n--- got\n%s\n--- want\n%s", both, want)
	}
	if !strings.Contains(both, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 1\n") || !strings.Contains(both, "SOURCE_TO_APPLICATION_SINK_REACHABLE: 0\n") {
		tester.Fatalf("one spec reaches its sink and the other does not:\n%s", both)
	}
	lines := decodeLines(tester, requireSuccess(tester, "report", "--cpg", cpg, "--spec", shipped, "--spec", other, "--format", "json"))
	if len(lines) != 2 || lines[0]["cve"] != "CVE-2021-44228" || lines[1]["cve"] != "CVE-0000-0001" {
		tester.Fatalf("json: %v", lines)
	}
}

func TestReportSpring4ShellSinksReachedFromRequestSources(tester *testing.T) {
	text, rendered := springShellReport(tester, `import org.springframework.beans.BeanWrapperImpl;
import org.springframework.web.bind.WebDataBinder;
class App {
    void viaWrapper(@RequestParam String name, BeanWrapperImpl wrapper) {
        wrapper.setPropertyValue("class.module.classLoader", name);
    }
    void viaBinder(javax.servlet.http.HttpServletRequest request, WebDataBinder binder) {
        String raw = request.getParameter("p");
        binder.bind(raw);
    }
    void constant(BeanWrapperImpl wrapper) {
        wrapper.setPropertyValue("a", "b");
    }
}
`)
	for _, want := range []string{"CVE: CVE-2022-22965", "SOURCE_TO_APPLICATION_SINK_REACHABLE_BEAN_WRAPPER_SET: 1", "SOURCE_TO_APPLICATION_SINK_REACHABLE_DATA_BINDER_BIND: 1", "APPLICATION_SINK_CALLS_BEAN_WRAPPER_SET: 2", "VERDICT: REVIEW\n"} {
		if !strings.Contains(text, want) {
			tester.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if rendered["verdict"] != "REVIEW" {
		tester.Errorf("json: %v", rendered)
	}
}

func springShellReport(tester *testing.T, source string) (string, map[string]any) {
	tester.Helper()
	spec, err := os.ReadFile("../../specs/spring4shell.json")
	if err != nil {
		tester.Fatal(err)
	}
	return reportWithSpec(tester, source, string(spec))
}
