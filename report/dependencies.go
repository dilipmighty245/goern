package report

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"goern/advisory"
	"goern/deps"
	"goern/jarindex"
)

type MethodLine struct {
	Class    string `json:"class"`
	Method   string `json:"method"`
	Status   string `json:"status"` // present | absent | jar not found | jar unreadable | not checked: <why>
	Evidence string `json:"evidence"`
	Detail   string `json:"detail,omitempty"`
}

// DependencySection is the dependency half of the report: what the build-tool evidence and the
// advisory snapshot say about the component.
type DependencySection struct {
	Present          bool          `json:"component_present"`
	Relationship     string        `json:"dependency_relationship"` // DIRECT | TRANSITIVE | UNKNOWN | NOT_FOUND
	RequestedVersion string        `json:"requested_version"`
	ResolvedVersion  string        `json:"resolved_version"`
	Evidence         string        `json:"evidence"` // resolved | locked | declared | ""
	Scope            string        `json:"scope"`
	Path             []string      `json:"path"`
	SelectionReason  string        `json:"selection_reason"`
	Affected         string        `json:"affected"` // yes | no | unknown | yes-declared
	AdvisoryID       string        `json:"advisory_id"`
	MatchedRange     string        `json:"matched_range"`
	FixedVersions    []string      `json:"fixed_versions"`
	AdvisoryNote     string        `json:"advisory_note"`
	Summary          string        `json:"summary"`
	Entries          []deps.Entry  `json:"entries"`
	Methods          []MethodLine  `json:"vulnerable_methods"`
	Warnings         []string      `json:"warnings"`
	Bindings         []BindingLine `json:"binding_evidence"`
}

func evidenceRank(evidence deps.Evidence) int {
	switch evidence {
	case deps.Resolved:
		return 0
	case deps.Locked:
		return 1
	}
	return 2
}

func relationshipRank(relationship deps.Relationship) int {
	switch relationship {
	case deps.Direct:
		return 0
	case deps.Transitive:
		return 1
	}
	return 2
}

const overrideWarning = "resolved version is unknown"

// Dependencies evaluates the component of the spec against the inventories and advisories.
// jarRoots, when given, are searched read-only for the component's jar to check the
// vulnerable methods.
func Dependencies(spec Spec, inventories []deps.Inventory, advisories []advisory.Advisory, jarRoots []string) DependencySection {
	merged := deps.Merge(inventories...)
	section := DependencySection{Relationship: "NOT_FOUND", Path: []string{}, FixedVersions: []string{}, Methods: []MethodLine{}, Warnings: append([]string{}, merged.Warnings...), Bindings: bindingEvidence(spec, inventories)}
	name := spec.Component.Group + ":" + spec.Component.Artifact
	entries := merged.Find(spec.Component.Group, spec.Component.Artifact)
	section.Entries = entries
	if section.Entries == nil {
		section.Entries = []deps.Entry{}
	}
	section.ResolvedVersion = "UNKNOWN - component not found in the dependency inputs"
	if len(entries) == 0 {
		section.Summary = name + " not found in the supplied dependency inputs; this does not prove it is absent from the runtime classpath"
		section.Affected = "unknown"
		section.AdvisoryNote = advisoryNote(spec, advisories, nil)
		section.Methods = methodLines(spec, section, nil, jarRoots)
		return section
	}
	ordered := append([]deps.Entry{}, entries...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if evidenceRank(a.Evidence) != evidenceRank(b.Evidence) {
			return evidenceRank(a.Evidence) < evidenceRank(b.Evidence)
		}
		if relationshipRank(a.Relationship) != relationshipRank(b.Relationship) {
			return relationshipRank(a.Relationship) < relationshipRank(b.Relationship)
		}
		return len(a.Path) < len(b.Path)
	})
	primary := ordered[0]
	section.Present = true
	section.Relationship = string(primary.Relationship)
	section.RequestedVersion = primary.Requested
	section.Evidence = string(primary.Evidence)
	section.Scope = primary.Scope
	section.Path = append([]string{}, primary.Path...)
	section.SelectionReason = primary.Reason
	if primary.Evidence == deps.Declared {
		section.ResolvedVersion = "UNKNOWN - declared only; the resolved version needs gradle or maven output"
		section.Warnings = append(section.Warnings, "resolved version is unknown: only declared versions were read, and a build file cannot show forced, managed or conflict-resolved versions")
	} else {
		section.ResolvedVersion = primary.Resolved
	}
	resolvedVersions := map[string]bool{}
	for _, entry := range entries {
		if entry.Resolved != "" {
			resolvedVersions[entry.Resolved] = true
		}
	}
	if len(resolvedVersions) > 1 {
		list := make([]string, 0, len(resolvedVersions))
		for version := range resolvedVersions {
			list = append(list, version)
		}
		sort.Strings(list)
		section.Warnings = append(section.Warnings, fmt.Sprintf("%s resolves to several versions across inputs or configurations: %s", name, strings.Join(list, ", ")))
	}
	findings := advisory.MatchInventory(advisories, spec.CVE, entries)
	section.AdvisoryNote = advisoryNote(spec, advisories, findings)
	section.Affected = judge(&section, findings, merged.Warnings)
	section.Summary = fmt.Sprintf("%s: requested %s, resolved %s (%s, %s)", name, orNone(primary.Requested), orNone(primary.Resolved), section.Evidence, section.Relationship)
	section.Methods = methodLines(spec, section, &primary, jarRoots)
	sort.Strings(section.Warnings)
	return section
}

