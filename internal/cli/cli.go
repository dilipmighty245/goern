// Package cli implements the Goern command interface without process-global
// flags or output streams, allowing embedding and isolated command tests.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/c"
	"goern/frontend/golang"
	"goern/frontend/java"
	"goern/frontend/javascript"
	"goern/frontend/python"
	"goern/passes"
	"goern/semantics"
)

type commandError struct {
	code    int
	message string
}

func (failure commandError) Error() string { return failure.message }

func usage(format string, values ...any) error {
	return commandError{2, fmt.Sprintf(format, values...)}
}

// Execute writes command output to stdout and one diagnostic on failure to
// stderr. Exit codes are 0 success, 1 operational failure, 2 usage error,
// 3 unsupported capability, 124 timeout and 130 cancellation.
func Execute(ctx context.Context, arguments []string, stdout, stderr io.Writer, version string) int {
	started := false
	root := &cobra.Command{
		Use: "goern", Version: version,
		Short: "Create source graphs and query Goern CPG files",
		Long: "Goern creates Go/Python AST graphs, enriches Python value flow and queries Goern .cpg files.\n" +
			"See goern capabilities for implemented features and language boundaries.",
		SilenceErrors: true, SilenceUsage: true,
		PersistentPreRunE: func(command *cobra.Command, arguments []string) error {
			if err := command.ValidateFlagGroups(); err != nil {
				return err
			}
			started = true
			return command.Context().Err()
		},
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error { return command.Help() },
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(arguments)
	root.AddCommand(capabilitiesCommand(version), parseCommand(), infoCommand(), queryCommand(), scanCommand(version), explainParamsCommand(), rpcCommand(), reportCommand(), depsCommand(), opengrepCommand(version))
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	code := 1
	var failure commandError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = 124
	case errors.Is(err, context.Canceled):
		code = 130
	case errors.As(err, &failure):
		code = failure.code
	case !started:
		code = 2
	}
	_, _ = fmt.Fprintf(stderr, "goern: %v\n", err)
	return code
}

func capabilitiesCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use: "capabilities", Short: "Report supported languages and analysis capabilities as JSON", Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			languages := []string{"go"}
			analysisLanguages := []string{"python", "c", "cpp", "go"}
			if python.Available() {
				languages = append(languages, "python")
			}
			if c.Available() {
				languages = append(languages, "c", "cpp")
			}
			if java.Available() {
				languages = append(languages, "java")
				analysisLanguages = append(analysisLanguages, "java")
			}
			if javascript.Available() {
				languages = append(languages, "javascript", "typescript")
				analysisLanguages = append(analysisLanguages, "javascript", "typescript")
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(struct {
				Version           string   `json:"version"`
				Runtime           string   `json:"go_version"`
				Languages         []string `json:"languages"`
				Format            string   `json:"graph_format"`
				BaseAST           bool     `json:"base_ast"`
				NodeQueries       bool     `json:"node_queries"`
				NeighborQueries   bool     `json:"outgoing_neighbor_queries"`
				CFG               bool     `json:"cfg"`
				SymbolLinker      bool     `json:"symbol_linker"`
				ReachingDef       bool     `json:"reaching_definitions"`
				Taint             bool     `json:"taint_analysis"`
				SARIF             bool     `json:"sarif_scanning"`
				AnalysisLanguages []string `json:"analysis_languages"`
			}{Version: version, Runtime: runtime.Version(), Languages: languages, Format: "goern-v1",
				BaseAST: true, NodeQueries: true, NeighborQueries: true, CFG: true, SymbolLinker: true, ReachingDef: true, Taint: true, SARIF: python.Available(), AnalysisLanguages: analysisLanguages})
		},
	}
}

