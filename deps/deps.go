// Package deps reads dependency facts from build-tool output and build files.
// It never runs Gradle or Maven: build scripts execute code, so the inputs are
// text that a pipeline step produced (or the build files themselves, read as
// text). Static reads are labelled "declared" and never carry a resolved version.
package deps

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Kind string

const (
	KindGradleTree     Kind = "gradle-tree"
	KindGradleInsight  Kind = "gradle-insight"
	KindGradleLockfile Kind = "gradle-lockfile"
	KindMavenTree      Kind = "maven-tree"
	KindStaticBuild    Kind = "static-build"

	KindUVLock       Kind = "uv-lock"
	KindPoetryLock   Kind = "poetry-lock"
	KindPDMLock      Kind = "pdm-lock"
	KindPylock       Kind = "pylock"
	KindPipfileLock  Kind = "pipfile-lock"
	KindRequirements Kind = "requirements"
	KindPyproject    Kind = "pyproject"
	KindSetupCfg     Kind = "setup-cfg"
	KindPipfile      Kind = "pipfile"
)

// Kinds lists the accepted input kinds in a stable order.
func Kinds() []Kind {
	return []Kind{KindGradleInsight, KindGradleLockfile, KindGradleTree, KindMavenTree, KindPDMLock, KindPipfile, KindPipfileLock,
		KindPoetryLock, KindPylock, KindPyproject, KindRequirements, KindSetupCfg, KindStaticBuild, KindUVLock}
}

type Evidence string

const (
	Resolved Evidence = "resolved"
	Locked   Evidence = "locked"
	Declared Evidence = "declared"
	// Inferred marks a dependency worked out from registry metadata (see Resolve), not read from a lock file.
	Inferred Evidence = "inferred"
)

type Relationship string

const (
	Direct     Relationship = "DIRECT"
	Transitive Relationship = "TRANSITIVE"
	Unknown    Relationship = "UNKNOWN"
)

const (
	// MaxInputBytes bounds one input file.
	MaxInputBytes = 32 << 20
	// MaxEntries bounds the entries one input may produce.
	MaxEntries = 200000
)

type Entry struct {
	// Ecosystem is empty for Maven/Gradle coordinates and "pypi" for Python packages, which have no Group.
	Ecosystem    string       `json:"ecosystem,omitempty"`
	Group        string       `json:"group"`
	Artifact     string       `json:"artifact"`
	Requested    string       `json:"requested_version"`
	Resolved     string       `json:"resolved_version"`
	Scope        string       `json:"scope"`
	Relationship Relationship `json:"relationship"`
	Path         []string     `json:"path"`
	Reason       string       `json:"selection_reason"`
	Source       string       `json:"source"`
	Evidence     Evidence     `json:"evidence"`
}

type Inventory struct {
	Entries  []Entry  `json:"entries"`
	Warnings []string `json:"warnings"`
	// Complete is set for a whole resolved tree (gradle dependencies, mvn dependency:tree) that produced
	// entries; insight, lockfile and static build reads are partial and leave it false.
	Complete bool `json:"-"`
	// Boms are the bills of materials that build files name. Resolve reads the versions they manage.
	Boms []Bom `json:"-"`
}

// Find returns the entries for one group and artifact, in inventory order.
func (inventory Inventory) Find(group, artifact string) []Entry {
	var found []Entry
	for _, entry := range inventory.Entries {
		if entry.Group == group && entry.Artifact == artifact {
			found = append(found, entry)
		}
	}
	return found
}

var (
	mavenLine   = regexp.MustCompile(`(?m)^(\[INFO\] )?[| ]*[+\\]- `)
	insightHint = regexp.MustCompile(`(?m)^\s*(Selection reasons:|variant ")`)
	gradleLine  = regexp.MustCompile(`(?m)^[| ]*[+\\]--- `)
)

