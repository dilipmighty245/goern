package report

import (
	"fmt"
	"sort"
	"strings"

	"goern/deps"
)

// BindingFound is one dependency record that satisfies a sink's requires_binding.
type BindingFound struct {
	Coordinate string `json:"coordinate"`
	Version    string `json:"version"`
	Evidence   string `json:"evidence"`
	Scope      string `json:"scope"`
}

// BindingLine is the classpath evidence for one sink that requires a binding.
type BindingLine struct {
	Label    string         `json:"label"`
	Requires []string       `json:"requires_binding"`
	Status   string         `json:"status"` // present | absent-in-input | unknown
	Found    []BindingFound `json:"found"`
	Reason   string         `json:"reason"`
}

// scopeIsRuntime reports whether a dependency scope (a Gradle configuration, several joined by a comma, or a
// Maven scope) can be on the production runtime classpath.
func scopeIsRuntime(scope string) bool {
	for _, part := range strings.Split(strings.ToLower(scope), ",") {
		part = strings.TrimSpace(part)
		if part == "" || strings.Contains(part, "test") || part == "provided" || part == "system" {
			continue
		}
		if strings.Contains(part, "compileonly") || strings.Contains(part, "compileclasspath") || strings.Contains(part, "annotationprocessor") {
			continue
		}
		return true
	}
	return false
}

// completeRuntimeTree reports whether an inventory is a whole resolved tree that covers the runtime classpath.
func completeRuntimeTree(inventory deps.Inventory) bool {
	if !inventory.Complete {
		return false
	}
	for _, entry := range inventory.Entries {
		if scopeIsRuntime(entry.Scope) {
			return true
		}
	}
	return false
}

func bindingEvidence(spec Spec, inventories []deps.Inventory) []BindingLine {
	lines := []BindingLine{}
	complete := false
	for _, inventory := range inventories {
		complete = complete || completeRuntimeTree(inventory)
	}
	for _, sink := range spec.Sinks {
		if len(sink.RequiresBinding) == 0 {
			continue
		}
		line := BindingLine{Label: sink.Label, Requires: append([]string{}, sink.RequiresBinding...), Found: []BindingFound{}}
		wanted := map[string]bool{}
		for _, coordinate := range sink.RequiresBinding {
			wanted[coordinate] = true
		}
		seen := map[BindingFound]bool{}
		declaredOnly, offRuntime := false, false
		for _, inventory := range inventories {
			for _, entry := range inventory.Entries {
				coordinate := entry.Group + ":" + entry.Artifact
				if !wanted[coordinate] {
					continue
				}
				switch {
				case entry.Evidence == deps.Declared:
					declaredOnly = true
				case entry.Resolved == "":
				case !scopeIsRuntime(entry.Scope):
					offRuntime = true
				default:
					found := BindingFound{Coordinate: coordinate, Version: entry.Resolved, Evidence: string(entry.Evidence), Scope: entry.Scope}
					if !seen[found] {
						seen[found] = true
						line.Found = append(line.Found, found)
					}
				}
			}
		}
		sort.Slice(line.Found, func(i, j int) bool {
			a, b := line.Found[i], line.Found[j]
			if a.Coordinate != b.Coordinate {
				return a.Coordinate < b.Coordinate
			}
			return a.Version < b.Version
		})
		list := strings.Join(sink.RequiresBinding, ", ")
		switch {
		case len(line.Found) > 0:
			line.Status = "present"
			line.Reason = "found in the dependency input"
		case complete:
			line.Status = "absent-in-input"
			line.Reason = "the dependency input is a complete runtime classpath tree and lists none of " + list
		case len(inventories) == 0:
			line.Status = "unknown"
			line.Reason = "no dependency input was given (--deps), so the runtime classpath is not known"
		case declaredOnly:
			line.Status = "unknown"
			line.Reason = "a binding is declared in a build file, but a static read cannot show the resolved runtime classpath"
		case offRuntime:
			line.Status = "unknown"
			line.Reason = "a binding appears only in a test or compile-only configuration, which is not the production runtime classpath"
		default:
			line.Status = "unknown"
			line.Reason = "the dependency input is not a complete runtime classpath tree (static build-file read, insight, lockfile or non-runtime configuration), so a missing binding proves nothing"
		}
		lines = append(lines, line)
	}
	return lines
}

// ReachLine says whether flows into a binding-dependent sink can reach the component.
type ReachLine struct {
	Label  string `json:"label"`
	Status string `json:"status"` // possible | not established | not applicable | not evaluated
	Detail string `json:"detail"`
}

func reachLines(spec Spec, dependencies DependencySection, flow FlowSection) []ReachLine {
	lines := []ReachLine{}
	for _, sink := range spec.Sinks {
		if len(sink.RequiresBinding) == 0 {
			continue
		}
		line := ReachLine{Label: sink.Label}
		var summary *SinkSummary
		for index := range flow.Sinks {
			if flow.Sinks[index].Label == sink.Label {
				summary = &flow.Sinks[index]
			}
		}
		var binding *BindingLine
		for index := range dependencies.Bindings {
			if dependencies.Bindings[index].Label == sink.Label {
				binding = &dependencies.Bindings[index]
			}
		}
		switch {
		case summary == nil:
			line.Status, line.Detail = "not evaluated", "no source-to-sink flow query ran (no --cpg)"
		case summary.Reachable == 0 && summary.Truncated:
			line.Status, line.Detail = "not established", "the flow search for this sink was truncated by "+boundNames(summary.TruncationReasons)+", so a 0 here is not an absence of flows"
		case summary.Reachable == 0:
			line.Status, line.Detail = "not applicable", "no modeled flow reaches this sink; 0 is not a safe verdict"
		case binding != nil && binding.Status == "present":
			line.Status = "possible"
			line.Detail = fmt.Sprintf("binding %s:%s present; log4j configuration not checked", binding.Found[0].Coordinate, binding.Found[0].Version)
		default:
			line.Status = "not established"
			line.Detail = "binding evidence " + bindingStatus(binding)
			if binding != nil {
				line.Detail += ": " + binding.Reason
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func bindingStatus(binding *BindingLine) string {
	if binding == nil {
		return "unknown"
	}
	return binding.Status
}

// labelKey renders a sink label as an upper-case report key fragment.
func labelKey(label string) string {
	var builder strings.Builder
	for _, character := range strings.ToUpper(label) {
		if (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') {
			builder.WriteRune(character)
		} else {
			builder.WriteByte('_')
		}
	}
	return builder.String()
}
