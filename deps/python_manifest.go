package deps

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// pyRequirement is one declared dependency: a normalised name, its specifier text and the scope
// (main, dev, optional:<extra> or a dependency group) it belongs to.
type pyRequirement struct{ name, spec, scope string }

func requirementsFromStrings(values any, scope string) []pyRequirement {
	var found []pyRequirement
	list, _ := values.([]any)
	for _, value := range list {
		if text, ok := value.(string); ok {
			if name, spec, parsed := parseRequirement(text); parsed {
				found = append(found, pyRequirement{name, spec, scope})
			}
		}
	}
	return found
}

func tableOf(value any) map[string]any {
	table, _ := value.(map[string]any)
	return table
}

// poetrySpec describes a Poetry dependency value: a version string, or a table with a version,
// git, path or url source.
func poetrySpec(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		if version, ok := typed["version"].(string); ok {
			return version
		}
		for _, key := range []string{"git", "path", "url"} {
			if source, ok := typed[key].(string); ok {
				return "@ " + key + ":" + source
			}
		}
	case []any:
		if len(typed) > 0 {
			return poetrySpec(typed[0])
		}
	}
	return ""
}

func poetryRequirements(table map[string]any, scope string) []pyRequirement {
	var found []pyRequirement
	for _, name := range sortedKeys(table) {
		if strings.EqualFold(name, "python") {
			continue
		}
		found = append(found, pyRequirement{normalizePython(name), poetrySpec(table[name]), scope})
	}
	return found
}

// pyprojectRequirements reads every dependency table a pyproject.toml can carry: PEP 621
// (project), PEP 735 (dependency-groups), Poetry, PDM and uv. Build requirements are not
// dependencies of the project and are skipped.
func pyprojectRequirements(data []byte) ([]pyRequirement, []string, error) {
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, nil, err
	}
	var found []pyRequirement
	var warnings []string
	project := tableOf(document["project"])
	found = append(found, requirementsFromStrings(project["dependencies"], "main")...)
	optional := tableOf(project["optional-dependencies"])
	for _, extra := range sortedKeys(optional) {
		found = append(found, requirementsFromStrings(optional[extra], "optional:"+extra)...)
	}
	if dynamic, _ := project["dynamic"].([]any); slices.Contains(dynamic, any("dependencies")) {
		warnings = append(warnings, "project.dependencies is dynamic (computed at build time), so the declared set may be incomplete")
	}
	groups := tableOf(document["dependency-groups"])
	for _, group := range sortedKeys(groups) {
		found = append(found, requirementsFromStrings(groups[group], group)...)
	}
	tool := tableOf(document["tool"])
	poetry := tableOf(tool["poetry"])
	found = append(found, poetryRequirements(tableOf(poetry["dependencies"]), "main")...)
	found = append(found, poetryRequirements(tableOf(poetry["dev-dependencies"]), "dev")...)
	poetryGroups := tableOf(poetry["group"])
	for _, group := range sortedKeys(poetryGroups) {
		found = append(found, poetryRequirements(tableOf(tableOf(poetryGroups[group])["dependencies"]), group)...)
	}
	pdmGroups := tableOf(tableOf(tool["pdm"])["dev-dependencies"])
	for _, group := range sortedKeys(pdmGroups) {
		found = append(found, requirementsFromStrings(pdmGroups[group], group)...)
	}
	found = append(found, requirementsFromStrings(tableOf(tool["uv"])["dev-dependencies"], "dev")...)
	return found, warnings, nil
}

func declaredPython(requirements []pyRequirement) []Entry {
	entries := make([]Entry, 0, len(requirements))
	for _, requirement := range requirements {
		entries = append(entries, pythonEntry(requirement.name, requirement.spec, "", requirement.scope, Direct, Declared, nil, ""))
	}
	return entries
}

func parsePyproject(data []byte) ([]Entry, []string, error) {
	requirements, warnings, err := pyprojectRequirements(data)
	if err != nil {
		return nil, nil, err
	}
	return declaredPython(requirements), warnings, nil
}

func pipfileRequirements(data []byte) ([]pyRequirement, error) {
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	var found []pyRequirement
	found = append(found, poetryRequirements(tableOf(document["packages"]), "main")...)
	found = append(found, poetryRequirements(tableOf(document["dev-packages"]), "dev")...)
	return found, nil
}

func parsePipfile(data []byte) ([]Entry, []string, error) {
	requirements, err := pipfileRequirements(data)
	if err != nil {
		return nil, nil, err
	}
	return declaredPython(requirements), nil, nil
}

