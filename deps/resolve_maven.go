package deps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// Maven and Gradle resolution follows the Python one: nothing is built, downloaded or executed. The
// versions a build leaves to a bill of materials come from the deps.dev record of that BOM, and the
// dependencies of an exact release come from the deps.dev dependency graph of that release.

const (
	maxBomImportDepth = 3
	maxNamedPackages  = 10
)

// errNoVersion marks a dependency that states no version and that no known BOM manages.
var errNoVersion = errors.New("no version")

// bomTable is the managed versions of one BOM, by group:artifact.
type bomTable struct {
	once     sync.Once
	versions map[string]string
	err      error
}

func (res *resolver) mavenPackageURL(name string) string {
	return res.options.DepsDevURL + "/v3/systems/maven/packages/" + strings.ReplaceAll(url.PathEscape(name), ":", "%3A")
}

func (res *resolver) mavenVersionURL(name, version, suffix string) string {
	return res.mavenPackageURL(name) + "/versions/" + url.PathEscape(version) + suffix
}

// managedVersions returns the versions a BOM manages, including those of the BOMs it imports. A version
// the BOM sets itself wins over one it imports.
func (res *resolver) managedVersions(ctx context.Context, bom Bom) (map[string]string, error) {
	res.mutex.Lock()
	table := res.boms[bom.Coordinate()]
	if table == nil {
		table = &bomTable{}
		res.boms[bom.Coordinate()] = table
	}
	res.mutex.Unlock()
	table.once.Do(func() { table.versions, table.err = res.loadBom(ctx, bom, 0, map[string]bool{}) })
	return table.versions, table.err
}

func (res *resolver) loadBom(ctx context.Context, bom Bom, depth int, visiting map[string]bool) (map[string]string, error) {
	visiting[bom.Coordinate()] = true
	defer delete(visiting, bom.Coordinate())
	body, status, err := res.fetch(ctx, res.mavenVersionURL(bom.Group+":"+bom.Artifact, bom.Version, ":requirements"))
	if err != nil {
		return nil, fmt.Errorf("deps.dev: %w", err)
	}
	if status != http.StatusOK {
		return nil, errors.New("deps.dev: BOM not found")
	}
	var document struct {
		Maven struct {
			DependencyManagement []struct {
				ResolvedName    string `json:"resolvedName"`
				ResolvedVersion string `json:"resolvedVersion"`
				ResolvedScope   string `json:"resolvedScope"`
				ResolvedType    string `json:"resolvedType"`
			} `json:"dependencyManagement"`
		} `json:"maven"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, errors.New("deps.dev: unreadable BOM")
	}
	own := map[string]string{}
	var imports []Bom
	for _, item := range document.Maven.DependencyManagement {
		if item.ResolvedName == "" || item.ResolvedVersion == "" {
			continue
		}
		group, artifact, ok := strings.Cut(item.ResolvedName, ":")
		if !ok {
			continue
		}
		if item.ResolvedScope == "import" && item.ResolvedType == "pom" {
			imports = append(imports, Bom{Group: group, Artifact: artifact, Version: item.ResolvedVersion})
			continue
		}
		if _, set := own[item.ResolvedName]; !set {
			own[item.ResolvedName] = item.ResolvedVersion
		}
	}
	managed := map[string]string{}
	if depth < maxBomImportDepth {
		for _, imported := range imports {
			if visiting[imported.Coordinate()] {
				continue
			}
			inner, err := res.loadBom(ctx, imported, depth+1, visiting)
			if err != nil {
				continue
			}
			for name, version := range inner {
				if _, set := managed[name]; !set {
					managed[name] = version
				}
			}
		}
	}
	for name, version := range own {
		managed[name] = version
	}
	return managed, nil
}

// cleanMavenVersion drops the @extension and :classifier a Gradle notation can append to a version.
func cleanMavenVersion(version string) string {
	version, _, _ = strings.Cut(version, "@")
	version, _, _ = strings.Cut(version, ":")
	return strings.TrimSpace(version)
}

// dynamicVersion reports whether the version is a range or a selector instead of a release.
func dynamicVersion(version string) bool {
	return strings.ContainsAny(version, "+[](),*") || strings.EqualFold(version, "latest") ||
		strings.HasPrefix(version, "latest.") || strings.Contains(version, "$")
}

// mavenPick chooses the release of a declared Maven or Gradle dependency: the version it states, else the
// version the first applicable BOM manages.
func (res *resolver) mavenPick(ctx context.Context, declared Entry, boms []Bom) (version, reason string, problems []string, err error) {
	name := declared.Group + ":" + declared.Artifact
	requested := cleanMavenVersion(declared.Requested)
	switch {
	case requested != "" && dynamicVersion(requested):
		return "", "", nil, fmt.Errorf("version %q is not a release", declared.Requested)
	case requested != "":
		return requested, "declared version", nil, nil
	}
	if len(boms) == 0 {
		return "", "", nil, errNoVersion
	}
	for _, bom := range boms {
		managed, loadErr := res.managedVersions(ctx, bom)
		if loadErr != nil {
			problems = append(problems, fmt.Sprintf("BOM %s: %v", bom.Coordinate(), loadErr))
			continue
		}
		if managed[name] != "" {
			return managed[name], "version managed by BOM " + bom.Coordinate(), problems, nil
		}
	}
	return "", "", problems, errNoVersion
}

func (res *resolver) resolveMaven(ctx context.Context, task resolveTask) resolveOutcome {
	declared := task.entry
	version, reason, problems, err := res.mavenPick(ctx, declared, task.boms)
	if err != nil {
		return resolveOutcome{err: err, warnings: problems}
	}
	name := declared.Group + ":" + declared.Artifact
	graph, err := res.depsDevGraphAt(ctx, res.mavenVersionURL(name, version, ":dependencies"), func(text string) string { return text }, true)
	if err != nil {
		return resolveOutcome{err: fmt.Errorf("%s %s: %w", name, version, err), warnings: problems}
	}
	direct := declared
	direct.Resolved = version
	direct.Evidence = Inferred
	direct.Reason = reason + "; dependencies from deps.dev"
	entries := append([]Entry{direct}, graph.entries(declared.Scope, declared.Source)...)
	return resolveOutcome{entries: entries, warnings: append(problems, graph.warnings...)}
}

// mavenEntry is a dependency below a direct one, from the deps.dev graph.
func mavenEntry(name, requested, resolved, scope string, path []string, reason string) Entry {
	group, artifact, _ := strings.Cut(name, ":")
	if path == nil {
		path = []string{}
	}
	return Entry{
		Group: group, Artifact: artifact, Requested: requested, Resolved: resolved, Scope: scope,
		Relationship: Transitive, Path: path, Reason: reason, Evidence: Inferred,
	}
}

// excludedMaven reports whether an exclusion names the dependency: group:artifact, a whole group, or a
// dotted group prefix.
func excludedMaven(exclude []string, group, artifact string) bool {
	for _, item := range exclude {
		item = strings.TrimSpace(item)
		switch {
		case item == "":
		case item == group+":"+artifact, item == group, strings.HasPrefix(group, item+"."):
			return true
		}
	}
	return false
}

// isBomEntry reports whether the declared entry is itself one of the BOMs: it manages versions and has
// no code to look up.
func isBomEntry(entry Entry, boms []Bom) bool {
	for _, bom := range boms {
		if bom.Group == entry.Group && bom.Artifact == entry.Artifact {
			return true
		}
	}
	return false
}

// summarizeNames lists the first few names of a long list.
func summarizeNames(names []string) string {
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) <= maxNamedPackages {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamedPackages], ", "), len(names)-maxNamedPackages)
}
