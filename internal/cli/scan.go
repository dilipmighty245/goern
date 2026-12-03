package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"goern/cpg/graph"
	"goern/frontend/c"
	"goern/frontend/java"
	"goern/frontend/python"
	"goern/passes"
	"goern/query/taint"
	"goern/scan"
	"goern/semantics"
)

func scanCommand(version string) *cobra.Command {
	var language, format, semanticsPath string
	var cOptions cFlags
	var workers, maxFindings int
	var tags []string
	var timeout time.Duration
	var options taint.Options
	command := &cobra.Command{Use: "scan <source>", Short: "Report Python, C or Java candidates as JSON or SARIF", Args: cobra.ExactArgs(1), RunE: func(command *cobra.Command, arguments []string) error {
		selected := normalizeLanguage(language)
		switch selected {
		case "python", "py":
			if !python.Available() {
				return commandError{3, python.ErrUnavailable.Error()}
			}
		case "c":
			if !c.Available() {
				return commandError{3, c.ErrUnavailable.Error()}
			}
		case "java":
			if !java.Available() {
				return commandError{3, java.ErrUnavailable.Error()}
			}
		default:
			return commandError{3, "scan language is unsupported; Python, C or Java only"}
		}
		if format != "json" && format != "sarif" {
			return usage("--format must be json or sarif")
		}
		if err := taint.ValidateOptions(options); err != nil {
			return usage("%v", err)
		}
		if timeout <= 0 || workers < 0 || workers > 1024 || maxFindings < 1 || maxFindings > 10000 {
			return usage("invalid timeout, worker or finding budget")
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
		if err := cOptions.validate(selected); err != nil {
			return err
		}
		var store *graph.Graph
		var err error
		if selected == "c" {
			store, _, err = parseC(ctx, arguments[0], &cOptions, python.Options{Workers: workers})
		} else if selected == "java" {
			store, _, err = java.Parse(ctx, arguments[0], java.Options{Workers: workers})
		} else {
			store, _, err = python.Parse(ctx, arguments[0], python.Options{Workers: workers})
		}
		if err != nil {
			return err
		}
		defer func() { store.Close() }()
		enriched, _, err := passes.Run(ctx, store, passes.Options{Semantics: rules})
		if err != nil {
			return err
		}
		store = enriched
		report, err := scan.Run(ctx, store, scan.Options{Taint: options, MaxFindings: maxFindings, Tags: tags})
		if err != nil {
			return err
		}
		if format == "sarif" {
			return scan.WriteSARIF(command.OutOrStdout(), store, report, version)
		}
		return json.NewEncoder(command.OutOrStdout()).Encode(report)
	}}
	cOptions.register(command)
	command.Flags().StringVar(&language, "language", "python", "Analysis language (python, c or java)")
	command.Flags().StringSliceVar(&tags, "tags", nil, "C: rule tags to run (default: the default rules; all, uaf, metrics, badfn, integers, strings, setxid, raceCondition, posix, goern)")
	command.Flags().StringVar(&format, "format", "json", "Output format (json or sarif)")
	command.Flags().StringVar(&semanticsPath, "semantics", "", "JSON/YAML input-to-return summaries")
	command.Flags().IntVar(&workers, "workers", 0, "Parsing workers (zero uses GOMAXPROCS)")
	command.Flags().IntVar(&maxFindings, "max-findings", 200, "Maximum value-flow candidates")
	command.Flags().IntVar(&options.MaxStates, "max-states", 100000, "Maximum states per sink query")
	command.Flags().IntVar(&options.MaxDepth, "max-depth", 256, "Maximum backward path length")
	command.Flags().IntVar(&options.MaxCallDepth, "max-call-depth", 8, "Maximum nested call-site contexts")
	command.Flags().Int64Var(&options.MaxScratchBytes, "scratch-bytes", 128<<20, "Query scratch reservation budget")
	command.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "Whole scan deadline")
	return command
}