// parseSetupCfg reads install_requires and extras_require from the INI of a setuptools project.
// setup.py is code and is never read.
func parseSetupCfg(data []byte) ([]Entry, []string, error) {
	var requirements []pyRequirement
	section, key := "", ""
	for _, raw := range splitLines(string(data)) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section, key = strings.ToLower(strings.Trim(trimmed, "[]")), ""
			continue
		}
		scope, wanted := "", false
		if raw[0] == ' ' || raw[0] == '\t' {
			scope, wanted = setupScope(section, key)
			if wanted {
				if name, spec, ok := parseRequirement(trimmed); ok {
					requirements = append(requirements, pyRequirement{name, spec, scope})
				}
			}
			continue
		}
		name, value, found := strings.Cut(trimmed, "=")
		if !found {
			name, value, found = strings.Cut(trimmed, ":")
		}
		if !found {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(name))
		if scope, wanted = setupScope(section, key); wanted && strings.TrimSpace(value) != "" {
			if name, spec, ok := parseRequirement(strings.TrimSpace(value)); ok {
				requirements = append(requirements, pyRequirement{name, spec, scope})
			}
		}
	}
	return declaredPython(requirements), nil, nil
}

func setupScope(section, key string) (string, bool) {
	switch {
	case section == "options" && key == "install_requires":
		return "main", true
	case section == "options.extras_require" && key != "":
		return "optional:" + key, true
	}
	return "", false
}

var (
	requirementComment = regexp.MustCompile(`(^|\s)#.*$`)
	viaHeader          = regexp.MustCompile(`^#\s*via(?:\s+(.*))?$`)
	viaItem            = regexp.MustCompile(`^#\s{2,}(\S.*)$`)
	eggName            = regexp.MustCompile(`[#&]egg=([A-Za-z0-9._-]+)`)
)

const maxRequirementDepth = 8

// requirementItem is one requirement line. via lists the parents (the packages that require this
// one) named by pip-compile or uv annotations; fromFile is set when the annotation is "-r file", which marks a direct requirement.
type requirementItem struct {
	name, spec, scope string
	via               []string
	annotated         bool
	fromFile          bool
}

type requirementsState struct {
	env      pyEnv
	items    []*requirementItem
	visited  map[string]bool
	warnings []string
	locklike bool
}

// parseRequirements reads a requirements file and the files it includes with -r. A file that
// pip-compile or uv wrote (it says so, or carries hashes) is a lock: exact pins are Locked, and
// the "# via" annotations give each package its parents.
func parseRequirements(source string, data []byte, env pyEnv) ([]Entry, []string, error) {
	state := &requirementsState{env: env, visited: map[string]bool{}}
	state.read(env.dir, filepath.Base(source), data, 0)
	if len(state.items) == 0 {
		return nil, state.warnings, nil
	}
	annotated := slices.ContainsFunc(state.items, func(item *requirementItem) bool { return item.annotated })
	switch {
	case annotated:
		graph := newPyGraph()
		directs := map[string]pyDirect{}
		pins := map[string]string{}
		for _, item := range state.items {
			graph.add(item.name, state.pin(item), item.scope, nil)
			if _, seen := pins[item.name]; !seen {
				pins[item.name] = item.spec
			}
			if item.fromFile || len(item.via) == 0 {
				directs[item.name] = pyDirect{scope: item.scope, requested: item.spec}
			}
		}
		for _, item := range state.items {
			for _, parent := range item.via {
				if graph.packages[normalizePython(parent)] != nil {
					graph.add(parent, "", "", []string{item.name})
				}
			}
		}
		graph.hasEdges = true
		entries, warnings := graph.classify(directs, true, state.evidence())
		for index := range entries {
			if entries[index].Relationship != Direct {
				entries[index].Requested = pins[entries[index].Artifact]
			}
		}
		return entries, append(state.warnings, warnings...), nil
	case state.locklike:
		graph := newPyGraph()
		pins := map[string]string{}
		for _, item := range state.items {
			graph.add(item.name, state.pin(item), item.scope, nil)
			pins[item.name] = item.spec
		}
		directs, known, siblingWarnings := env.siblingDirects()
		entries, warnings := graph.classify(directs, known, Locked)
		for index := range entries {
			if entries[index].Requested == "" {
				entries[index].Requested = pins[entries[index].Artifact]
			}
		}
		return entries, append(append(state.warnings, siblingWarnings...), warnings...), nil
	}
	entries := make([]Entry, 0, len(state.items))
	for _, item := range state.items {
		entries = append(entries, pythonEntry(item.name, item.spec, "", item.scope, Direct, Declared, nil, ""))
	}
	return entries, state.warnings, nil
}

