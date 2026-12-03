// Package advisory reads OSV advisory JSON and judges dependency versions against it.
// It is offline: the advisory data is only as good as the snapshot the user supplies.
package advisory

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"goern/deps"
)

const (
	MaxFileBytes = 8 << 20
	MaxFiles     = 20000
)

type Package struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
}

type Event struct {
	Introduced   string `json:"introduced,omitempty"`
	Fixed        string `json:"fixed,omitempty"`
	LastAffected string `json:"last_affected,omitempty"`
	Limit        string `json:"limit,omitempty"`
}

type Range struct {
	Type   string  `json:"type"`
	Events []Event `json:"events"`
}

type Affected struct {
	Package  Package  `json:"package"`
	Ranges   []Range  `json:"ranges"`
	Versions []string `json:"versions"`
}

type Advisory struct {
	ID       string     `json:"id"`
	Aliases  []string   `json:"aliases"`
	Summary  string     `json:"summary"`
	Affected []Affected `json:"affected"`
}

// Load reads one OSV JSON file, or every *.json file directly inside a directory.
func Load(path string) ([]Advisory, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	var files []string
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() && strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
				files = append(files, filepath.Join(path, entry.Name()))
			}
		}
		if len(files) > MaxFiles {
			return nil, fmt.Errorf("advisory: %s holds more than %d files", path, MaxFiles)
		}
	} else if info.Mode().IsRegular() {
		files = []string{path}
	} else {
		return nil, fmt.Errorf("advisory: %s is not a regular file or directory", path)
	}
	sort.Strings(files)
	var advisories []Advisory
	for _, file := range files {
		record, err := readOne(file)
		if err != nil {
			return nil, err
		}
		advisories = append(advisories, record)
	}
	sort.SliceStable(advisories, func(i, j int) bool { return advisories[i].ID < advisories[j].ID })
	return advisories, nil
}

func readOne(path string) (Advisory, error) {
	file, err := os.Open(path)
	if err != nil {
		return Advisory{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxFileBytes+1))
	if err != nil {
		return Advisory{}, err
	}
	if len(data) > MaxFileBytes {
		return Advisory{}, fmt.Errorf("advisory: %s exceeds %d bytes", path, MaxFileBytes)
	}
	var record Advisory
	if err := json.Unmarshal(data, &record); err != nil {
		return Advisory{}, fmt.Errorf("advisory: %s: %w", path, err)
	}
	return record, nil
}

// Has reports whether id is the advisory id or one of its aliases (case-insensitive).
func (advisory Advisory) Has(id string) bool {
	if strings.EqualFold(advisory.ID, id) {
		return true
	}
	for _, alias := range advisory.Aliases {
		if strings.EqualFold(alias, id) {
			return true
		}
	}
	return false
}

type Match struct {
	Affected bool     `json:"affected"`
	Range    string   `json:"range"`
	Fixed    []string `json:"fixed"`
}

type interval struct{ introduced, end, closer string }

func (iv interval) text() string {
	switch iv.closer {
	case "fixed":
		return "[" + iv.introduced + "," + iv.end + ")"
	case "last_affected":
		return "[" + iv.introduced + "," + iv.end + "]"
	}
	return "[" + iv.introduced + ",)"
}

func intervals(events []Event) []interval {
	sorted := append([]Event{}, events...)
	key := func(event Event) string {
		switch {
		case event.Introduced != "":
			return event.Introduced
		case event.Fixed != "":
			return event.Fixed
		case event.LastAffected != "":
			return event.LastAffected
		}
		return event.Limit
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := key(sorted[i]), key(sorted[j])
		if sorted[i].Introduced == "0" {
			a = "0"
		}
		if sorted[j].Introduced == "0" {
			b = "0"
		}
		return CompareVersions(a, b) < 0
	})
	var result []interval
	var open *interval
	for _, event := range sorted {
		switch {
		case event.Introduced != "":
			if open == nil {
				open = &interval{introduced: event.Introduced}
			}
		case event.Fixed != "" && open != nil:
			open.end, open.closer = event.Fixed, "fixed"
			result, open = append(result, *open), nil
		case event.LastAffected != "" && open != nil:
			open.end, open.closer = event.LastAffected, "last_affected"
			result, open = append(result, *open), nil
		}
	}
	if open != nil {
		result = append(result, *open)
	}
	return result
}

func (iv interval) contains(version string) bool {
	if CompareVersions(version, iv.introduced) < 0 {
		return false
	}
	switch iv.closer {
	case "fixed":
		return CompareVersions(version, iv.end) < 0
	case "last_affected":
		return CompareVersions(version, iv.end) <= 0
	}
	return true
}

// Evaluate judges one coordinate and version against one advisory. Fixed lists every fixed
// version the advisory names for that package, in Maven version order.
func Evaluate(advisory Advisory, group, artifact, version string) Match {
	name := group + ":" + artifact
	match := Match{Fixed: []string{}}
	seen := map[string]bool{}
	for _, affected := range advisory.Affected {
		if !strings.EqualFold(affected.Package.Ecosystem, "Maven") || affected.Package.Name != name {
			continue
		}
		for _, rng := range affected.Ranges {
			if rng.Type != "ECOSYSTEM" && rng.Type != "SEMVER" {
				continue
			}
			for _, event := range rng.Events {
				if event.Fixed != "" && !seen[event.Fixed] {
					seen[event.Fixed] = true
					match.Fixed = append(match.Fixed, event.Fixed)
				}
			}
			for _, iv := range intervals(rng.Events) {
				if !match.Affected && version != "" && iv.contains(version) {
					match.Affected, match.Range = true, iv.text()
				}
			}
		}
		for _, listed := range affected.Versions {
			if !match.Affected && version != "" && CompareVersions(listed, version) == 0 {
				match.Affected, match.Range = true, "listed: "+listed
			}
		}
	}
	sort.SliceStable(match.Fixed, func(i, j int) bool { return CompareVersions(match.Fixed[i], match.Fixed[j]) < 0 })
	return match
}

type Finding struct {
	AdvisoryID    string     `json:"advisory"`
	Entry         deps.Entry `json:"entry"`
	Version       string     `json:"version"`
	VersionSource string     `json:"version_source"` // resolved | requested | unknown
	Match         Match      `json:"match"`
}

// MatchInventory judges every entry of the inventory against the advisories that carry id
// (as id or alias). A declared entry is judged by its requested version and says so; an entry
// with no usable version is reported as unknown, never as unaffected.
func MatchInventory(advisories []Advisory, id string, entries []deps.Entry) []Finding {
	findings := []Finding{}
	for _, record := range advisories {
		if !record.Has(id) {
			continue
		}
		packages := map[string]bool{}
		for _, affected := range record.Affected {
			if strings.EqualFold(affected.Package.Ecosystem, "Maven") {
				packages[affected.Package.Name] = true
			}
		}
		for _, entry := range entries {
			if !packages[entry.Group+":"+entry.Artifact] {
				continue
			}
			finding := Finding{AdvisoryID: record.ID, Entry: entry, VersionSource: "unknown"}
			switch {
			case entry.Resolved != "" && !strings.Contains(entry.Resolved, ","):
				finding.Version, finding.VersionSource = entry.Resolved, "resolved"
			case entry.Requested != "" && !strings.ContainsAny(entry.Requested, ",${"):
				finding.Version, finding.VersionSource = entry.Requested, "requested"
			}
			finding.Match = Evaluate(record, entry.Group, entry.Artifact, finding.Version)
			findings = append(findings, finding)
		}
	}
	return findings
}
