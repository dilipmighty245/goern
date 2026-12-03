package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"goern/cpg/graph"
	"goern/deps"
	"goern/frontend/golang"
	"goern/frontend/java"
	"goern/frontend/javascript"
	"goern/frontend/python"
	"goern/opengrep"
	"goern/passes"
	"goern/query/taint"
)

func opengrepCommand(version string) *cobra.Command {
	command := &cobra.Command{Use: "opengrep", Short: "Run OpenGrep (Semgrep) taint rules against Goern's code property graph", Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error { return command.Help() }}
	command.AddCommand(opengrepScanCommand(version))
	return command
}

type opengrepFlags struct {
	configs, depPaths, required []string
	language, format, output    string
	cpgPath                     string
	workers                     int
	timeout                     time.Duration
	options                     taint.Options
}

func opengrepScanCommand(version string) *cobra.Command {
	var flags opengrepFlags
	command := &cobra.Command{Use: "scan [source]", Short: "Scan a source directory (or --cpg) with taint rules and write an `opengrep scan --json` shaped report", Args: cobra.MaximumNArgs(1), RunE: func(command *cobra.Command, arguments []string) error {
		return runOpengrepScan(command, arguments, flags, version)
	}}
	set := command.Flags()
	set.StringArrayVar(&flags.configs, "config", nil, "Rule file or directory of .yaml/.yml rule files (repeatable)")
	set.StringVar(&flags.language, "language", "java", "Language of the source and the rules (java, python, javascript or go)")
	set.StringVar(&flags.cpgPath, "cpg", "", "Scan an existing CPG written by `goern parse --with-dataflow` instead of a source directory")
	set.StringArrayVar(&flags.depPaths, "deps", nil, "Dependency evidence file for --require-dependency (default: build.gradle*, pom.xml in the source directory)")
	set.StringArrayVar(&flags.required, "require-dependency", nil, "group:artifact[:version]: scan only if every one is declared; otherwise write an empty report and skip, as the wrapper script of the log4j recipe does")
	set.StringVar(&flags.format, "format", "json", "Output format: json or text")
	set.StringVar(&flags.output, "output", "", "Write the report to this file instead of standard output")
	set.IntVar(&flags.workers, "workers", 0, "Parsing workers (zero uses GOMAXPROCS)")
	set.IntVar(&flags.options.MaxStates, "max-states", 1000000, "Maximum visited context-sensitive states")
	set.IntVar(&flags.options.MaxDepth, "max-depth", 256, "Maximum backward path length")
	set.IntVar(&flags.options.MaxCallDepth, "max-call-depth", 8, "Maximum nested call-site contexts")
	set.IntVar(&flags.options.MaxPaths, "max-paths", 5000, "Maximum returned representative paths")
	set.IntVar(&flags.options.BatchSize, "batch-size", 16, "Sink arguments searched per batch; every batch has its own --max-states and --max-paths (0 shares one budget)")
	set.Int64Var(&flags.options.MaxScratchBytes, "scratch-bytes", 2<<30, "Query scratch reservation budget")
	set.DurationVar(&flags.timeout, "timeout", 10*time.Minute, "Whole scan deadline")
	return command
}