// DetectKind chooses a parser from the file name and, for build-tool output, the text.
func DetectKind(name string, data []byte) Kind {
	lower := strings.ToLower(name)
	if i := strings.LastIndexAny(lower, `/\`); i >= 0 {
		lower = lower[i+1:]
	}
	if kind := detectPythonKind(lower); kind != "" {
		return kind
	}
	switch {
	case strings.HasSuffix(lower, ".lockfile"):
		return KindGradleLockfile
	case strings.HasSuffix(lower, ".xml"), strings.HasSuffix(lower, ".gradle"), strings.HasSuffix(lower, ".kts"):
		return KindStaticBuild
	}
	text := string(data)
	switch {
	case insightHint.MatchString(text):
		return KindGradleInsight
	case gradleLine.MatchString(text):
		return KindGradleTree
	case mavenLine.MatchString(text):
		return KindMavenTree
	}
	return KindGradleTree
}

// readBounded reads a regular file of at most MaxInputBytes.
func readBounded(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("deps: %s is not a regular file", path)
	}
	if info.Size() > MaxInputBytes {
		return nil, fmt.Errorf("deps: %s exceeds %d bytes", path, MaxInputBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, MaxInputBytes+1))
}

// ReadFile reads one dependency file (a regular file of at most MaxInputBytes) and
// parses it. An empty kind means: detect. Python lock files and requirements files may
// read their neighbours (pyproject.toml, Pipfile, files named by -r) from the same
// directory tree to learn which packages are direct.
func ReadFile(path string, kind Kind) (Inventory, error) {
	data, err := readBounded(path)
	if err != nil {
		return Inventory{}, err
	}
	if kind == "" {
		kind = DetectKind(path, data)
	}
	inventory, err := parse(kind, path, data, directoryEnv(filepath.Dir(path), filepath.Dir(path)))
	if err != nil || kind != KindStaticBuild {
		return inventory, err
	}
	return readBuildFileContext(inventory, path, data), nil
}

// readBuildFileContext adds what a build file says beyond its dependency lines: the BOMs it names and,
// for a Gradle script, the values of the version variables its dependencies use.
func readBuildFileContext(inventory Inventory, path string, data []byte) Inventory {
	if strings.HasSuffix(strings.ToLower(path), ".xml") {
		inventory.Boms = parsePomBoms(data, path)
		return Merge(inventory)
	}
	boms := detectGradleBoms(string(data), path)
	entries, boms, warnings := substituteGradleEntries(path, inventory.Entries, boms)
	inventory.Entries, inventory.Boms = entries, boms
	inventory.Warnings = append(inventory.Warnings, warnings...)
	return Merge(inventory)
}

// Parse parses one input. source is recorded on every entry. Python inputs are read
// without their neighbouring files: see ReadFile.
func Parse(kind Kind, source string, data []byte) (Inventory, error) {
	return parse(kind, source, data, pyEnv{})
}

func parse(kind Kind, source string, data []byte, env pyEnv) (Inventory, error) {
	if len(data) > MaxInputBytes {
		return Inventory{}, fmt.Errorf("deps: input %s exceeds %d bytes", source, MaxInputBytes)
	}
	var parsed []Entry
	var warnings []string
	var err error
	switch kind {
	case KindGradleTree:
		parsed, warnings, err = parseGradleTree(string(data))
	case KindGradleInsight:
		parsed, warnings, err = parseGradleInsight(string(data))
	case KindGradleLockfile:
		parsed, warnings, err = parseLockfile(string(data))
	case KindMavenTree:
		parsed, warnings, err = parseMavenTree(string(data))
	case KindStaticBuild:
		parsed, warnings, err = parseStatic(source, data)
	case KindUVLock, KindPoetryLock, KindPDMLock, KindPylock, KindPipfileLock, KindRequirements, KindPyproject, KindSetupCfg, KindPipfile:
		parsed, warnings, err = parsePython(kind, source, data, env)
	default:
		return Inventory{}, fmt.Errorf("deps: unknown input kind %q", kind)
	}
	if err != nil {
		return Inventory{}, fmt.Errorf("deps: %s: %w", source, err)
	}
	for index := range parsed {
		parsed[index].Source = source
	}
	for index := range warnings {
		warnings[index] = source + ": " + warnings[index]
	}
	inventory := Merge(Inventory{Entries: parsed, Warnings: warnings})
	inventory.Complete = (kind == KindGradleTree || kind == KindMavenTree) && len(inventory.Entries) > 0
	return inventory, nil
}

func joinSorted(values map[string]bool, separator string) string {
	list := make([]string, 0, len(values))
	for value := range values {
		if value != "" {
			list = append(list, value)
		}
	}
	sort.Strings(list)
	return strings.Join(list, separator)
}

func rank(relationship Relationship) int {
	switch relationship {
	case Direct:
		return 0
	case Transitive:
		return 1
	}
	return 2
}

// Merge combines inventories: entries with the same coordinate, resolved version and
// evidence become one entry (shortest path, strongest relationship, every source,
// scope, requested version and reason listed). The result is sorted.
func Merge(parts ...Inventory) Inventory {
	type group struct {
		entries                      []Entry
		requested, scope, reason, in map[string]bool
	}
	groups := map[string]*group{}
	var keys []string
	var warnings []string
	var boms []Bom
	seenBom := map[Bom]bool{}
	seenWarning := map[string]bool{}
	for _, part := range parts {
		for _, bom := range part.Boms {
			if !seenBom[bom] {
				seenBom[bom] = true
				boms = append(boms, bom)
			}
		}
		for _, warning := range part.Warnings {
			if !seenWarning[warning] {
				seenWarning[warning] = true
				warnings = append(warnings, warning)
			}
		}
		for _, entry := range part.Entries {
			key := strings.Join([]string{entry.Ecosystem, entry.Group, entry.Artifact, entry.Resolved, string(entry.Evidence)}, "\x00")
			if entry.Evidence == Declared {
				key += "\x00" + entry.Requested
			}
			current := groups[key]
			if current == nil {
				current = &group{requested: map[string]bool{}, scope: map[string]bool{}, reason: map[string]bool{}, in: map[string]bool{}}
				groups[key] = current
				keys = append(keys, key)
			}
			current.entries = append(current.entries, entry)
			current.requested[entry.Requested] = true
			current.scope[entry.Scope] = true
			current.reason[entry.Reason] = true
			for _, source := range strings.Split(entry.Source, ",") {
				current.in[source] = true
			}
		}
	}
	sort.Strings(warnings)
	var merged []Entry
	for _, key := range keys {
		current := groups[key]
		best := current.entries[0]
		for _, entry := range current.entries[1:] {
			a, b := rank(entry.Relationship), rank(best.Relationship)
			if a < b || (a == b && (len(entry.Path) < len(best.Path) || (len(entry.Path) == len(best.Path) && strings.Join(entry.Path, ">") < strings.Join(best.Path, ">")))) {
				best = entry
			}
		}
		best.Requested = joinSorted(current.requested, ",")
		best.Scope = joinSorted(current.scope, ",")
		best.Reason = joinSorted(current.reason, "; ")
		best.Source = joinSorted(current.in, ",")
		if best.Path == nil {
			best.Path = []string{}
		}
		merged = append(merged, best)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		a, b := merged[i], merged[j]
		for _, pair := range [][2]string{{a.Ecosystem, b.Ecosystem}, {a.Group, b.Group}, {a.Artifact, b.Artifact}, {a.Resolved, b.Resolved}, {a.Requested, b.Requested}, {string(a.Evidence), string(b.Evidence)}, {a.Scope, b.Scope}, {a.Source, b.Source}} {
			if pair[0] != pair[1] {
				return pair[0] < pair[1]
			}
		}
		return false
	})
	if merged == nil {
		merged = []Entry{}
	}
	if warnings == nil {
		warnings = []string{}
	}
	sort.SliceStable(boms, func(i, j int) bool {
		if boms[i].Source != boms[j].Source {
			return boms[i].Source < boms[j].Source
		}
		return boms[i].Coordinate() < boms[j].Coordinate()
	})
	return Inventory{Entries: merged, Warnings: warnings, Boms: boms}
}

func splitLines(text string) []string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, "\r")
	}
	return lines
}

func checkEntryCount(entries []Entry) error {
	if len(entries) > MaxEntries {
		return fmt.Errorf("more than %d entries", MaxEntries)
	}
	return nil
}
