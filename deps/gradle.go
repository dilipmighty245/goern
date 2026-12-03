package deps

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var (
	configHeader = regexp.MustCompile(`^([A-Za-z][\w.\-]*) - `)
	insightHead  = regexp.MustCompile(`^([^\s:>]+):([^\s:]+)(?::(.+?))?(?: -> (.+))?$`)
	insightTree  = regexp.MustCompile(`^((?:[| ]{4}[| ])*)[+\\]--- (.*)$`)
)

// gradleCoordinate splits "group:name[:version]" and drops a trailing " (*)", " (c)", " (n)" marker.
func trimGradleMarkers(text string) (clean string, constraint, failed bool) {
	text = strings.TrimSpace(text)
	for {
		switch {
		case strings.HasSuffix(text, " (*)"):
			text = strings.TrimSuffix(text, " (*)")
		case strings.HasSuffix(text, " (n)"):
			text = strings.TrimSuffix(text, " (n)")
		case strings.HasSuffix(text, " (c)"):
			text = strings.TrimSuffix(text, " (c)")
			constraint = true
		case strings.HasSuffix(text, " FAILED"):
			text = strings.TrimSuffix(text, " FAILED")
			failed = true
		default:
			return strings.TrimSpace(text), constraint, failed
		}
	}
}

func splitCoordinate(text string) (group, artifact, version string) {
	parts := strings.SplitN(text, ":", 3)
	switch len(parts) {
	case 1:
		return "", parts[0], ""
	case 2:
		return parts[0], parts[1], ""
	}
	return parts[0], parts[1], parts[2]
}

// gradleLabel names a node of a dependency tree without its version: "group:artifact" or "project :x".
func gradleLabel(text string) string {
	text, _, _ = trimGradleMarkers(text)
	if i := strings.Index(text, " -> "); i >= 0 {
		text = text[:i]
	}
	if strings.HasPrefix(text, "project ") || !strings.Contains(text, ":") {
		return text
	}
	group, artifact, _ := splitCoordinate(text)
	return group + ":" + artifact
}

// resolveGradleLine interprets "left [-> right]": the requested and resolved coordinates.
func resolveGradleLine(text string) (group, artifact, requested, resolved string) {
	left, right, changed := strings.Cut(text, " -> ")
	if strings.HasPrefix(left, "project ") && !changed {
		return "", left, "", ""
	}
	group, artifact, requested = splitCoordinate(left)
	if !changed {
		return group, artifact, requested, requested
	}
	right = strings.TrimSpace(right)
	switch {
	case strings.HasPrefix(right, "project "):
		return "", right, requested, ""
	case strings.Contains(right, ":"):
		group, artifact, resolved = splitCoordinate(right)
		return group, artifact, requested, resolved
	}
	return group, artifact, requested, right
}

func parseGradleTree(text string) ([]Entry, []string, error) {
	var entries []Entry
	var warnings []string
	scope := ""
	var stack []string
	for _, line := range splitLines(text) {
		marker := -1
		for _, token := range []string{"+--- ", `\--- `} {
			if i := strings.Index(line, token); i >= 0 && (marker < 0 || i < marker) {
				marker = i
			}
		}
		if marker < 0 || marker%5 != 0 || strings.Trim(line[:marker], "| ") != "" {
			if match := configHeader.FindStringSubmatch(line); match != nil {
				scope = match[1]
				stack = stack[:0]
			}
			continue
		}
		depth := marker / 5
		rest, constraint, failed := trimGradleMarkers(line[marker+5:])
		if constraint {
			continue
		}
		group, artifact, requested, resolved := resolveGradleLine(rest)
		if depth > len(stack) {
			continue
		}
		stack = append(stack[:depth], gradleLabel(rest))
		entry := Entry{Group: group, Artifact: artifact, Requested: requested, Resolved: resolved, Scope: scope, Evidence: Resolved,
			Relationship: Transitive, Path: append([]string{}, stack[:depth]...)}
		if depth == 0 {
			entry.Relationship = Direct
		}
		if requested != "" && resolved != "" && requested != resolved && !strings.HasPrefix(requested, "{") {
			entry.Reason = fmt.Sprintf("version changed: %s -> %s (conflict resolution, constraint, force or rule; dependencyInsight names the cause)", requested, resolved)
		} else if strings.HasPrefix(requested, "{") && requested != resolved {
			entry.Reason = "version constrained: " + requested + " -> " + resolved
		}
		if failed {
			entry.Resolved = ""
			warnings = append(warnings, fmt.Sprintf("dependency resolution FAILED for %s:%s", group, artifact))
		}
		entries = append(entries, entry)
		if err := checkEntryCount(entries); err != nil {
			return nil, nil, err
		}
	}
	return entries, warnings, nil
}