func orNone(value string) string {
	if value == "" {
		return "none"
	}
	return value
}

func advisoryNote(spec Spec, advisories []advisory.Advisory, findings []advisory.Finding) string {
	if len(advisories) == 0 {
		return "no advisory snapshot supplied (--advisories); affected status is unknown"
	}
	for _, record := range advisories {
		if record.Has(spec.CVE) {
			if len(findings) == 0 {
				return "advisory " + record.ID + " does not list " + spec.Component.Group + ":" + spec.Component.Artifact + " or the component is absent"
			}
			return "advisory " + record.ID + " from the supplied snapshot (only as good as the snapshot)"
		}
	}
	return "no advisory for " + spec.CVE + " in the supplied snapshot; affected status is unknown"
}

// judge decides the affected status: resolved or locked versions outrank declared ones, and a
// declared-only answer is never "no" and never firm when the build file overrides versions.
func judge(section *DependencySection, findings []advisory.Finding, inventoryWarnings []string) string {
	var resolved, declared []advisory.Finding
	for _, finding := range findings {
		if finding.VersionSource == "resolved" {
			resolved = append(resolved, finding)
		} else if finding.VersionSource == "requested" {
			declared = append(declared, finding)
		}
	}
	take := func(finding advisory.Finding) {
		section.AdvisoryID, section.MatchedRange = finding.AdvisoryID, finding.Match.Range
		section.FixedVersions = finding.Match.Fixed
	}
	for _, finding := range resolved {
		if finding.Match.Affected {
			take(finding)
			return "yes"
		}
	}
	if len(resolved) > 0 {
		section.AdvisoryID = resolved[0].AdvisoryID
		section.FixedVersions = resolved[0].Match.Fixed
		for _, finding := range declared {
			if finding.Match.Affected {
				section.Warnings = append(section.Warnings, fmt.Sprintf("declared version %s is in the affected range, but the resolved version %s is not", finding.Version, resolved[0].Version))
			}
		}
		return "no"
	}
	for _, finding := range declared {
		if finding.Match.Affected {
			take(finding)
			for _, warning := range inventoryWarnings {
				if strings.Contains(warning, "overrides or constrains versions") {
					section.AdvisoryNote += "; the declared version is in range but the build file overrides versions, so the effective version is unknown"
					return "unknown"
				}
			}
			return "yes-declared"
		}
	}
	return "unknown"
}

func methodLines(spec Spec, section DependencySection, primary *deps.Entry, jarRoots []string) []MethodLine {
	lines := make([]MethodLine, 0, len(spec.VulnerableMethods))
	var index *jarindex.Index
	var status, detail string
	switch {
	case primary == nil:
		status = "not checked: component not found"
	case primary.Evidence == deps.Declared:
		status = "not checked: resolved version unknown"
	case len(jarRoots) == 0:
		status = "not checked: no --jar-root given"
	default:
		path, err := jarindex.FindJar(jarRoots, spec.Component.Group, spec.Component.Artifact, primary.Resolved)
		if errors.Is(err, jarindex.ErrJarNotFound) {
			status, detail = "jar not found", err.Error()
		} else if err != nil {
			status, detail = "jar unreadable", err.Error()
		} else if read, err := jarindex.ReadJar(path); err != nil {
			status, detail = "jar unreadable", err.Error()
		} else {
			index = &read
			detail = path
		}
	}
	for _, method := range spec.VulnerableMethods {
		line := MethodLine{Class: method.Class, Method: method.Method, Status: status, Evidence: "none", Detail: detail}
		if index != nil {
			line.Evidence = "jar-index"
			switch {
			case index.HasMethod(method.Class, method.Method):
				line.Status = "present"
			case index.HasClass(method.Class):
				line.Status, line.Detail = "absent", "class is in the jar, method is not: "+detail
			default:
				line.Status, line.Detail = "absent", "class is not in the jar: "+detail
			}
		}
		lines = append(lines, line)
	}
	return lines
}
