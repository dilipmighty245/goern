package cli

import (
	"context"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
)

func callGraphCommand() *cobra.Command {
	var roots, direction string
	var options query.CallGraphOptions
	var timeout time.Duration
	command := &cobra.Command{Use: "callgraph <graph.cpg>", Short: "List the call graph below or above the methods whose full name matches a regular expression", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, arguments []string) error {
		if timeout <= 0 {
			return usage("--timeout must be positive")
		}
		switch direction {
		case "callees":
			options.Direction = query.Callees
		case "callers":
			options.Direction = query.Callers
		default:
			return usage("--direction must be callees or callers")
		}
		if roots == "" {
			return usage("--full-name-regex is required")
		}
		options.Roots = roots
		if options.MaxDepth < 1 || options.MaxDepth > query.MaxCallGraphDepth {
			return usage("--max-depth must be 1..%d", query.MaxCallGraphDepth)
		}
		if options.MaxEdges < 1 || options.MaxEdges > query.MaxCallGraphEdges {
			return usage("--limit must be 1..%d", query.MaxCallGraphEdges)
		}
		ctx, cancel := context.WithTimeout(command.Context(), timeout)
		defer cancel()
		store, err := graph.Open(arguments[0])
		if err != nil {
			return err
		}
		defer store.Close()
		result, err := query.BuildCallGraph(ctx, store, options)
		if err != nil {
			if ctx.Err() == nil {
				return usage("%v", err)
			}
			return err
		}
		if len(result.Roots) == 0 {
			return usage("no %s matches --full-name-regex %q", rootKind(options.Direction), roots)
		}
		encoder := json.NewEncoder(command.OutOrStdout())
		type edgeRecord struct {
			Type     string        `json:"type"`
			Depth    int           `json:"depth"`
			Caller   string        `json:"caller"`
			Callee   string        `json:"callee"`
			Resolved bool          `json:"resolved"`
			Call     schema.NodeID `json:"call"`
			File     string        `json:"file,omitempty"`
			Line     uint32        `json:"line,omitempty"`
			Code     string        `json:"code,omitempty"`
		}
		for _, edge := range result.Edges {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := encoder.Encode(edgeRecord{"edge", edge.Depth, edge.Caller, edge.Callee, edge.Resolved, edge.Call,
				store.String(edge.Call, schema.Filename), store.Uint(edge.Call, schema.LineNumber),
				clipText(store.String(edge.Call, schema.Code), 240)}); err != nil {
				return err
			}
		}
		return encoder.Encode(struct {
			Type      string   `json:"type"`
			Direction string   `json:"direction"`
			Roots     []string `json:"roots"`
			Edges     int      `json:"edges"`
			Truncated bool     `json:"truncated"`
			Reasons   []string `json:"reasons,omitempty"`
		}{"summary", direction, result.Roots, len(result.Edges), result.Truncated, result.Reasons})
	}}
	flags := command.Flags()
	flags.StringVar(&roots, "full-name-regex", "", "Regular expression the root's whole full name must match, for example org[.]slf4j[.]Logger[.]info:.*")
	flags.StringVar(&direction, "direction", "callees", "callees (what the roots call) or callers (who reaches the roots)")
	flags.IntVar(&options.MaxDepth, "max-depth", 3, "Call hops to follow; 1 lists only the direct calls or callers")
	flags.IntVar(&options.MaxEdges, "limit", 1000, "Maximum call sites to return")
	flags.DurationVar(&timeout, "timeout", 30*time.Second, "Traversal deadline")
	return command
}

func rootKind(direction query.Direction) string {
	if direction == query.Callers {
		return "call target"
	}
	return "method"
}

func clipText(value string, maximum int) string {
	if len(value) <= maximum {
		return value
	}
	end := maximum
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}
