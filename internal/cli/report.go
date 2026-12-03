package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"goern/advisory"
	"goern/cpg/graph"
	"goern/deps"
	"goern/report"
)

func reportCommand() *cobra.Command {
	var cpgPath, advisoryPath, format string
	var specPaths, depPaths, jarRoots []string
	var timeout time.Duration
	command := &cobra.Command{Use: "report", Short: "Report a CVE's dependency evidence and source-to-sink reachability (verdict is always REVIEW)", Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if format != "text" && format != "json" {
			return usage("--format must be text or json")
		}
		if timeout <= 0 {
			return usage("--timeout must be positive")
		}
		if len(specPaths) == 0 {
			return usage("--spec is required")
		}
		specs, err := loadSpecs(specPaths)
		if err != nil {
			return err
		}
		var inventories []deps.Inventory
		for _, path := range depPaths {
			inventory, err := deps.ReadFile(path, "")
			if err != nil {
				return err
			}
			inventories = append(inventories, inventory)
		}
		var advisories []advisory.Advisory
		if advisoryPath != "" {
			if advisories, err = advisory.Load(advisoryPath); err != nil {
				return err
			}
		}
		var store *graph.Graph
		if cpgPath != "" {
			if store, err = graph.Open(cpgPath); err != nil {
				return err
			}
			defer store.Close()
		}
		out := command.OutOrStdout()
		for index, spec := range specs {
			section := report.Dependencies(spec, inventories, advisories, jarRoots)
			var flow report.FlowSection
			if store != nil {
				ctx, cancel := context.WithTimeout(command.Context(), timeout)
				flow, err = report.Flows(ctx, store, spec)
				cancel()
				if err != nil {
					return err
				}
			} else {
				flow = report.FlowSection{Sources: []report.Line{}, SinkCalls: []report.Line{}, SinkArguments: []report.Line{}, Sinks: []report.SinkSummary{}, Notes: []string{"no --cpg given: source-to-sink reachability was not evaluated; " + "0 is not a safe verdict"}}
			}
			result := report.New(spec, section, flow)
			if format == "json" {
				err = json.NewEncoder(out).Encode(result)
			} else {
				if index > 0 {
					_, err = io.WriteString(out, "\n")
				}
				if err == nil {
					err = result.WriteText(out)
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}}
	flags := command.Flags()
	flags.StringVar(&cpgPath, "cpg", "", "Code property graph to query (optional: omit for dependency evidence only)")
	flags.StringArrayVar(&specPaths, "spec", nil, "CVE spec file (.json, .yaml or .yml) or a directory of them; repeatable: the CPG and the dependency inputs are read once and one report block is printed per spec, in the order given")
	flags.StringArrayVar(&depPaths, "deps", nil, "Dependency evidence file: gradle tree/insight text, gradle.lockfile, maven tree, pom.xml, build.gradle(.kts) (repeatable)")
	flags.StringVar(&advisoryPath, "advisories", "", "OSV JSON file or directory")
	flags.StringArrayVar(&jarRoots, "jar-root", nil, "Gradle or Maven cache root searched read-only for the component jar (repeatable)")
	flags.StringVar(&format, "format", "text", "Output format: text or json")
	flags.DurationVar(&timeout, "timeout", 5*time.Minute, "Flow query deadline for each spec")
	return command
}

// loadSpecs reads every --spec before anything is printed; a directory stands for its .json, .yaml and .yml
// files in name order (not recursive).
func loadSpecs(paths []string) ([]report.Spec, error) {
	var specs []report.Spec
	for _, path := range paths {
		files := []string{path}
		info, err := os.Stat(path)
		if err != nil {
			return nil, usage("%v", err)
		}
		if info.IsDir() {
			entries, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}
			files = files[:0]
			for _, entry := range entries {
				switch strings.ToLower(filepath.Ext(entry.Name())) {
				case ".json", ".yaml", ".yml":
					if entry.Type().IsRegular() {
						files = append(files, filepath.Join(path, entry.Name()))
					}
				}
			}
			if len(files) == 0 {
				return nil, usage("--spec %s holds no spec files (.json, .yaml, .yml)", path)
			}
			sort.Strings(files)
		}
		for _, file := range files {
			spec, err := report.LoadSpec(file)
			if err != nil {
				return nil, usage("%v", err)
			}
			specs = append(specs, spec)
		}
	}
	return specs, nil
}
