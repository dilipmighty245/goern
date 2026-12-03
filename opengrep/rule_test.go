package opengrep

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDocumentedRules(tester *testing.T) {
	for _, name := range []string{"log4j-reachability.yaml", "java-taint-path.yaml"} {
		compiled, err := LoadFile(filepath.Join("testdata", name), "java")
		if err != nil {
			tester.Fatalf("%s: %v", name, err)
		}
		if len(compiled) != 1 || len(compiled[0].Sources) == 0 || len(compiled[0].Sinks) == 0 {
			tester.Fatalf("%s: %+v", name, compiled)
		}
	}
}

func TestRejectsUnsupported(tester *testing.T) {
	head := "rules:\n  - id: r\n    mode: taint\n    languages: [java]\n    severity: ERROR\n    message: m\n"
	cases := map[string]string{
		"search mode":  strings.Replace(head, "mode: taint", "mode: search", 1) + "    pattern-sources:\n      - pattern: $A.getParameter(...)\n    pattern-sinks:\n      - pattern: $L.info(...)\n",
		"unknown key":  head + "    pattern-propagators: []\n    pattern-sources:\n      - pattern: $A.getParameter(...)\n    pattern-sinks:\n      - pattern: $L.info(...)\n",
		"no sinks":     head + "    pattern-sources:\n      - pattern: $A.getParameter(...)\n",
		"wrong lang":   strings.Replace(head, "[java]", "[python]", 1) + "    pattern-sources:\n      - pattern: $A.getParameter(...)\n    pattern-sinks:\n      - pattern: $L.info(...)\n",
		"bad severity": strings.Replace(head, "ERROR", "LOUD", 1) + "    pattern-sources:\n      - pattern: $A.getParameter(...)\n    pattern-sinks:\n      - pattern: $L.info(...)\n",
		"odd pattern":  head + "    pattern-sources:\n      - pattern: if ($X) { ... }\n    pattern-sinks:\n      - pattern: $L.info(...)\n",
	}
	for name, source := range cases {
		if _, err := Parse([]byte(source), "java"); err == nil {
			tester.Errorf("%s: accepted", name)
		}
	}
}