func runOpengrepScan(command *cobra.Command, arguments []string, flags opengrepFlags, version string) error {
	language := normalizeLanguage(flags.language)
	switch language {
	case "java", "python", "javascript", "go", "golang":
	default:
		return commandError{3, fmt.Sprintf("language %q is unsupported; java, python, javascript or go", flags.language)}
	}
	if flags.format != "json" && flags.format != "text" {
		return usage("--format must be json or text")
	}
	if len(flags.configs) == 0 {
		return usage("--config is required")
	}
	if (flags.cpgPath == "") == (len(arguments) == 0) {
		return usage("give either a source directory or --cpg")
	}
	if flags.timeout <= 0 || flags.workers < 0 || flags.workers > 1024 {
		return usage("invalid timeout or worker count")
	}
	if err := taint.ValidateOptions(flags.options); err != nil {
		return usage("%v", err)
	}
	required, err := parseRequirements(flags.required)
	if err != nil {
		return err
	}
	rules, err := loadRules(flags.configs, language)
	if err != nil {
		return usage("%v", err)
	}
	source := ""
	if len(arguments) == 1 {
		source = arguments[0]
	}
	var missing []string
	if len(required) > 0 {
		missing, err = unmetRequirements(required, flags.depPaths, source)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(command.Context(), flags.timeout)
	defer cancel()
	var report opengrep.Report
	if len(missing) > 0 {
		report = opengrep.BuildReport(nil, nil, version)
		report.Goern.Notes = append(report.Goern.Notes, "scan skipped, required dependency not declared: "+strings.Join(missing, ", "))
		_, _ = fmt.Fprintf(command.ErrOrStderr(), "goern: required dependency not declared (%s); skipping sink reachability\n", strings.Join(missing, ", "))
	} else {
		store, err := openRuleGraph(ctx, language, source, flags)
		if err != nil {
			return err
		}
		defer func() { store.Close() }()
		results, err := opengrep.Run(ctx, store, rules, opengrep.Options{Taint: flags.options})
		if err != nil {
			return err
		}
		report = opengrep.BuildReport(store, results, version)
	}
	out := command.OutOrStdout()
	if flags.output != "" {
		file, err := os.Create(flags.output)
		if err != nil {
			return err
		}
		defer file.Close()
		out = file
	}
	if flags.format == "text" {
		return opengrep.WriteText(out, report)
	}
	return json.NewEncoder(out).Encode(report)
}

type requirement struct{ group, artifact, version string }

func (need requirement) String() string {
	if need.version == "" {
		return need.group + ":" + need.artifact
	}
	return need.group + ":" + need.artifact + ":" + need.version
}

func parseRequirements(values []string) ([]requirement, error) {
	var out []requirement
	for _, value := range values {
		parts := strings.Split(value, ":")
		if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
			return nil, usage("--require-dependency %q must be group:artifact[:version]", value)
		}
		need := requirement{group: parts[0], artifact: parts[1]}
		if len(parts) == 3 {
			need.version = parts[2]
		}
		out = append(out, need)
	}
	return out, nil
}

// unmetRequirements returns the requirements no dependency entry satisfies. Without --deps it reads the
// build files at the top of the source directory.
func unmetRequirements(required []requirement, depPaths []string, source string) ([]string, error) {
	paths := depPaths
	if len(paths) == 0 {
		if source == "" {
			return nil, usage("--require-dependency with --cpg needs --deps")
		}
		for _, pattern := range []string{"build.gradle*", "pom.xml"} {
			matches, err := filepath.Glob(filepath.Join(source, pattern))
			if err != nil {
				return nil, err
			}
			sort.Strings(matches)
			paths = append(paths, matches...)
		}
	}
	var inventories []deps.Inventory
	for _, path := range paths {
		inventory, err := deps.ReadFile(path, "")
		if err != nil {
			return nil, err
		}
		inventories = append(inventories, inventory)
	}
	merged := deps.Merge(inventories...)
	var missing []string
	for _, need := range required {
		found := false
		for _, entry := range merged.Find(need.group, need.artifact) {
			if need.version == "" || entry.Requested == need.version || entry.Resolved == need.version {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, need.String())
		}
	}
	return missing, nil
}

func loadRules(paths []string, language string) ([]opengrep.Compiled, error) {
	var files []string
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, path)
			continue
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		var found []string
		for _, entry := range entries {
			switch strings.ToLower(filepath.Ext(entry.Name())) {
			case ".yaml", ".yml":
				if entry.Type().IsRegular() {
					found = append(found, filepath.Join(path, entry.Name()))
				}
			}
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("--config %s holds no .yaml or .yml files", path)
		}
		sort.Strings(found)
		files = append(files, found...)
	}
	var rules []opengrep.Compiled
	for _, file := range files {
		compiled, err := opengrep.LoadFile(file, language)
		if err != nil {
			return nil, err
		}
		rules = append(rules, compiled...)
	}
	return rules, nil
}

// openRuleGraph returns the enriched graph of a source directory, or opens --cpg.
func openRuleGraph(ctx context.Context, language, source string, flags opengrepFlags) (*graph.Graph, error) {
	if flags.cpgPath != "" {
		return graph.Open(flags.cpgPath)
	}
	shared := golang.Options{Workers: flags.workers}
	var store *graph.Graph
	var err error
	switch language {
	case "java":
		if !java.Available() {
			return nil, commandError{3, java.ErrUnavailable.Error()}
		}
		store, _, err = parseWith(ctx, java.Parse, source, shared)
	case "python":
		if !python.Available() {
			return nil, commandError{3, python.ErrUnavailable.Error()}
		}
		store, _, err = parseWith(ctx, python.Parse, source, shared)
	case "javascript":
		if !javascript.Available() {
			return nil, commandError{3, javascript.ErrUnavailable.Error()}
		}
		store, _, err = parseWith(ctx, javascript.Parse, source, shared)
	default:
		store, _, err = parseWith(ctx, golang.Parse, source, shared)
	}
	if err != nil {
		return nil, err
	}
	enriched, _, err := passes.Run(ctx, store, passes.Options{})
	if err != nil {
		store.Close()
		return nil, err
	}
	return enriched, nil
}
