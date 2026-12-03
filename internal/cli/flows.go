package cli

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
	"goern/query/taint"
)

func flowsCommand() *cobra.Command {
	var source, sink query.Selector
	var sourceKind, argumentName string
	var argument int32
	var options taint.Options
	var recursion string
	var timeout time.Duration
	command := &cobra.Command{Use: "flows <graph.cpg>", Short: "Trace bounded backward value flows from sink arguments to selected sources", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, arguments []string) error {
		if timeout <= 0 {
			return usage("--timeout must be positive")
		}
		switch recursion {
		case "groups":
			options.Recursion = taint.RecursionGroups
		case "self":
			options.Recursion = taint.RecursionSelf
		case "none":
			options.Recursion = taint.RecursionNone
		default:
			return usage("--recursion must be groups, self or none")
		}
		if err := taint.ValidateOptions(options); err != nil {
			return usage("%v", err)
		}
		kind, ok := schema.ParseNodeKind(strings.ToUpper(sourceKind))
		if !ok {
			return usage("invalid --source-kind")
		}
		source.Kind = kind
		sink.Kind = schema.Call
		if sink.Name == "" && sink.FullNameRegex == "" {
			return usage("--sink-name or --sink-full-name-regex is required")
		}
		if source.CodeRegex == "" && source.Name == "" {
			return usage("--source-code or --source-name is required")
		}
		ctx, cancel := context.WithTimeout(command.Context(), timeout)
		defer cancel()
		store, err := graph.Open(arguments[0])
		if err != nil {
			return err
		}
		defer store.Close()
		sources, err := query.Select(ctx, store, source, 10000)
		if err != nil {
			return err
		}
		calls, err := query.Select(ctx, store, sink, 10000)
		if err != nil {
			return err
		}
		var sinks []schema.NodeID
		for _, call := range calls {
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				node := cursor.Node()
				if (argumentName != "" && store.String(node, schema.ArgumentName) == argumentName) || (argumentName == "" && store.Int(node, schema.ArgumentIndex) == argument) {
					sinks = append(sinks, node)
				}
			}
		}
		result, err := taint.ReachableByFlows(ctx, store, sinks, sources, options)
		if err != nil {
			return err
		}
		type renderedPath struct {
			Elements  []nodeRecord    `json:"elements"`
			CallSites []schema.NodeID `json:"call_sites,omitempty"`
			Uncertain []schema.NodeID `json:"uncertain_calls,omitempty"`
		}
		rendered := make([]renderedPath, 0, len(result.Paths))
		for _, path := range result.Paths {
			item := renderedPath{CallSites: path.CallSites, Uncertain: path.UncertainCalls}
			for _, node := range path.Nodes {
				item.Elements = append(item.Elements, describeNode(store, node, 0, 4096))
			}
			rendered = append(rendered, item)
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(struct {
			SourceCount int            `json:"source_count"`
			SinkCount   int            `json:"sink_argument_count"`
			Result      taint.Result   `json:"result"`
			Paths       []renderedPath `json:"paths"`
		}{len(sources), len(sinks), result, rendered})
	}}
	flags := command.Flags()
	flags.StringSliceVar(&options.DependencyPrefixes, "dependency-prefix", nil, "Relative dependency source directory (repeat or comma-separate)")
	flags.StringVar(&sourceKind, "source-kind", "CALL", "Source node kind")
	flags.StringVar(&source.Name, "source-name", "", "Exact source name")
	flags.StringVar(&source.Method, "source-method", "", "Containing source method name")
	flags.StringVar(&source.CodeRegex, "source-code", "", "Source CODE regular expression")
	flags.StringVar(&source.File, "source-file", "", "Exact normalized relative source filename")
	flags.Uint32Var(&source.Line, "source-line", 0, "Source line (zero matches any)")
	flags.StringVar(&sink.Name, "sink-name", "", "Exact sink call name")
	flags.StringVar(&sink.FullNameRegex, "sink-full-name-regex", "", "Regular expression the sink call's whole full name must match, for example org[.]slf4j[.]Logger[.]warn:.*")
	flags.StringVar(&sink.File, "sink-file", "", "Exact normalized relative sink filename")
	flags.Uint32Var(&sink.Line, "sink-line", 0, "Sink call line (zero matches any)")
	flags.Int32Var(&argument, "sink-argument", 1, "Positional sink argument index")
	flags.StringVar(&argumentName, "sink-argument-name", "", "Keyword sink argument name")
	flags.IntVar(&options.MaxStates, "max-states", 100000, "Maximum visited context-sensitive states")
	flags.IntVar(&options.MaxDepth, "max-depth", 256, "Maximum backward path length")
	flags.IntVar(&options.MaxCallDepth, "max-call-depth", 8, "Maximum nested call-site contexts")
	flags.IntVar(&options.MaxPaths, "max-paths", 200, "Maximum returned representative paths")
	flags.StringVar(&recursion, "recursion", "groups", "Recursive calls: groups (collapse every recursion group), self (direct recursion only) or none")
	flags.Int64Var(&options.MaxScratchBytes, "scratch-bytes", 128<<20, "Query scratch reservation budget")
	flags.DurationVar(&timeout, "timeout", 30*time.Second, "Query deadline")
	return command
}
