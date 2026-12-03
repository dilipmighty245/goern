package report

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
	"goern/query/taint"
)

const selectLimit = 10000

// Line is one source or application sink with where it is and how it was found.
type Line struct {
	File          string `json:"file"`
	Line          uint32 `json:"line"`
	Code          string `json:"code"`
	Evidence      string `json:"evidence"` // cpg-resolved | cpg-name-only | cpg-syntactic
	Label         string `json:"label,omitempty"`
	Reachable     *bool  `json:"reachable,omitempty"`
	FlowTruncated *bool  `json:"flow_truncated,omitempty"`
}

// SinkSummary counts one sink label. RequiresBinding is set for a sink that reaches the component only
// through a binding; such a sink is kept out of the un-suffixed totals.
type SinkSummary struct {
	Label           string   `json:"label"`
	RequiresBinding []string `json:"requires_binding,omitempty"`
	Calls           int      `json:"application_sink_calls"`
	Arguments       int      `json:"application_sink_arguments"`
	Reachable       int      `json:"source_to_application_sink_reachable"`
	// Truncated is set when the flow search for this label hit a bound; Reachable is then a lower bound
	// (ReachableStatus "lower_bound") or, with no path, not established (ReachableStatus "not_established").
	Truncated         bool     `json:"flow_truncated,omitempty"`
	TruncationReasons []string `json:"truncation_reasons,omitempty"`
	ReachableStatus   string   `json:"reachable_status,omitempty"`
}

// Truncation summarises the bounds a report's flow searches hit. Reasons are the taint engine's names
// (states, paths, call_depth, path_depth) plus deadline and scratch_bytes, sorted.
type Truncation struct {
	Reasons          []string `json:"reasons"`
	TruncatedQueries int      `json:"truncated_queries"`
	Queries          int      `json:"queries"`
}

// FlowSection is the code half of the report.
type FlowSection struct {
	Sources        []Line        `json:"sources"`
	SinkCalls      []Line        `json:"application_sink_calls"`
	SinkArguments  []Line        `json:"application_sink_arguments"`
	Sinks          []SinkSummary `json:"sinks"`
	Reachable      int           `json:"source_to_application_sink_reachable"`
	SourceSinkPair int           `json:"source_sink_pairs"`
	Truncated      bool          `json:"flow_truncated"`
	// ReachableStatus qualifies Reachable and SourceSinkPair when a search behind them was truncated.
	ReachableStatus string      `json:"reachable_status,omitempty"`
	Truncation      *Truncation `json:"truncation,omitempty"`
	Notes           []string    `json:"notes"`
}

const k11Truncated = "the flow search hit a bound: a reachable count is a lower bound and a 0 is NOT ESTABLISHED, not an absence of flows; raise the bounds named on the TRUNCATION line"

const k11 = "0 reachable means no modeled path was found within the flow budgets and the Goern flow models; it does not establish that the code is safe"

func describe(store *graph.Graph, node schema.NodeID, evidence string) Line {
	file := store.String(node, schema.Filename)
	return Line{File: file, Line: store.Uint(node, schema.LineNumber), Code: store.String(node, schema.Code), Evidence: evidence}
}

func callEvidence(store *graph.Graph, node schema.NodeID) string {
	if strings.Contains(store.String(node, schema.MethodFullName), "<unresolved") {
		return "cpg-name-only"
	}
	return "cpg-resolved"
}

func sortLines(lines []Line) {
	sort.SliceStable(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Code < b.Code
	})
}

