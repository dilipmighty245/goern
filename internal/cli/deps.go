package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"goern/deps"
)

// depsResult is the JSON form of `goern deps`.
type depsResult struct {
	Root     string         `json:"root,omitempty"`
	Files    []string       `json:"files"`
	Summary  map[string]int `json:"summary"`
	Entries  []deps.Entry   `json:"entries"`
	Warnings []string       `json:"warnings"`
}

func depsCommand() *cobra.Command {
	var format, relationship string
	var asJSON, resolve bool
	var depPaths, resolveExclude, resolveBoms []string
	var resolveTimeout time.Duration
	var resolveCache, networkLog string
	command := &cobra.Command{
		Use:   "deps [repo]",
		Short: "List a repository's direct and transitive dependencies from its lock files and manifests (never runs a build tool)",
		Long: `List the dependencies a repository declares or locks, labelled DIRECT, TRANSITIVE or UNKNOWN.

With a repository directory, every dependency file under it is read (skipping build output and
vendored directories). In each directory a lock file beats the manifests of its ecosystem. Use --deps
to read specific files too, or instead of a directory.

Read: Python uv.lock, poetry.lock, pdm.lock, pylock.toml, Pipfile.lock, pyproject.toml, setup.cfg,
Pipfile and requirements*.txt/.in; Gradle gradle.lockfile, build.gradle(.kts) and dependency trees;
Maven pom.xml and dependency trees.

Evidence is "resolved" (a build tool's own tree), "locked" (a lock file) or "declared" (a manifest,
which has no resolved version and no transitive packages). A repository with only manifests lists
direct dependencies only: absence of a transitive package is not proof that it is not used.

--resolve estimates the transitive dependencies of Python, Maven and Gradle packages that are only
declared (no lock file). It reads release metadata from PyPI and resolved graphs from deps.dev; it
downloads no package, runs no build tool (no Gradle, no Maven) and runs no package code. What it adds has evidence "inferred": the newest release
that satisfies each requirement, resolved for each direct dependency on its own, with environment
markers not evaluated (so the result can list more than one platform installs) and extras of direct
requirements not followed. A lock file always wins and is never replaced.

For Gradle and Maven, version variables are first read from gradle.properties and plain
ext/def/val assignments. A dependency declared without a version gets the version managed by a
bill of materials (BOM): the Spring Boot plugin, platform()/enforcedPlatform()/mavenBom, a pom
parent or import, or a BOM given with --resolve-bom group:artifact:version (needed when a private
plugin applies the BOM). Then the transitive graph of each exact release comes from deps.dev.
It is an estimate: Gradle conflict resolution, resolutionStrategy, constraints and the BOM overrides
of the project are not applied to transitive packages, and version catalogs are not read. Artifacts
that are not public (not on deps.dev) stay declared, with a warning.

Privacy: --resolve sends the names and versions of the declared Python packages to pypi.org and
api.deps.dev, and the group, artifact and version of the declared Maven and Gradle artifacts and
BOMs to api.deps.dev, and nothing else. Use --resolve-exclude for private packages, and note that a private
name that also exists on the public index would be resolved to the public package. Direct
references ("name @ url") are never looked up. Without --resolve nothing touches the network.
--network-log FILE (or -, for stderr) lists every URL --resolve requests and every answer served from
the cache. GOERN_PYPI_URL and GOERN_DEPSDEV_URL point the lookups at a mirror.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if asJSON {
				if command.Flags().Changed("format") && format != "json" {
					return usage("--json conflicts with --format %s", format)
				}
				format = "json"
			}
			if format != "text" && format != "json" {
				return usage("--format must be text or json")
			}
			filter := deps.Relationship(strings.ToUpper(relationship))
			if relationship != "all" && filter != deps.Direct && filter != deps.Transitive && filter != deps.Unknown {
				return usage("--relationship must be all, direct, transitive or unknown")
			}
			if resolveTimeout <= 0 {
				return usage("--resolve-timeout must be positive")
			}
			if networkLog != "" && !resolve {
				return usage("--network-log needs --resolve")
			}
			var userBoms []deps.Bom
			for _, text := range resolveBoms {
				bom, err := deps.ParseBom(text)
				if err != nil {
					return usage("--resolve-bom: %v", err)
				}
				userBoms = append(userBoms, bom)
			}
			if len(userBoms) > 0 && !resolve {
				return usage("--resolve-bom needs --resolve")
			}
			if len(arguments) == 0 && len(depPaths) == 0 {
				return usage("give a repository directory or at least one --deps file")
			}
			result := depsResult{Files: []string{}}
			var parts []deps.Inventory
			if len(arguments) == 1 {
				found, err := deps.Discover(arguments[0])
				if err != nil {
					return err
				}
				result.Root = arguments[0]
				result.Files = append(result.Files, found.Files...)
				parts = append(parts, found.Inventory)
			}
			for _, path := range depPaths {
				inventory, err := deps.ReadFile(path, "")
				if err != nil {
					return err
				}
				result.Files = append(result.Files, path)
				parts = append(parts, inventory)
			}
			merged := deps.Merge(parts...)
			if resolve {
				ctx, cancel := context.WithTimeout(command.Context(), resolveTimeout)
				defer cancel()
				logOut := io.Writer(nil)
				switch networkLog {
				case "":
				case "-":
					logOut = command.ErrOrStderr()
				default:
					file, err := os.Create(networkLog)
					if err != nil {
						return err
					}
					defer file.Close()
					logOut = file
				}
				merged = deps.Resolve(ctx, merged, deps.ResolveOptions{
					NetworkLog: logOut,
					PyPIURL:    os.Getenv("GOERN_PYPI_URL"),
					DepsDevURL: os.Getenv("GOERN_DEPSDEV_URL"),
					CacheDir:   resolveCache,
					Exclude:    resolveExclude,
					Boms:       userBoms,
				})
			}
			result.Warnings = merged.Warnings
			result.Summary = map[string]int{"total": len(merged.Entries)}
			result.Entries = []deps.Entry{}
			for _, entry := range merged.Entries {
				result.Summary[strings.ToLower(string(entry.Relationship))]++
				if relationship == "all" || entry.Relationship == filter {
					result.Entries = append(result.Entries, entry)
				}
			}
			out := command.OutOrStdout()
			if format == "json" {
				return json.NewEncoder(out).Encode(result)
			}
			return writeDepsText(out, result)
		},
	}
	command.Flags().StringVar(&format, "format", "text", "output format: text or json")
	command.Flags().BoolVar(&asJSON, "json", false, "print JSON; same as --format json")
	command.Flags().StringVar(&relationship, "relationship", "all", "list only all, direct, transitive or unknown dependencies")
	command.Flags().StringArrayVar(&depPaths, "deps", nil, "a dependency file to read in addition to the repository (repeatable)")
	command.Flags().BoolVar(&resolve, "resolve", false, "estimate transitive Python, Maven and Gradle dependencies of declared packages from PyPI and deps.dev metadata (network)")
	command.Flags().StringArrayVar(&resolveExclude, "resolve-exclude", nil, "a package that --resolve must not look up, such as a private package; Maven: group:artifact, a group or a dotted group prefix (repeatable)")
	command.Flags().StringArrayVar(&resolveBoms, "resolve-bom", nil, "a bill of materials group:artifact:version that supplies versions left out of Gradle and Maven declarations, such as org.springframework.boot:spring-boot-dependencies:2.7.18 (repeatable)")
	command.Flags().StringVar(&networkLog, "network-log", "", "log every request --resolve makes (and every cache hit) to this file, or to stderr with -; needs --resolve")
	command.Flags().DurationVar(&resolveTimeout, "resolve-timeout", 2*time.Minute, "time limit for the whole --resolve step")
	command.Flags().StringVar(&resolveCache, "resolve-cache", defaultResolveCache(), "directory that caches registry answers for a day; empty disables the cache")
	return command
}

func defaultResolveCache() string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "goern", "deps")
}

func depsLabel(entry deps.Entry) string {
	if entry.Group == "" {
		return entry.Artifact
	}
	return entry.Group + ":" + entry.Artifact
}

func writeDepsText(out io.Writer, result depsResult) error {
	fmt.Fprintf(out, "FILES: %d\n", len(result.Files))
	for _, file := range result.Files {
		fmt.Fprintf(out, "  %s\n", file)
	}
	fmt.Fprintf(out, "DEPENDENCIES: %d (direct %d, transitive %d, unknown %d)\n", result.Summary["total"],
		result.Summary["direct"], result.Summary["transitive"], result.Summary["unknown"])
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "RELATIONSHIP\tECOSYSTEM\tPACKAGE\tVERSION\tSCOPE\tEVIDENCE\tVIA")
	for _, entry := range result.Entries {
		version, ecosystem := entry.Resolved, entry.Ecosystem
		if version == "" {
			version = "(" + entry.Requested + ")"
		}
		if ecosystem == "" {
			ecosystem = "maven"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", entry.Relationship, ecosystem, depsLabel(entry), version,
			entry.Scope, entry.Evidence, strings.Join(entry.Path, " > "))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if len(result.Warnings) > 0 {
		fmt.Fprintf(out, "WARNINGS: %d\n", len(result.Warnings))
		for _, warning := range result.Warnings {
			fmt.Fprintf(out, "  %s\n", warning)
		}
	}
	fmt.Fprintln(out, "NOTE: declared-only files list direct dependencies; a missing transitive package is not proof it is unused.")
	fmt.Fprintln(out, "NOTE: evidence \"inferred\" comes from registry metadata (--resolve), not from a lock file.")
	return nil
}
