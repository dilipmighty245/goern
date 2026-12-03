package report

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// Report is the whole dependency-flow report. Verdict is always REVIEW.
type Report struct {
	CVE          string            `json:"cve"`
	Component    string            `json:"component"`
	Dependencies DependencySection `json:"dependencies"`
	Flow         FlowSection       `json:"flow"`
	BindingFlows []ReachLine       `json:"binding_dependent_flows"`
	Verdict      string            `json:"verdict"`
	Disclaimer   string            `json:"disclaimer"`
}

const disclaimer = "REVIEW: a human decides. Evidence kinds are stated per line; name matches are not identity; a 0 is never a safe verdict."

// New assembles the report; the verdict is not computed from the evidence.
func New(spec Spec, dependencies DependencySection, flow FlowSection) Report {
	return Report{CVE: spec.CVE, Component: spec.Component.Group + ":" + spec.Component.Artifact,
		Dependencies: dependencies, Flow: flow, BindingFlows: reachLines(spec, dependencies, flow), Verdict: "REVIEW", Disclaimer: disclaimer}
}

func oneLine(code string) string { return strings.Join(strings.Fields(code), " ") }

func yesNo(present bool) string {
	if present {
		return "YES"
	}
	return "NO"
}

// WriteText renders the Joern-guide style line report.
func (report Report) WriteText(out io.Writer) error {
	var builder strings.Builder
	line := func(format string, arguments ...any) { fmt.Fprintf(&builder, format+"\n", arguments...) }
	deps := report.Dependencies
	line("CVE: %s", report.CVE)
	line("COMPONENT: %s", report.Component)
	line("COMPONENT_PRESENT_ASSERTION: %s (evidence=%s)", yesNo(deps.Present), orNone(deps.Evidence))
	line("DEPENDENCY_RELATIONSHIP: %s", deps.Relationship)
	line("REQUESTED_VERSION: %s", orNone(deps.RequestedVersion))
	line("RESOLVED_RUNTIME_VERSION: %s (evidence=%s)", deps.ResolvedVersion, orNone(deps.Evidence))
	if deps.SelectionReason != "" {
		line("SELECTION_REASON: %s", deps.SelectionReason)
	}
	if len(deps.Path) > 0 {
		line("DEPENDENCY_PATH: %s", strings.Join(deps.Path, " > "))
	}
	line("AFFECTED: %s (advisory=%s range=%s fixed=%s)", deps.Affected, orNone(deps.AdvisoryID), orNone(deps.MatchedRange), orNone(strings.Join(deps.FixedVersions, ",")))
	line("ADVISORY_NOTE: %s", deps.AdvisoryNote)
	line("MATCHING_DEPENDENCY_RECORDS: %d", len(deps.Entries))
	line("SUMMARY: %s", deps.Summary)
	for _, warning := range deps.Warnings {
		line("WARNING: %s", warning)
	}
	for _, method := range deps.Methods {
		line("CVE_SINK_IN_JAR: %s.%s | %s | evidence=%s", method.Class, method.Method, method.Status, method.Evidence)
	}
	flow := report.Flow
	conditional := map[string]bool{}
	for _, sink := range flow.Sinks {
		if len(sink.RequiresBinding) > 0 {
			conditional[sink.Label] = true
		}
	}
	unconditional := func(lines []Line) int {
		count := 0
		for _, entry := range lines {
			if !conditional[entry.Label] {
				count++
			}
		}
		return count
	}
	line("SOURCES: %d", len(flow.Sources))
	line("APPLICATION_SINK_CALLS: %d", unconditional(flow.SinkCalls))
	line("APPLICATION_SINK_ARGUMENTS: %d", unconditional(flow.SinkArguments))
	for _, sink := range flow.Sinks {
		key := labelKey(sink.Label)
		line("APPLICATION_SINK_CALLS_%s: %d", key, sink.Calls)
		line("APPLICATION_SINK_ARGUMENTS_%s: %d", key, sink.Arguments)
		line("SOURCE_TO_APPLICATION_SINK_REACHABLE_%s: %s", key, qualified(sink.Reachable, sink.ReachableStatus, sink.TruncationReasons))
	}
	for _, binding := range deps.Bindings {
		switch binding.Status {
		case "present":
			found := make([]string, 0, len(binding.Found))
			for _, entry := range binding.Found {
				found = append(found, fmt.Sprintf("%s:%s evidence=%s scope=%s", entry.Coordinate, entry.Version, entry.Evidence, orNone(entry.Scope)))
			}
			line("BINDING_EVIDENCE_%s: present (%s)", labelKey(binding.Label), strings.Join(found, "; "))
		default:
			line("BINDING_EVIDENCE_%s: %s (%s)", labelKey(binding.Label), binding.Status, binding.Reason)
		}
	}
	for _, reach := range report.BindingFlows {
		line("%s_FLOWS_REACH_LOG4J: %s (%s)", labelKey(strings.TrimSuffix(reach.Label, "-facade")), reach.Status, reach.Detail)
	}
	for _, source := range flow.Sources {
		line("SOURCE | %s | line=%d | %s | evidence=%s", source.File, source.Line, oneLine(source.Code), source.Evidence)
	}
	for _, sink := range flow.SinkCalls {
		line("APPLICATION_SINK | %s | line=%d | %s | evidence=%s | flow_truncated=%t | label=%s", sink.File, sink.Line, oneLine(sink.Code), sink.Evidence, flow.Truncated, sink.Label)
	}
	for _, argument := range flow.SinkArguments {
		line("SINK_ARGUMENT | %s | line=%d | %s | reachable=%t | flow_truncated=%t | label=%s", argument.File, argument.Line, oneLine(argument.Code), *argument.Reachable, *argument.FlowTruncated, argument.Label)
	}
	unconditionalReasons := []string{}
	for _, sink := range flow.Sinks {
		if sink.Truncated && len(sink.RequiresBinding) == 0 {
			for _, reason := range sink.TruncationReasons {
				if !slices.Contains(unconditionalReasons, reason) {
					unconditionalReasons = append(unconditionalReasons, reason)
				}
			}
		}
	}
	line("SOURCE_TO_APPLICATION_SINK_REACHABLE: %s", qualified(flow.Reachable, flow.ReachableStatus, unconditionalReasons))
	switch flow.ReachableStatus {
	case "lower_bound":
		line("SOURCE_SINK_PAIRS: %d (LOWER BOUND)", flow.SourceSinkPair)
	case "not_established":
		line("SOURCE_SINK_PAIRS: NOT ESTABLISHED")
	default:
		line("SOURCE_SINK_PAIRS: %d", flow.SourceSinkPair)
	}
	if flow.Truncation != nil {
		names := make([]string, 0, len(flow.Truncation.Reasons))
		for _, reason := range flow.Truncation.Reasons {
			names = append(names, boundName(reason))
		}
		line("TRUNCATION: %d of %d flow queries truncated; bounds hit: %s; raise %s", flow.Truncation.TruncatedQueries, flow.Truncation.Queries, strings.Join(names, ", "), raiseHint(flow.Truncation.Reasons))
	}
	for _, sink := range flow.Sinks {
		if conditional[sink.Label] && sink.Calls > 0 {
			line("NOTE: the unlabelled totals above leave out sink %s (needs a binding: %s); read its labelled lines", sink.Label, strings.Join(sink.RequiresBinding, ", "))
		}
	}
	for _, note := range flow.Notes {
		line("NOTE: %s", note)
	}
	line("VERDICT: %s", report.Verdict)
	line("DISCLAIMER: %s", report.Disclaimer)
	_, err := io.WriteString(out, builder.String())
	return err
}