// Flows selects the spec's sources and sinks in the graph and runs the bounded backward flow
// query once per sink label.
func Flows(ctx context.Context, store *graph.Graph, spec Spec) (FlowSection, error) {
	section := FlowSection{Sources: []Line{}, SinkCalls: []Line{}, SinkArguments: []Line{}, Notes: []string{}, Sinks: []SinkSummary{}}
	var sources []schema.NodeID
	sourceEvidence := map[schema.NodeID]string{}
	for _, source := range spec.Sources {
		kind, _ := schema.ParseNodeKind(strings.ToUpper(source.Kind))
		found, err := query.Select(ctx, store, query.Selector{Kind: kind, Name: source.Name, CodeRegex: source.CodeRegex}, selectLimit)
		if err != nil {
			return section, err
		}
		for _, node := range found {
			if _, seen := sourceEvidence[node]; seen {
				continue
			}
			evidence := "cpg-syntactic"
			if kind == schema.Call {
				evidence = callEvidence(store, node)
			}
			sourceEvidence[node] = evidence
			sources = append(sources, node)
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i] < sources[j] })
	for _, node := range sources {
		section.Sources = append(section.Sources, describe(store, node, sourceEvidence[node]))
	}
	sortLines(section.Sources)

	options := spec.Flow.options()
	first, end := store.NodeRange(schema.Call)
	reachedSources := map[schema.NodeID]bool{}
	reachableArguments := 0
	queries, truncatedQueries := 0, 0
	var truncationReasons []string
	unconditionalTruncated := false
	for _, sink := range spec.Sinks {
		summary := SinkSummary{Label: sink.Label, RequiresBinding: sink.RequiresBinding}
		callsBefore, argumentsBefore := len(section.SinkCalls), len(section.SinkArguments)
		conditional := len(sink.RequiresBinding) > 0
		reachedHere := 0
		finish := func() {
			summary.Calls = len(section.SinkCalls) - callsBefore
			summary.Arguments = len(section.SinkArguments) - argumentsBefore
			summary.Reachable = reachedHere
			if summary.Truncated {
				summary.ReachableStatus = lowerBoundOrNot(reachedHere)
			}
			section.Sinks = append(section.Sinks, summary)
		}
		pattern, err := regexp.Compile(`^(?:` + sink.FullNameRegex + `)$`)
		if err != nil {
			return section, err
		}
		var arguments []schema.NodeID
		argumentCall := map[schema.NodeID]schema.NodeID{}
		for call := first; call < end; call++ {
			if call&0x3ff == 0 {
				// An expired deadline is reported as a truncation of the flow query below, not as a failure.
				if err := ctx.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
					return section, err
				}
			}
			if !pattern.MatchString(store.String(call, schema.MethodFullName)) {
				continue
			}
			evidence := callEvidence(store, call)
			line := describe(store, call, evidence)
			line.Label = sink.Label
			section.SinkCalls = append(section.SinkCalls, line)
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				node := cursor.Node()
				if store.Int(node, schema.ArgumentIndex) > 0 {
					arguments = append(arguments, node)
					argumentCall[node] = call
				}
			}
		}
		if len(arguments) == 0 {
			finish()
			continue
		}
		queries++
		result, err := taint.ReachableByFlows(ctx, store, arguments, sources, options)
		switch {
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded):
			result.Truncated, result.Reasons = true, append(result.Reasons, "deadline")
		case strings.HasPrefix(err.Error(), scratchRefusal):
			result = taint.Result{Truncated: true, Reasons: []string{"scratch_bytes"}}
		default:
			return section, err
		}
		reached := map[schema.NodeID]bool{}
		for _, path := range result.Paths {
			if len(path.Nodes) == 0 {
				continue
			}
			reached[path.Nodes[len(path.Nodes)-1]] = true
			if !conditional {
				reachedSources[path.Nodes[0]] = true
			}
		}
		if result.Truncated {
			section.Truncated = true
			truncatedQueries++
			summary.Truncated, summary.TruncationReasons = true, result.Reasons
			for _, reason := range result.Reasons {
				if !slices.Contains(truncationReasons, reason) {
					truncationReasons = append(truncationReasons, reason)
				}
			}
			section.Notes = append(section.Notes, fmt.Sprintf("sink %s: flow truncated (%s)", sink.Label, strings.Join(result.Reasons, "; ")))
		}
		for _, argument := range arguments {
			call := argumentCall[argument]
			line := describe(store, call, callEvidence(store, call))
			line.Label = sink.Label
			line.Code = store.String(argument, schema.Code)
			if line.Code == "" {
				line.Code = store.String(call, schema.Code)
			}
			hit, truncated := reached[argument], result.Truncated
			line.Reachable, line.FlowTruncated = &hit, &truncated
			if hit {
				reachedHere++
				if !conditional {
					reachableArguments++
				}
			}
			section.SinkArguments = append(section.SinkArguments, line)
		}
		finish()
	}
	sortLines(section.SinkCalls)
	sortLines(section.SinkArguments)
	section.Reachable = reachableArguments
	section.SourceSinkPair = len(reachedSources)
	for _, summary := range section.Sinks {
		unconditionalTruncated = unconditionalTruncated || (summary.Truncated && len(summary.RequiresBinding) == 0)
	}
	if unconditionalTruncated {
		section.ReachableStatus = lowerBoundOrNot(reachableArguments)
	}
	if truncatedQueries > 0 {
		sort.Strings(truncationReasons)
		section.Truncation = &Truncation{Reasons: truncationReasons, TruncatedQueries: truncatedQueries, Queries: queries}
	}
	if reachableArguments == 0 {
		section.Notes = append(section.Notes, k11)
		if unconditionalTruncated {
			section.Notes = append(section.Notes, k11Truncated)
		}
	}
	sort.Strings(section.Notes)
	return section, nil
}

// scratchRefusal starts the error taint returns when the scratch estimate exceeds the budget before any search runs.
const scratchRefusal = "taint: scratch reservation"

func lowerBoundOrNot(reached int) string {
	if reached > 0 {
		return "lower_bound"
	}
	return "not_established"
}
