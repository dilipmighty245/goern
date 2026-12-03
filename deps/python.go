package deps

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// pypi is the Entry.Ecosystem of every Python package.
const pypi = "pypi"

// The Python readers never run pip, uv, poetry or pdm. They read lock files and manifests as
// text. Python entries have no Group and carry the PEP 503 normalised project name as Artifact.

var pythonNameRun = regexp.MustCompile(`[-_.]+`)

// normalizePython applies PEP 503 name normalisation.
func normalizePython(name string) string {
	return pythonNameRun.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-")
}

var (
	requirementHead = regexp.MustCompile(`^\s*([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)\s*(\[[^\]]*\])?\s*(.*)$`)
	exactPinSpec    = regexp.MustCompile(`^===?([^\s,*<>!~=;]+)$`)
)

// parseRequirement reads one PEP 508 requirement. The marker is dropped. spec is the version
// specifier without spaces, or "@ url" for a direct reference.
func parseRequirement(text string) (name, spec string, ok bool) {
	if marker := strings.Index(text, ";"); marker >= 0 {
		text = text[:marker]
	}
	match := requirementHead.FindStringSubmatch(text)
	if match == nil {
		return "", "", false
	}
	rest := strings.TrimSpace(match[3])
	if strings.HasPrefix(rest, "@") {
		return normalizePython(match[1]), "@ " + strings.TrimSpace(strings.TrimPrefix(rest, "@")), true
	}
	rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(rest, "("), ")"))
	if rest != "" && !strings.ContainsAny(rest[:1], "<>=!~") {
		return "", "", false
	}
	return normalizePython(match[1]), strings.Join(strings.Fields(rest), ""), true
}

// exactPin returns the version of a single "==x" specifier, and "" for ranges and wildcards.
func exactPin(spec string) string {
	if match := exactPinSpec.FindStringSubmatch(spec); match != nil {
		return match[1]
	}
	return ""
}

// pyEnv lets a reader see the files next to its input: a lock file learns which packages are
// direct from the pyproject.toml or Pipfile beside it, and a requirements file follows -r.
// The zero value sees nothing. Files outside root are never read.
type pyEnv struct {
	dir  string
	root string
}

func directoryEnv(dir, root string) pyEnv { return pyEnv{dir: dir, root: root} }

func (env pyEnv) read(path string) ([]byte, bool) {
	if env.root == "" {
		return nil, false
	}
	root, err := filepath.EvalSymlinks(env.root)
	if err != nil {
		return nil, false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, false
	}
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, false
	}
	data, err := readBounded(target)
	return data, err == nil
}

// pyDirect is a package that a manifest asks for.
type pyDirect struct{ scope, requested string }

func directsOf(requirements []pyRequirement) map[string]pyDirect {
	directs := map[string]pyDirect{}
	for _, requirement := range requirements {
		existing, seen := directs[requirement.name]
		if !seen || (existing.scope != "main" && requirement.scope == "main") {
			directs[requirement.name] = pyDirect{scope: requirement.scope, requested: requirement.spec}
		}
	}
	return directs
}

// siblingDirects reads the direct set from the manifest beside the input. known is false when no
// manifest with dependencies was found.
func (env pyEnv) siblingDirects() (directs map[string]pyDirect, known bool, warnings []string) {
	if data, ok := env.read(filepath.Join(env.dir, "pyproject.toml")); ok {
		requirements, found, err := pyprojectRequirements(data)
		warnings = append(warnings, found...)
		if err != nil {
			warnings = append(warnings, "pyproject.toml beside it is unreadable: "+err.Error())
		} else if len(requirements) > 0 {
			return directsOf(requirements), true, warnings
		}
	}
	if data, ok := env.read(filepath.Join(env.dir, "Pipfile")); ok {
		requirements, err := pipfileRequirements(data)
		if err != nil {
			warnings = append(warnings, "Pipfile beside it is unreadable: "+err.Error())
		} else if len(requirements) > 0 {
			return directsOf(requirements), true, warnings
		}
	}
	return nil, false, warnings
}

func detectPythonKind(lower string) Kind {
	switch lower {
	case "uv.lock":
		return KindUVLock
	case "poetry.lock":
		return KindPoetryLock
	case "pdm.lock":
		return KindPDMLock
	case "pipfile.lock":
		return KindPipfileLock
	case "pipfile":
		return KindPipfile
	case "pyproject.toml":
		return KindPyproject
	case "setup.cfg":
		return KindSetupCfg
	}
	switch {
	case strings.HasPrefix(lower, "pylock.") && strings.HasSuffix(lower, ".toml"):
		return KindPylock
	case strings.Contains(lower, "requirements") && (strings.HasSuffix(lower, ".txt") || strings.HasSuffix(lower, ".in")):
		return KindRequirements
	}
	return ""
}

func parsePython(kind Kind, source string, data []byte, env pyEnv) ([]Entry, []string, error) {
	switch kind {
	case KindUVLock:
		return parseUVLock(data, env)
	case KindPoetryLock:
		return parsePoetryLock(data, env)
	case KindPDMLock:
		return parsePDMLock(data, env)
	case KindPylock:
		return parsePylock(data, env)
	case KindPipfileLock:
		return parsePipfileLock(data, env)
	case KindRequirements:
		return parseRequirements(source, data, env)
	case KindPyproject:
		return parsePyproject(data)
	case KindSetupCfg:
		return parseSetupCfg(data)
	case KindPipfile:
		return parsePipfile(data)
	}
	return nil, nil, fmt.Errorf("not a Python input kind: %q", kind)
}