type insightBlock struct {
	group, artifact, requested, resolved string
	reasons                              []string
	tree                                 [][2]string // depth, label
}

func parseGradleInsight(text string) ([]Entry, []string, error) {
	var blocks []*insightBlock
	var current *insightBlock
	inReasons := false
	for _, line := range splitLines(text) {
		if strings.TrimSpace(line) == "" {
			inReasons = false
			continue
		}
		if line[0] != ' ' && line[0] != '\t' && !strings.HasPrefix(line, "+---") && !strings.HasPrefix(line, `\---`) {
			if match := insightHead.FindStringSubmatch(line); match != nil && !strings.Contains(match[1], "/") && !strings.HasPrefix(line, "project ") {
				block := &insightBlock{group: match[1], artifact: match[2], requested: match[3], resolved: match[3]}
				if match[4] != "" {
					block.resolved = match[4]
				}
				blocks = append(blocks, block)
				current = block
				inReasons = false
				if len(blocks) > MaxEntries {
					return nil, nil, fmt.Errorf("more than %d entries", MaxEntries)
				}
				continue
			}
		}
		if current == nil {
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "Selection reasons:":
			inReasons = true
		case inReasons && strings.HasPrefix(trimmed, "- "):
			current.reasons = append(current.reasons, strings.TrimSpace(trimmed[2:]))
		default:
			if match := insightTree.FindStringSubmatch(line); match != nil {
				current.tree = append(current.tree, [2]string{fmt.Sprint(len(match[1]) / 5), match[2]})
				inReasons = false
			}
		}
	}
	reasons := map[string]map[string]bool{}
	withTree := map[string]bool{}
	for _, block := range blocks {
		key := block.group + ":" + block.artifact + ":" + block.resolved
		if reasons[key] == nil {
			reasons[key] = map[string]bool{}
		}
		for _, reason := range block.reasons {
			reasons[key][reason] = true
		}
		if len(block.tree) > 0 {
			withTree[key] = true
		}
	}
	var entries []Entry
	for _, block := range blocks {
		key := block.group + ":" + block.artifact + ":" + block.resolved
		if len(block.tree) == 0 && withTree[key] {
			continue
		}
		entry := Entry{Group: block.group, Artifact: block.artifact, Requested: block.requested, Resolved: block.resolved,
			Evidence: Resolved, Relationship: Unknown, Path: []string{}, Reason: joinSorted(reasons[key], "; ")}
		if len(block.tree) > 0 {
			path, scope, ok := insightPath(block.tree)
			if ok {
				entry.Path, entry.Scope = path, scope
				entry.Relationship = Transitive
				if len(path) == 0 {
					entry.Relationship = Direct
				}
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil, nil
}

// insightPath returns the dependents chain, from the project down to the dependency's parent,
// of the shortest root-to-leaf branch of a dependencyInsight tree (the leaf is the configuration).
func insightPath(tree [][2]string) (path []string, scope string, ok bool) {
	type branch struct{ labels []string }
	var branches [][]string
	var stack []string
	for index, row := range tree {
		depth := 0
		fmt.Sscan(row[0], &depth)
		if depth > len(stack) {
			continue
		}
		stack = append(stack[:depth], gradleLabel(row[1]))
		leaf := index+1 == len(tree)
		if !leaf {
			next := 0
			fmt.Sscan(tree[index+1][0], &next)
			leaf = next <= depth
		}
		if leaf {
			branches = append(branches, append([]string{}, stack...))
		}
	}
	if len(branches) == 0 {
		return nil, "", false
	}
	sort.SliceStable(branches, func(i, j int) bool {
		if len(branches[i]) != len(branches[j]) {
			return len(branches[i]) < len(branches[j])
		}
		return strings.Join(branches[i], ">") < strings.Join(branches[j], ">")
	})
	best := branches[0]
	leaf := best[len(best)-1]
	if !strings.ContainsAny(leaf, ": ") {
		scope = leaf
		best = best[:len(best)-1]
	}
	path = make([]string, 0, len(best))
	for index := len(best) - 1; index >= 0; index-- {
		path = append(path, best[index])
	}
	return path, scope, true
}

func parseLockfile(text string) ([]Entry, []string, error) {
	var entries []Entry
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "empty=") {
			continue
		}
		coordinate, scope, _ := strings.Cut(line, "=")
		group, artifact, version := splitCoordinate(coordinate)
		if group == "" || version == "" {
			continue
		}
		entries = append(entries, Entry{Group: group, Artifact: artifact, Requested: version, Resolved: version, Scope: scope,
			Relationship: Unknown, Path: []string{}, Evidence: Locked, Reason: "locked by gradle.lockfile"})
		if err := checkEntryCount(entries); err != nil {
			return nil, nil, err
		}
	}
	return entries, nil, nil
}