// boundName is the user-facing name of a truncation reason.
func boundName(reason string) string {
	switch reason {
	case "states":
		return "max_states"
	case "paths":
		return "max_paths"
	case "call_depth":
		return "max_call_depth"
	case "path_depth":
		return "max_depth"
	}
	return reason
}

func boundNames(reasons []string) string {
	names := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		names = append(names, boundName(reason))
	}
	return strings.Join(names, ", ")
}

// raiseHint names what to raise: the spec's flow fields, and --timeout for a deadline.
func raiseHint(reasons []string) string {
	var fields []string
	deadline := false
	for _, reason := range reasons {
		if reason == "deadline" {
			deadline = true
		} else {
			fields = append(fields, "flow."+boundName(reason))
		}
	}
	text := ""
	switch len(fields) {
	case 0:
	case 1:
		text = fields[0] + " in the spec"
	default:
		text = strings.Join(fields[:len(fields)-1], ", ") + " and " + fields[len(fields)-1] + " in the spec"
	}
	switch {
	case deadline && text != "":
		return text + ", and --timeout"
	case deadline:
		return "--timeout"
	}
	return text
}

// qualified prints a reachable count; a count behind a truncated search is a lower bound, and a truncated 0 is not a 0.
func qualified(count int, status string, reasons []string) string {
	switch status {
	case "lower_bound":
		return fmt.Sprintf("%d (LOWER BOUND: flow search truncated by %s)", count, boundNames(reasons))
	case "not_established":
		return fmt.Sprintf("NOT ESTABLISHED (flow search truncated by %s; no path reported before the bound)", boundNames(reasons))
	}
	return fmt.Sprintf("%d", count)
}