func (state *requirementsState) evidence() Evidence {
	if state.locklike {
		return Locked
	}
	return Declared
}

// pin is the locked version of an item: an exact pin in a file that is a lock, else nothing.
func (state *requirementsState) pin(item *requirementItem) string {
	if state.locklike || item.annotated {
		return exactPin(item.spec)
	}
	return ""
}

func (state *requirementsState) read(dir, name string, data []byte, depth int) {
	scope := strings.TrimSuffix(name, filepath.Ext(name))
	var current *requirementItem
	inVia := false
	var pending string
	for _, raw := range splitLines(string(data)) {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "#") {
			state.comment(trimmed, current, &inVia)
			continue
		}
		inVia = false
		if strings.HasSuffix(trimmed, "\\") {
			pending += strings.TrimSuffix(trimmed, "\\") + " "
			continue
		}
		line := strings.TrimSpace(requirementComment.ReplaceAllString(pending+trimmed, ""))
		pending = ""
		if line == "" {
			continue
		}
		if strings.Contains(line, "--hash=") {
			state.locklike = true
		}
		if item := state.line(dir, line, scope, depth); item != nil {
			current = item
		}
	}
}

func (state *requirementsState) comment(text string, current *requirementItem, inVia *bool) {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "autogenerated by pip-compile") || strings.Contains(lower, "autogenerated by uv") ||
		strings.Contains(lower, "uv pip compile") || strings.Contains(lower, "pip-compile") && strings.Contains(lower, "command") {
		state.locklike = true
	}
	if current == nil {
		return
	}
	if match := viaHeader.FindStringSubmatch(text); match != nil {
		current.annotated = true
		*inVia = match[1] == ""
		for _, part := range strings.Split(match[1], ",") {
			current.addVia(part)
		}
		return
	}
	if match := viaItem.FindStringSubmatch(text); match != nil && *inVia {
		current.addVia(match[1])
		return
	}
	*inVia = false
}

func (item *requirementItem) addVia(text string) {
	text = strings.TrimSpace(text)
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	switch {
	case fields[0] == "-r" || strings.HasPrefix(fields[0], "-r"):
		item.fromFile = true
	case strings.HasPrefix(fields[0], "-"):
	default:
		item.via = append(item.via, fields[0])
	}
}

func (state *requirementsState) line(dir, line, scope string, depth int) *requirementItem {
	if include, ok := optionValue(line, "-r", "--requirement"); ok {
		state.include(dir, include, depth)
		return nil
	}
	if _, ok := optionValue(line, "-c", "--constraint"); ok {
		return nil
	}
	if target, ok := optionValue(line, "-e", "--editable"); ok {
		match := eggName.FindStringSubmatch(target)
		if match == nil {
			state.warnings = append(state.warnings, fmt.Sprintf("editable requirement %q has no #egg= name and was skipped", target))
			return nil
		}
		return state.add(normalizePython(match[1]), "@ "+target, scope)
	}
	if strings.HasPrefix(line, "-") {
		return nil
	}
	if cut := strings.Index(line, " --"); cut >= 0 {
		line = line[:cut]
	}
	name, spec, ok := parseRequirement(line)
	if !ok {
		state.warnings = append(state.warnings, fmt.Sprintf("requirement %q is not a package name with a version specifier and was skipped", line))
		return nil
	}
	return state.add(name, spec, scope)
}

func (state *requirementsState) add(name, spec, scope string) *requirementItem {
	item := &requirementItem{name: name, spec: spec, scope: scope}
	state.items = append(state.items, item)
	return item
}

func optionValue(line, short, long string) (string, bool) {
	for _, prefix := range []string{long + "=", long + " ", short + " "} {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
		}
	}
	if strings.HasPrefix(line, short) && len(line) > len(short) && line[len(short)] != '-' && line[len(short)] != ' ' && short != "-e" {
		return strings.TrimSpace(line[len(short):]), true
	}
	return "", false
}

func (state *requirementsState) include(dir, name string, depth int) {
	if depth >= maxRequirementDepth {
		state.warnings = append(state.warnings, fmt.Sprintf("-r %s is nested deeper than %d files and was not read", name, maxRequirementDepth))
		return
	}
	path := filepath.Clean(filepath.Join(dir, name))
	if state.visited[path] {
		return
	}
	state.visited[path] = true
	data, ok := state.env.read(path)
	if !ok {
		state.warnings = append(state.warnings, fmt.Sprintf("-r %s could not be read, so its requirements are missing", name))
		return
	}
	state.read(filepath.Dir(path), filepath.Base(path), data, depth+1)
}
