package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"goern/cpg/graph"
	"goern/passes"
	"goern/query"
)

type callPathAnalysis struct {
	Language          string `json:"language"`
	SyntaxErrors      uint32 `json:"syntax_errors"`
	UnknownConstructs uint32 `json:"unknown_constructs"`
	ResolvedCalls     int    `json:"resolved_calls"`
	UnresolvedCalls   int    `json:"unresolved_calls"`
	CandidateCapHits  int    `json:"candidate_cap_hits"`
}

func callPathsCommand() *cobra.Command {
	var options query.CallPathOptions
	var format string
	var timeout time.Duration
	var flowFlags callPathFlowFlags
	command := &cobra.Command{
		Use: "callpaths <graph.cpg>", Short: "Report representative entry-point-to-sink call paths with graph evidence",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if err := query.ValidateCallPathOptions(options); err != nil {
				return usage("%v", err)
			}
			if format != "json" && format != "text" {
				return usage("--format must be json or text")
			}
			if timeout <= 0 {
				return usage("--timeout must be positive")
			}
			if err := flowFlags.validate(command); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(command.Context(), timeout)
			defer cancel()
			store, err := graph.Open(arguments[0])
			if err != nil {
				return err
			}
			defer store.Close()
			provenance, err := passes.ReadProvenance(store)
			if err != nil {
				return fmt.Errorf("call paths require --with-dataflow: %w", err)
			}
			analysis := callPathAnalysis{
				Language: provenance.Report.Language, SyntaxErrors: provenance.Report.SyntaxErrors,
				UnknownConstructs: provenance.Report.UnknownConstructs, ResolvedCalls: provenance.Report.ResolvedCalls,
				UnresolvedCalls: provenance.Report.UnresolvedCalls, CandidateCapHits: provenance.Report.CandidateCapHits,
			}
			result, err := query.BuildCallPaths(ctx, store, options)
			if err != nil {
				return err
			}
			if err := flowFlags.correlate(ctx, store, &result); err != nil {
				return err
			}
			limitations := []string{
				"Call paths alone do not establish input-to-argument flow; runtime execution and exploitability are not established.",
				"CALL edges may use heuristic linking or include multiple dispatch targets; inferred-target denotes a terminal name without a CALL edge.",
				"Default entry points cover method-level Spring mappings and DGS annotations; unresolved simple annotation names are candidates.",
				"Inherited and composed annotations, framework callbacks, reflection, missing types and parse errors can leave gaps.",
				"An empty report does not establish safety; paths are shortest representatives, not all possible paths.",
			}
			if format == "text" {
				for _, path := range result.Paths {
					if err := ctx.Err(); err != nil {
						return err
					}
					if _, err := fmt.Fprintf(command.OutOrStdout(), "CANDIDATE %s [%s; %s] (%s:%d)\n",
						path.EntryPoint.FullName, path.EntryPoint.Kind, path.EntryPoint.Evidence, path.EntryPoint.File, path.EntryPoint.Line); err != nil {
						return err
					}
					for _, step := range path.Steps {
						if _, err := fmt.Fprintf(command.OutOrStdout(), "  -> %s [%s] (%s:%d)\n", step.Callee, step.Evidence, step.File, step.Line); err != nil {
							return err
						}
					}
					if err := renderCallPathFlow(command.OutOrStdout(), path.Flow); err != nil {
						return err
					}
				}
				if _, err := fmt.Fprintf(command.OutOrStdout(), "Summary: %d entry points, %d sink targets at call sites, %d representative paths; truncated=%t reasons=%v\n",
					result.EntryPoints, result.SinkSites, len(result.Paths), result.Truncated, result.Reasons); err != nil {
					return err
				}
				if err := renderCallPathFlowSummary(command.OutOrStdout(), result.Flow); err != nil {
					return err
				}
				if _, err := fmt.Fprintf(command.OutOrStdout(), "Analysis: %s, %d syntax errors, %d unknown constructs, %d unresolved calls, %d candidate-cap hits\n",
					analysis.Language, analysis.SyntaxErrors, analysis.UnknownConstructs, analysis.UnresolvedCalls, analysis.CandidateCapHits); err != nil {
					return err
				}
				for _, limitation := range limitations {
					if _, err := fmt.Fprintln(command.OutOrStdout(), limitation); err != nil {
						return err
					}
				}
				return nil
			}
			encoder := json.NewEncoder(command.OutOrStdout())
			for _, path := range result.Paths {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := encoder.Encode(struct {
					Type string `json:"type"`
					query.CallPath
				}{"path", path}); err != nil {
					return err
				}
			}
			return encoder.Encode(struct {
				Type        string                     `json:"type"`
				EntryPoints int                        `json:"entry_points"`
				SinkSites   int                        `json:"sink_sites"`
				Paths       int                        `json:"paths"`
				Edges       int                        `json:"edges"`
				States      int                        `json:"states"`
				Truncated   bool                       `json:"truncated"`
				Reasons     []string                   `json:"reasons,omitempty"`
				Enumeration string                     `json:"enumeration"`
				Limitations []string                   `json:"limitations"`
				Analysis    callPathAnalysis           `json:"analysis"`
				Flow        *query.CallPathFlowSummary `json:"flow,omitempty"`
			}{"summary", result.EntryPoints, result.SinkSites, len(result.Paths), result.Edges, result.States,
				result.Truncated, result.Reasons, "shortest representative per entry method, sink call site and target", limitations, analysis, result.Flow})
		},
	}
	flags := command.Flags()
	flags.StringVar(&options.SinkFullNameRegex, "sink-full-name-regex", "", "Regular expression over the sink's whole full name (required)")
	flags.StringVar(&options.EntryFullNameRegex, "entry-full-name-regex", "", "Select entry methods by whole full name instead of Spring/DGS annotations")
	flags.IntVar(&options.MaxDepth, "max-depth", 6, "Maximum call hops (1..256)")
	flags.IntVar(&options.MaxEdges, "max-edges", 100000, "Maximum call graph records (1..1000000)")
	flags.IntVar(&options.MaxStates, "max-states", 100000, "Maximum traversal states shared across sink sites (1..5000000)")
	flags.IntVar(&options.MaxPaths, "max-paths", 1000, "Maximum representative paths (1..10000)")
	flags.StringVar(&format, "format", "json", "Output format: json (JSONL) or text")
	flags.DurationVar(&timeout, "timeout", 30*time.Second, "Query and rendering deadline")
	flowFlags.register(command)
	return command
}