func parseCommand() *cobra.Command {
	var output, language string
	var includeTests, excludeTests, withDataflow, noDefaultSemantics, noArgumentAssumption bool
	var semanticsPath string
	var cOptions cFlags
	var maxFileBytes int64
	var workers, maxCandidates int
	var stagingBytes int64
	var timeout time.Duration
	command := &cobra.Command{
		Use: "parse <source>", Short: "Create a base CPG from source files", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			selected := normalizeLanguage(language)
			if selected != "go" && selected != "golang" && selected != "python" && selected != "py" && selected != "c" && selected != "java" && selected != "javascript" {
				return commandError{3, fmt.Sprintf("language %q is unsupported", language)}
			}
			if selected == "c" && !c.Available() {
				return commandError{3, c.ErrUnavailable.Error()}
			}
			if selected == "javascript" && !javascript.Available() {
				return commandError{3, javascript.ErrUnavailable.Error()}
			}
			if selected == "java" && !java.Available() {
				return commandError{3, java.ErrUnavailable.Error()}
			}
			if (selected == "python" || selected == "py") && !python.Available() {
				return commandError{3, python.ErrUnavailable.Error()}
			}
			if withDataflow && selected != "python" && selected != "py" && selected != "c" && selected != "go" && selected != "golang" && selected != "java" && selected != "javascript" {
				return commandError{3, "semantic passes currently support Python, C, Go, Java and JavaScript only"}
			}
			if (semanticsPath != "" || noDefaultSemantics || noArgumentAssumption || maxCandidates != 0) && !withDataflow {
				return usage("--semantics, --no-default-semantics, --no-argument-assumption and --max-candidates require --with-dataflow")
			}
			if err := cOptions.validate(selected); err != nil {
				return err
			}
			if includeTests && excludeTests {
				return usage("--include-tests and --exclude-tests are mutually exclusive")
			}
			if output == "" || output == "-" {
				return usage("--output must name a CPG file")
			}
			switch strings.ToLower(filepath.Ext(output)) {
			case ".go", ".py", ".pyi", ".c", ".h", ".js", ".jsx", ".mjs", ".cjs", ".java":
				return usage("--output must not name a source file")
			}
			if timeout <= 0 || maxFileBytes < 1 || maxFileBytes > 1<<30 || workers < 0 || workers > 1024 || stagingBytes < 1<<20 {
				return usage("--timeout must be positive; --max-file-bytes must be between 1 and 1073741824")
			}
			ctx, cancel := context.WithTimeout(command.Context(), timeout)
			defer cancel()
			var rules *semantics.Set
			if semanticsPath != "" {
				file, err := os.Open(semanticsPath)
				if err != nil {
					return err
				}
				rules, err = semantics.Load(file, strings.TrimPrefix(strings.ToLower(filepath.Ext(semanticsPath)), "."))
				file.Close()
				if err != nil {
					return err
				}
			}
			shared := golang.Options{IncludeTests: includeTests, ExcludeTests: excludeTests, MaxFileBytes: maxFileBytes, Workers: workers, MaxStagingBytes: stagingBytes}
			var store *graph.Graph
			var report any
			var err error
			switch selected {
			case "c":
				store, report, err = parseC(ctx, arguments[0], &cOptions, shared)
			case "python", "py":
				store, report, err = parseWith(ctx, python.Parse, arguments[0], shared)
			case "java":
				store, report, err = parseWith(ctx, java.Parse, arguments[0], shared)
			case "javascript":
				store, report, err = parseWith(ctx, javascript.Parse, arguments[0], shared)
			default:
				store, report, err = parseWith(ctx, golang.Parse, arguments[0], shared)
			}
			if err != nil {
				return err
			}
			defer func() { store.Close() }()
			layer := "base_ast"
			var overlayReport *passes.Report
			if withDataflow {
				enriched, details, err := passes.Run(ctx, store, passes.Options{Semantics: rules, NoDefaultSemantics: noDefaultSemantics, NoArgumentAssumption: noArgumentAssumption, MaxCandidates: maxCandidates})
				if err != nil {
					return err
				}
				store = enriched
				overlayReport = &details
				layer = "python_dataflow"
				if selected == "c" {
					layer = "c_dataflow"
				}
				if selected == "go" || selected == "golang" {
					layer = "go_dataflow"
				}
				if selected == "java" {
					layer = "java_dataflow"
				}
				if selected == "javascript" {
					layer = "javascript_dataflow"
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := store.Save(output); err != nil {
				return fmt.Errorf("save CPG: %w", err)
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(struct {
				Output  string         `json:"output"`
				Layer   string         `json:"layer"`
				Report  any            `json:"source"`
				Graph   graph.Stats    `json:"graph"`
				Overlay *passes.Report `json:"overlay,omitempty"`
			}{output, layer, report, store.Stats(), overlayReport})
		},
	}
	cOptions.register(command)
	command.Flags().StringVarP(&output, "output", "o", "cpg.cpg", "Destination Goern CPG file")
	command.Flags().StringVar(&language, "language", "go", "Source language (go, python, c, cpp, java, javascript or typescript)")
	command.Flags().BoolVar(&withDataflow, "with-dataflow", false, "Build CFG, REF, CALL, CDG and reaching-definition overlays (Python, C, Go, Java, JavaScript)")
	command.Flags().BoolVar(&noDefaultSemantics, "no-default-semantics", false, "Disable the built-in container mutator summaries (requires --with-dataflow)")
	command.Flags().BoolVar(&noArgumentAssumption, "no-argument-assumption", false, "Do not assume an unresolved call stored its arguments into the receiver and other arguments (requires --with-dataflow)")
	command.Flags().IntVar(&maxCandidates, "max-candidates", 0, "Cap on the classes one expression, or the methods one self call, may stand for (0 means 8, at most 64; requires --with-dataflow)")
	command.Flags().StringVar(&semanticsPath, "semantics", "", "JSON/YAML input-to-return flow summaries")
	command.Flags().IntVar(&workers, "workers", 0, "Parsing workers (zero uses GOMAXPROCS)")
	command.Flags().Int64Var(&stagingBytes, "staging-bytes", 128<<20, "In-flight staging reservation budget in bytes")
	command.Flags().BoolVar(&includeTests, "include-tests", false, "Include _test.go files when parsing directories")
	command.Flags().BoolVar(&excludeTests, "exclude-tests", false, "Skip test sources (Java: source sets such as src/test, src/testIntegration, src/integrationTest; Go: already the default)")
	command.Flags().Int64Var(&maxFileBytes, "max-file-bytes", golang.DefaultMaxFileBytes, "Maximum bytes per source file")
	command.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Source discovery and lowering time budget")
	return command
}

func infoCommand() *cobra.Command {
	return &cobra.Command{
		Use: "info <graph.cpg>", Short: "Validate a Goern CPG and report storage statistics as JSON",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			store, err := graph.Open(arguments[0])
			if err != nil {
				return fmt.Errorf("open Goern CPG: %w", err)
			}
			defer store.Close()
			if err := command.Context().Err(); err != nil {
				return err
			}
			type kindCount struct {
				Kind  string `json:"kind"`
				Count uint32 `json:"count"`
			}
			counts := make([]kindCount, 0)
			for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
				first, end := store.NodeRange(kind)
				if first < end {
					counts = append(counts, kindCount{kind.String(), uint32(end - first)})
				}
			}
			return json.NewEncoder(command.OutOrStdout()).Encode(struct {
				Path   string      `json:"path"`
				Mapped bool        `json:"mapped"`
				Stats  graph.Stats `json:"graph"`
				Kinds  []kindCount `json:"node_kinds"`
			}{arguments[0], store.IsMapped(), store.Stats(), counts})
		},
	}
}

// parseWith runs a frontend whose report is the shared one.
func parseWith(ctx context.Context, parse func(context.Context, string, golang.Options) (*graph.Graph, golang.Report, error), input string, options golang.Options) (*graph.Graph, any, error) {
	store, report, err := parse(ctx, input, options)
	return store, report, err
}
