package deps

import (
	"encoding/xml"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Bom is a bill of materials: a POM whose dependencyManagement section fixes the versions of the
// artifacts a build declares without one. It is only a reference to the POM; Resolve reads the managed
// versions from deps.dev.
type Bom struct {
	Group    string
	Artifact string
	Version  string
	// Source is the build file that names the BOM; it scopes the BOM to that file's directory tree.
	// A BOM with no Source applies to the whole inventory (a BOM given on the command line).
	Source string
	Reason string
}

// Coordinate is group:artifact:version.
func (bom Bom) Coordinate() string {
	return bom.Group + ":" + bom.Artifact + ":" + bom.Version
}

// ParseBom reads a group:artifact:version coordinate, as given to --resolve-bom.
func ParseBom(text string) (Bom, error) {
	trimmed := strings.TrimSpace(text)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" || strings.ContainsAny(trimmed, " \t$") {
		return Bom{}, fmt.Errorf("%q is not group:artifact:version", text)
	}
	return Bom{Group: parts[0], Artifact: parts[1], Version: parts[2], Reason: "given with --resolve-bom"}, nil
}

const springBootBom = "spring-boot-dependencies"

var (
	springBootPluginID = regexp.MustCompile(`id\s*\(?\s*['"]org\.springframework\.boot['"]\s*\)?\s*version\s*\(?\s*['"]([^'"\s]+)['"]`)
	springBootClasspth = regexp.MustCompile(`org\.springframework\.boot:spring-boot-gradle-plugin:([^'"\s)]+)`)
	gradlePlatform     = regexp.MustCompile(`\b(enforcedPlatform|platform)\s*\(\s*['"]([^'":\s]+):([^'":\s]+):([^'"\s]+)['"]`)
	gradleMavenBom     = regexp.MustCompile(`\bmavenBom\s*\(?\s*['"]([^'":\s]+):([^'":\s]+):([^'"\s]+)['"]`)
)

// detectGradleBoms finds the BOMs a build script names: the Spring Boot plugin (which manages the
// versions of spring-boot-dependencies), platform()/enforcedPlatform() and the mavenBom imports of the
// dependency-management plugin. Version variables are substituted later with the other versions.
func detectGradleBoms(text, source string) []Bom {
	var boms []Bom
	add := func(group, artifact, version, reason string) {
		boms = append(boms, Bom{Group: group, Artifact: artifact, Version: version, Source: source, Reason: reason})
	}
	for _, match := range springBootPluginID.FindAllStringSubmatch(text, -1) {
		add("org.springframework.boot", springBootBom, match[1], "Spring Boot plugin version")
	}
	for _, match := range springBootClasspth.FindAllStringSubmatch(text, -1) {
		add("org.springframework.boot", springBootBom, match[1], "Spring Boot Gradle plugin version")
	}
	for _, match := range gradlePlatform.FindAllStringSubmatch(text, -1) {
		add(match[2], match[3], match[4], match[1]+"()")
	}
	for _, match := range gradleMavenBom.FindAllStringSubmatch(text, -1) {
		add(match[1], match[2], match[3], "mavenBom import")
	}
	return boms
}