func pythonEntry(name, requested, resolved, scope string, relationship Relationship, evidence Evidence, path []string, reason string) Entry {
	if path == nil {
		path = []string{}
	}
	return Entry{
		Ecosystem: pypi, Artifact: name, Requested: requested, Resolved: resolved, Scope: scope,
		Relationship: relationship, Path: path, Reason: reason, Evidence: evidence,
	}
}

// pyGraph is the package set of a lock file: nodes by normalised name, with the parent to child
// edges when the format records them.
type pyGraph struct {
	packages map[string]*pyPackage
	hasEdges bool
}

type pyPackage struct {
	versions []string
	deps     []string
	scope    string
}

func newPyGraph() *pyGraph { return &pyGraph{packages: map[string]*pyPackage{}} }

// add records one locked package. A name locked at several versions (a universal resolution)
// keeps every version. scope is the lock's own group for the package, "main" winning over others.
func (graph *pyGraph) add(name, version, scope string, deps []string) {
	name = normalizePython(name)
	if name == "" {
		return
	}
	pkg := graph.packages[name]
	if pkg == nil {
		pkg = &pyPackage{}
		graph.packages[name] = pkg
	}
	if version != "" && !slices.Contains(pkg.versions, version) {
		pkg.versions = append(pkg.versions, version)
	}
	if pkg.scope == "" || (scope == "main" && pkg.scope != "main") {
		pkg.scope = scope
	}
	for _, dep := range deps {
		if dep = normalizePython(dep); dep != "" && dep != name {
			pkg.deps = append(pkg.deps, dep)
		}
	}
	if len(deps) > 0 {
		graph.hasEdges = true
	}
}

const (
	unknownDirectReason = "direct dependencies are not known; a pyproject.toml or Pipfile beside the lock would label them"
	noParentsReason     = "the lock records no parents, so there is no path"
)

// classify labels every package. Without edges a package is Direct if the manifest asks for it
// and Transitive otherwise, with no path. With edges the direct set is the manifest's (known) or,
// when no manifest was found, the packages nothing depends on; the rest are then Unknown because
// a package with a parent may also be asked for directly.
func (graph *pyGraph) classify(directs map[string]pyDirect, known bool, evidence Evidence) ([]Entry, []string) {
	names := make([]string, 0, len(graph.packages))
	incoming := map[string]bool{}
	for name, pkg := range graph.packages {
		names = append(names, name)
		slices.Sort(pkg.deps)
		pkg.deps = slices.Compact(pkg.deps)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, dep := range graph.packages[name].deps {
			if graph.packages[dep] != nil {
				incoming[dep] = true
			}
		}
	}
	var warnings []string
	roots := map[string]pyDirect{}
	switch {
	case known:
		directNames := make([]string, 0, len(directs))
		for name := range directs {
			directNames = append(directNames, name)
		}
		slices.Sort(directNames)
		for _, name := range directNames {
			if graph.packages[name] == nil {
				warnings = append(warnings, fmt.Sprintf("direct dependency %s is not in the lock", name))
				continue
			}
			roots[name] = directs[name]
		}
	case graph.hasEdges:
		for _, name := range names {
			if !incoming[name] {
				roots[name] = pyDirect{}
			}
		}
	}
	if !known {
		warnings = append(warnings, unknownDirectReason)
	}

	type reach struct {
		path  []string
		scope string
	}
	reached := map[string]reach{}
	var scopes []string
	for _, root := range roots {
		if !slices.Contains(scopes, root.scope) {
			scopes = append(scopes, root.scope)
		}
	}
	slices.SortFunc(scopes, func(left, right string) int {
		if (left == "main") != (right == "main") {
			if left == "main" {
				return -1
			}
			return 1
		}
		return strings.Compare(left, right)
	})
	for _, scope := range scopes {
		var queue []string
		for _, name := range names {
			if root, ok := roots[name]; ok && root.scope == scope {
				reached[name] = reach{scope: scope}
				queue = append(queue, name)
			}
		}
		for len(queue) > 0 {
			current := queue[0]
			queue = queue[1:]
			for _, dep := range graph.packages[current].deps {
				if _, seen := reached[dep]; seen || graph.packages[dep] == nil {
					continue
				}
				path := append(slices.Clone(reached[current].path), current)
				reached[dep] = reach{path: path, scope: scope}
				queue = append(queue, dep)
			}
		}
	}

	var entries []Entry
	for _, name := range names {
		pkg := graph.packages[name]
		relationship, path, reason, scope, requested := Unknown, []string(nil), "", pkg.scope, ""
		if root, isRoot := roots[name]; isRoot {
			relationship, requested = Direct, root.requested
			if root.scope != "" {
				scope = root.scope
			}
			if !known {
				reason = "nothing in the lock depends on it; no manifest confirms it"
			}
		} else if found, ok := reached[name]; ok {
			path = found.path
			if scope == "" {
				scope = found.scope
			}
			if known {
				relationship = Transitive
			} else {
				reason = unknownDirectReason
			}
		} else if known && !graph.hasEdges {
			relationship, reason = Transitive, noParentsReason
		} else if known {
			reason = "not reachable from the manifest's dependencies"
		} else {
			reason = unknownDirectReason
		}
		versions := pkg.versions
		if len(versions) == 0 {
			versions = []string{""}
		}
		slices.Sort(versions)
		for _, version := range versions {
			entries = append(entries, pythonEntry(name, requested, version, scope, relationship, evidence, path, reason))
		}
	}
	return entries, warnings
}
