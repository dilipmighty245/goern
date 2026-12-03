package deps

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

type uvDependency struct {
	Name string `toml:"name"`
}

type uvPackage struct {
	Name                 string                    `toml:"name"`
	Version              string                    `toml:"version"`
	Source               map[string]any            `toml:"source"`
	Dependencies         []uvDependency            `toml:"dependencies"`
	OptionalDependencies map[string][]uvDependency `toml:"optional-dependencies"`
	DevDependencies      map[string][]uvDependency `toml:"dev-dependencies"`
	Metadata             struct {
		RequiresDist []struct {
			Name      string `toml:"name"`
			Specifier string `toml:"specifier"`
		} `toml:"requires-dist"`
	} `toml:"metadata"`
}

// parseUVLock reads uv.lock. The workspace members (source virtual or editable) are the roots:
// what they require is direct, and they are not reported as packages.
func parseUVLock(data []byte, env pyEnv) ([]Entry, []string, error) {
	var lock struct {
		Package []uvPackage `toml:"package"`
	}
	if err := toml.Unmarshal(data, &lock); err != nil {
		return nil, nil, err
	}
	graph := newPyGraph()
	directs := map[string]pyDirect{}
	requested := map[string]string{}
	members := map[string]bool{}
	addDirect := func(deps []uvDependency, scope string) {
		for _, dep := range deps {
			name := normalizePython(dep.Name)
			if members[name] {
				continue
			}
			if existing, seen := directs[name]; !seen || (existing.scope != "main" && scope == "main") {
				directs[name] = pyDirect{scope: scope}
			}
		}
	}
	for _, pkg := range lock.Package {
		_, virtual := pkg.Source["virtual"]
		_, editable := pkg.Source["editable"]
		if virtual || editable {
			members[normalizePython(pkg.Name)] = true
		}
	}
	for _, pkg := range lock.Package {
		name := normalizePython(pkg.Name)
		if members[name] {
			addDirect(pkg.Dependencies, "main")
			for _, group := range sortedKeys(pkg.OptionalDependencies) {
				addDirect(pkg.OptionalDependencies[group], "optional:"+group)
			}
			for _, group := range sortedKeys(pkg.DevDependencies) {
				addDirect(pkg.DevDependencies[group], group)
			}
			for _, required := range pkg.Metadata.RequiresDist {
				if _, seen := requested[normalizePython(required.Name)]; !seen {
					requested[normalizePython(required.Name)] = required.Specifier
				}
			}
			continue
		}
		var deps []string
		for _, dep := range pkg.Dependencies {
			deps = append(deps, dep.Name)
		}
		for _, group := range sortedKeys(pkg.OptionalDependencies) {
			for _, dep := range pkg.OptionalDependencies[group] {
				deps = append(deps, dep.Name)
			}
		}
		graph.add(name, pkg.Version, "", deps)
	}
	for name := range members {
		delete(graph.packages, name)
	}
	for name, direct := range directs {
		direct.requested = requested[name]
		directs[name] = direct
	}
	known := len(directs) > 0
	var warnings []string
	if !known {
		var siblingWarnings []string
		directs, known, siblingWarnings = env.siblingDirects()
		warnings = append(warnings, siblingWarnings...)
	}
	entries, classified := graph.classify(directs, known, Locked)
	return entries, append(warnings, classified...), nil
}

func sortedKeys[Value any](values map[string]Value) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// parsePoetryLock reads poetry.lock. The direct set comes from the pyproject.toml beside it.
func parsePoetryLock(data []byte, env pyEnv) ([]Entry, []string, error) {
	var lock struct {
		Package []struct {
			Name         string         `toml:"name"`
			Version      string         `toml:"version"`
			Category     string         `toml:"category"`
			Groups       []string       `toml:"groups"`
			Dependencies map[string]any `toml:"dependencies"`
		} `toml:"package"`
	}
	if err := toml.Unmarshal(data, &lock); err != nil {
		return nil, nil, err
	}
	graph := newPyGraph()
	for _, pkg := range lock.Package {
		scope := pkg.Category
		if len(pkg.Groups) > 0 {
			scope = groupScope(pkg.Groups, "main")
		}
		graph.add(pkg.Name, pkg.Version, scope, sortedKeys(pkg.Dependencies))
	}
	return classifyWithSiblings(graph, env, Locked)
}

// parsePDMLock reads pdm.lock. Dependencies are PEP 508 strings.
func parsePDMLock(data []byte, env pyEnv) ([]Entry, []string, error) {
	var lock struct {
		Package []struct {
			Name         string   `toml:"name"`
			Version      string   `toml:"version"`
			Groups       []string `toml:"groups"`
			Dependencies []string `toml:"dependencies"`
		} `toml:"package"`
	}
	if err := toml.Unmarshal(data, &lock); err != nil {
		return nil, nil, err
	}
	graph := newPyGraph()
	for _, pkg := range lock.Package {
		var deps []string
		for _, text := range pkg.Dependencies {
			if name, _, ok := parseRequirement(text); ok {
				deps = append(deps, name)
			}
		}
		graph.add(pkg.Name, pkg.Version, groupScope(pkg.Groups, "default"), deps)
	}
	return classifyWithSiblings(graph, env, Locked)
}

// groupScope names the scope of a package that belongs to several lock groups: the main group if
// it is one of them, otherwise the first group alphabetically.
func groupScope(groups []string, mainGroup string) string {
	if slices.Contains(groups, mainGroup) {
		return "main"
	}
	if len(groups) == 0 {
		return ""
	}
	sorted := slices.Clone(groups)
	slices.Sort(sorted)
	return sorted[0]
}

// parsePylock reads a PEP 751 pylock.toml. Parents are recorded only if the tool that wrote the
// file chose to include them.
func parsePylock(data []byte, env pyEnv) ([]Entry, []string, error) {
	var lock struct {
		Packages []struct {
			Name         string `toml:"name"`
			Version      string `toml:"version"`
			Dependencies []struct {
				Name string `toml:"name"`
			} `toml:"dependencies"`
		} `toml:"packages"`
	}
	if err := toml.Unmarshal(data, &lock); err != nil {
		return nil, nil, err
	}
	graph := newPyGraph()
	for _, pkg := range lock.Packages {
		var deps []string
		for _, dep := range pkg.Dependencies {
			deps = append(deps, dep.Name)
		}
		graph.add(pkg.Name, pkg.Version, "", deps)
	}
	return classifyWithSiblings(graph, env, Locked)
}

// parsePipfileLock reads Pipfile.lock. The lock lists packages without parents, so only the
// Pipfile beside it separates direct from transitive packages.
func parsePipfileLock(data []byte, env pyEnv) ([]Entry, []string, error) {
	var lock map[string]json.RawMessage
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, nil, err
	}
	graph := newPyGraph()
	for _, section := range []struct{ key, scope string }{{"default", "main"}, {"develop", "dev"}} {
		raw, ok := lock[section.key]
		if !ok {
			continue
		}
		var packages map[string]struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(raw, &packages); err != nil {
			return nil, nil, fmt.Errorf("section %q: %w", section.key, err)
		}
		for _, name := range sortedKeys(packages) {
			graph.add(name, strings.TrimPrefix(strings.TrimPrefix(packages[name].Version, "=="), "="), section.scope, nil)
		}
	}
	return classifyWithSiblings(graph, env, Locked)
}

func classifyWithSiblings(graph *pyGraph, env pyEnv, evidence Evidence) ([]Entry, []string, error) {
	directs, known, warnings := env.siblingDirects()
	entries, classified := graph.classify(directs, known, evidence)
	return entries, append(warnings, classified...), nil
}
