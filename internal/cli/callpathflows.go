package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
)

type callPathFlowFlags struct {
	enabled    bool
	sourceKind string
	timeout    time.Duration
	options    query.CallPathFlowOptions
}

func (flow *callPathFlowFlags) register(command *cobra.Command) {
	flags := command.Flags()
	flags.BoolVar(&flow.enabled, "with-flows", false, "Correlate and rank returned candidates by modeled entry-to-sink-argument flows")
	flags.StringVar(&flow.sourceKind, "flow-source-kind", "METHOD_PARAMETER_IN", "Flow source kind: METHOD_PARAMETER_IN or CALL, within returned entry methods")
	flags.StringVar(&flow.options.SourceName, "flow-source-name", "", "Exact flow source node name, replacing the default annotation code selector")
	flags.StringVar(&flow.options.SourceCodeRegex, "flow-source-code", "@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\\b", "Flow source CODE regex")
	flags.Int32Var(&flow.options.SinkArgument, "flow-sink-argument", 0, "Sink argument index; 0 selects all positive indexes for any matched symbol")
	flags.IntVar(&flow.options.Traversal.MaxStates, "flow-max-states", 100000, "Shared flow state budget (0 uses the taint engine default)")
	flags.IntVar(&flow.options.Traversal.MaxPaths, "flow-max-paths", 1000, "Maximum flow witnesses (0 uses the taint engine default)")
	flags.IntVar(&flow.options.Traversal.MaxDepth, "flow-max-depth", 256, "Maximum value-flow path length")
	flags.IntVar(&flow.options.Traversal.MaxCallDepth, "flow-max-call-depth", 8, "Maximum nested value-flow call contexts")
	flags.Int64Var(&flow.options.Traversal.MaxScratchBytes, "flow-scratch-bytes", 512<<20, "Flow query scratch reservation budget")
	flags.DurationVar(&flow.timeout, "flow-timeout", 10*time.Second, "Flow subquery deadline; partial results remain explicitly not established")
	command.MarkFlagsMutuallyExclusive("flow-source-name", "flow-source-code")
}

func (flow *callPathFlowFlags) validate(command *cobra.Command) error {
	if !flow.enabled {
		var dependent string
		command.Flags().Visit(func(flag *pflag.Flag) {
			if strings.HasPrefix(flag.Name, "flow-") {
				dependent = flag.Name
			}
		})
		if dependent != "" {
			return usage("--%s requires --with-flows", dependent)
		}
		return nil
	}
	kind, ok := schema.ParseNodeKind(strings.ToUpper(flow.sourceKind))
	if !ok {
		return usage("invalid --flow-source-kind")
	}
	flow.options.SourceKind = kind
	if command.Flags().Changed("flow-source-name") {
		flow.options.SourceCodeRegex = ""
	}
	if flow.timeout <= 0 {
		return usage("--flow-timeout must be positive")
	}
	if err := query.ValidateCallPathFlowOptions(flow.options); err != nil {
		return usage("%v", err)
	}
	return nil
}

func (flow *callPathFlowFlags) correlate(ctx context.Context, store *graph.Graph, result *query.CallPathResult) error {
	if !flow.enabled {
		return nil
	}
	flowContext, cancel := context.WithTimeout(ctx, flow.timeout)
	defer cancel()
	return query.CorrelateCallPathFlows(flowContext, store, result, flow.options)
}

func renderCallPathFlow(output io.Writer, flow *query.CallPathFlow) error {
	if flow == nil {
		return nil
	}
	if _, err := fmt.Fprintf(output, "  Flow: %s; sources=%d arguments=%d truncated=%t reasons=%v; displayed call route not verified\n",
		flow.Status, flow.SourceCount, flow.ArgumentCount, flow.Truncated, flow.Reasons); err != nil {
		return err
	}
	for _, witness := range flow.Witnesses {
		if _, err := fmt.Fprintf(output, "    %s (%s:%d) -> argument %d: %s (%s:%d); uncertain_calls=%v argument_assumptions=%v unknown_constructs=%v\n",
			clipText(witness.Source.Code, 240), witness.Source.File, witness.Source.Line,
			witness.ArgumentIndex, clipText(witness.SinkArgument.Code, 240), witness.SinkArgument.File, witness.SinkArgument.Line,
			witness.UncertainCalls, witness.ArgumentFlows, witness.UnknownConstructs); err != nil {
			return err
		}
	}
	return nil
}

func renderCallPathFlowSummary(output io.Writer, flow *query.CallPathFlowSummary) error {
	if flow == nil {
		return nil
	}
	_, err := fmt.Fprintf(output, "Flow correlation: %d with flows, %d no flow found, %d not established, %d no selected sources, %d no selected arguments; truncated=%t reasons=%v\nScope: %s. Zero flows is not a safety verdict.\n",
		flow.PathsWithFlows, flow.NoFlowFoundPaths, flow.NotEstablishedPaths, flow.NoSourcePaths, flow.NoArgumentPaths,
		flow.Truncated, flow.Reasons, flow.Scope)
	return err
}