// parsePomBoms finds the BOMs a pom.xml names: the Spring Boot starter parent and the imports
// (scope import, type pom) of dependencyManagement.
func parsePomBoms(data []byte, source string) []Bom {
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	decoder.Strict = false
	type coordinate struct{ group, artifact, version, scope, kind string }
	var elements []string
	var current *coordinate
	properties := map[string]string{}
	var parent *coordinate
	var imports []coordinate
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch element := token.(type) {
		case xml.StartElement:
			elements = append(elements, element.Name.Local)
			switch strings.Join(elements, "/") {
			case "project/parent":
				parent = &coordinate{}
				current = parent
			case "project/dependencyManagement/dependencies/dependency":
				current = &coordinate{}
			}
		case xml.EndElement:
			if strings.Join(elements, "/") == "project/dependencyManagement/dependencies/dependency" && current != nil {
				imports = append(imports, *current)
			}
			if joined := strings.Join(elements, "/"); joined == "project/parent" || joined == "project/dependencyManagement/dependencies/dependency" {
				current = nil
			}
			elements = elements[:len(elements)-1]
		case xml.CharData:
			value := strings.TrimSpace(string(element))
			if value == "" || len(elements) == 0 {
				continue
			}
			if len(elements) == 3 && elements[0] == "project" && elements[1] == "properties" {
				properties[elements[2]] = value
			}
			depth := 5
			if current == parent {
				depth = 3
			}
			if current == nil || len(elements) != depth {
				continue
			}
			switch elements[len(elements)-1] {
			case "groupId":
				current.group = value
			case "artifactId":
				current.artifact = value
			case "version":
				current.version = value
			case "scope":
				current.scope = value
			case "type":
				current.kind = value
			}
		}
	}
	resolve := func(version string) string {
		if strings.HasPrefix(version, "${") && strings.HasSuffix(version, "}") {
			if value, ok := properties[version[2:len(version)-1]]; ok {
				return value
			}
		}
		return version
	}
	var boms []Bom
	if parent != nil && parent.group == "org.springframework.boot" && parent.artifact == "spring-boot-starter-parent" && parent.version != "" {
		boms = append(boms, Bom{Group: parent.group, Artifact: springBootBom, Version: resolve(parent.version), Source: source,
			Reason: "spring-boot-starter-parent"})
	}
	for _, item := range imports {
		if item.scope == "import" && (item.kind == "" || item.kind == "pom") && item.version != "" {
			boms = append(boms, Bom{Group: item.group, Artifact: item.artifact, Version: resolve(item.version), Source: source,
				Reason: "dependencyManagement import"})
		}
	}
	return boms
}

// sourceDirectory is the directory of a build file as recorded in Entry.Source and Bom.Source.
func sourceDirectory(source string) string {
	return path.Dir(filepath.ToSlash(source))
}

// within reports whether the directory is the base or below it. The base "." is the root of a
// repository read with Discover and holds everything.
func within(directory, base string) bool {
	return base == "." || directory == base || strings.HasPrefix(directory, strings.TrimSuffix(base, "/")+"/")
}

// applicableBoms lists the BOMs that apply to an entry read from the given sources (comma separated), in
// the order they are consulted: BOMs given on the command line, then the BOMs of the deepest build file,
// so that a module's own BOM beats the one of the root project.
func applicableBoms(user, found []Bom, sources string) []Bom {
	var directories []string
	for _, source := range strings.Split(sources, ",") {
		directories = append(directories, sourceDirectory(source))
	}
	var scoped []Bom
	for _, bom := range found {
		if bom.Source == "" {
			scoped = append(scoped, bom)
			continue
		}
		base := sourceDirectory(bom.Source)
		for _, directory := range directories {
			if within(directory, base) {
				scoped = append(scoped, bom)
				break
			}
		}
	}
	slices.SortStableFunc(scoped, func(left, right Bom) int {
		if depth := directoryDepth(right.Source) - directoryDepth(left.Source); depth != 0 {
			return depth
		}
		if order := strings.Compare(left.Coordinate(), right.Coordinate()); order != 0 {
			return order
		}
		return strings.Compare(left.Source, right.Source)
	})
	var ordered []Bom
	seen := map[string]bool{}
	for _, bom := range append(slices.Clone(user), scoped...) {
		if !seen[bom.Coordinate()] {
			seen[bom.Coordinate()] = true
			ordered = append(ordered, bom)
		}
	}
	return ordered
}

func directoryDepth(source string) int {
	directory := sourceDirectory(source)
	if directory == "." || directory == "" {
		return 0
	}
	return strings.Count(directory, "/") + 1
}
