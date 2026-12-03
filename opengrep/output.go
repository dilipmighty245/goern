package opengrep

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Position is a line and column in the shape of `opengrep scan --json`. Offset is not known to the graph
// and is 0.
type Position struct {
	Line   int `json:"line"`
	Col    int `json:"col"`
	Offset int `json:"offset"`
}

// Location is a span of a file.
type Location struct {
	Path  string   `json:"path"`
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// TraceNode is a location and the code at it.
type TraceNode struct {
	Location Location `json:"location"`
	Content  string   `json:"content"`
}

// DataflowTrace is the taint trace of a finding. The source and sink are `["CliLoc", [location, content]]`
// as OpenGrep writes them.
type DataflowTrace struct {
	TaintSource      []any       `json:"taint_source"`
	IntermediateVars []TraceNode `json:"intermediate_vars"`
	TaintSink        []any       `json:"taint_sink"`
}

// Extra is the extra object of a finding.
type Extra struct {
	Message       string         `json:"message"`
	Severity      string         `json:"severity"`
	Lines         string         `json:"lines"`
	Metadata      map[string]any `json:"metadata"`
	DataflowTrace *DataflowTrace `json:"dataflow_trace,omitempty"`
	EngineKind    string         `json:"engine_kind"`
	// Evidence is how the sink call was resolved: cpg-resolved or cpg-name-only (a Goern field).
	Evidence string `json:"goern_evidence"`
}

// Match is one element of results[].
type Match struct {
	CheckID string   `json:"check_id"`
	Path    string   `json:"path"`
	Start   Position `json:"start"`
	End     Position `json:"end"`
	Extra   Extra    `json:"extra"`
}

// RuleSummary is what a rule selected, so that an empty result can be told from a rule that matched
// nothing to look at.
type RuleSummary struct {
	ID        string   `json:"id"`
	Sources   int      `json:"sources"`
	Sinks     int      `json:"sinks"`
	Findings  int      `json:"findings"`
	Truncated bool     `json:"flow_truncated"`
	Reasons   []string `json:"truncation_reasons,omitempty"`
}

// Report is the JSON document. results, errors and paths follow `opengrep scan --json`; goern holds the
// fields only Goern has.
type Report struct {
	Version string       `json:"version"`
	Results []Match      `json:"results"`
	Errors  []any        `json:"errors"`
	Paths   ScannedPaths `json:"paths"`
	Goern   GoernSection `json:"goern"`
}

// ScannedPaths is the paths object.
type ScannedPaths struct {
	Scanned []string `json:"scanned"`
	Skipped []any    `json:"skipped,omitempty"`
}

// GoernSection carries what the OpenGrep format has no field for.
type GoernSection struct {
	Rules []RuleSummary `json:"rules"`
	// Truncated is set when any flow search hit a bound; a report without findings is then not a proof of
	// absence.
	Truncated bool     `json:"flow_truncated"`
	Notes     []string `json:"notes"`
}

const notEstablished = "a flow search hit a bound: a rule with no findings is NOT ESTABLISHED clean; raise --max-states, --max-paths or --scratch-bytes"

const noModel = "no findings means no modeled path was found within the flow budgets and the Goern flow models; it does not establish that the code is safe"

// BuildReport turns run results into the document.
func BuildReport(store *graph.Graph, results []Result, version string) Report {
	report := Report{Version: version, Results: []Match{}, Errors: []any{}, Goern: GoernSection{Rules: []RuleSummary{}, Notes: []string{}}}
	scanned := map[string]bool{}
	total := 0
	for _, result := range results {
		summary := RuleSummary{ID: result.Rule.Rule.ID, Sources: result.Sources, Sinks: result.Sinks, Findings: len(result.Findings), Truncated: result.Truncated, Reasons: result.Reasons}
		report.Goern.Rules = append(report.Goern.Rules, summary)
		report.Goern.Truncated = report.Goern.Truncated || result.Truncated
		total += len(result.Findings)
		for _, finding := range result.Findings {
			match := buildMatch(store, result.Rule, finding)
			scanned[match.Path] = true
			report.Results = append(report.Results, match)
		}
	}
	for path := range scanned {
		report.Paths.Scanned = append(report.Paths.Scanned, path)
	}
	sort.Strings(report.Paths.Scanned)
	if report.Paths.Scanned == nil {
		report.Paths.Scanned = []string{}
	}
	sort.SliceStable(report.Results, func(i, j int) bool {
		a, b := report.Results[i], report.Results[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Start.Line != b.Start.Line {
			return a.Start.Line < b.Start.Line
		}
		if a.Start.Col != b.Start.Col {
			return a.Start.Col < b.Start.Col
		}
		return a.CheckID < b.CheckID
	})
	if report.Goern.Truncated {
		report.Goern.Notes = append(report.Goern.Notes, notEstablished)
	}
	if total == 0 {
		report.Goern.Notes = append(report.Goern.Notes, noModel)
	}
	return report
}

func location(store *graph.Graph, node schema.NodeID) Location {
	line := int(store.Uint(node, schema.LineNumber))
	column := int(store.Uint(node, schema.ColumnNumber))
	endLine, endColumn := int(store.Uint(node, schema.LineNumberEnd)), int(store.Uint(node, schema.ColumnNumberEnd))
	if endLine == 0 {
		endLine, endColumn = line, column
	}
	return Location{
		Path:  store.String(node, schema.Filename),
		Start: Position{Line: line, Col: column},
		End:   Position{Line: endLine, Col: endColumn},
	}
}

// traceNode describes a node; one without a file name takes the file of fallback.
func traceNode(store *graph.Graph, node, fallback schema.NodeID) TraceNode {
	where := location(store, node)
	if where.Path == "" {
		where.Path = store.String(fallback, schema.Filename)
	}
	return TraceNode{Location: where, Content: store.String(node, schema.Code)}
}

func buildMatch(store *graph.Graph, rule Compiled, finding Finding) Match {
	sink := location(store, finding.Sink)
	metadata := rule.Rule.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	trace := &DataflowTrace{IntermediateVars: []TraceNode{}}
	source := traceNode(store, finding.Source, finding.Sink)
	trace.TaintSource = []any{"CliLoc", []any{source.Location, source.Content}}
	sinkNode := traceNode(store, finding.Sink, finding.Sink)
	trace.TaintSink = []any{"CliLoc", []any{sinkNode.Location, sinkNode.Content}}
	for index, node := range finding.Path {
		if index == 0 || index == len(finding.Path)-1 {
			continue
		}
		if store.Uint(node, schema.LineNumber) == 0 {
			continue
		}
		trace.IntermediateVars = append(trace.IntermediateVars, traceNode(store, node, finding.Sink))
	}
	return Match{
		CheckID: rule.Rule.ID,
		Path:    sink.Path,
		Start:   sink.Start,
		End:     sink.End,
		Extra: Extra{
			Message:       strings.TrimSpace(rule.Rule.Message),
			Severity:      strings.ToUpper(rule.Rule.Severity),
			Lines:         store.String(finding.Sink, schema.Code),
			Metadata:      metadata,
			DataflowTrace: trace,
			EngineKind:    "goern-taint",
			Evidence:      finding.Evidence,
		},
	}
}

// WriteText writes one line per finding and a summary per rule.
func WriteText(out io.Writer, report Report) error {
	for _, match := range report.Results {
		if _, err := fmt.Fprintf(out, "%s:%d:%d: %s [%s] %s\n", match.Path, match.Start.Line, match.Start.Col, match.CheckID, match.Extra.Severity, strings.ReplaceAll(match.Extra.Message, "\n", " ")); err != nil {
			return err
		}
	}
	for _, rule := range report.Goern.Rules {
		if _, err := fmt.Fprintf(out, "rule %s: %d sources, %d sinks, %d findings, truncated=%t\n", rule.ID, rule.Sources, rule.Sinks, rule.Findings, rule.Truncated); err != nil {
			return err
		}
	}
	for _, note := range report.Goern.Notes {
		if _, err := fmt.Fprintf(out, "note: %s\n", note); err != nil {
			return err
		}
	}
	return nil
}
