package deps

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

var (
	managedFrom = regexp.MustCompile(`\(version managed from ([^)]+)\)`)
	mavenMarker = regexp.MustCompile(`^((?:\|  |   )*)[+\\]- (.*)$`)
)

func parseMavenTree(text string) ([]Entry, []string, error) {
	var entries []Entry
	var stack []string
	root := ""
	for _, line := range splitLines(text) {
		line = strings.TrimPrefix(line, "[INFO] ")
		if match := mavenMarker.FindStringSubmatch(line); match != nil && root != "" {
			depth := len(match[1]) / 3
			rest := strings.TrimSpace(match[2])
			if strings.HasPrefix(rest, "(") || depth > len(stack) {
				continue
			}
			requested := ""
			if managed := managedFrom.FindStringSubmatch(rest); managed != nil {
				requested = strings.TrimSpace(managed[1])
			}
			if i := strings.Index(rest, " "); i >= 0 {
				rest = rest[:i]
			}
			parts := strings.Split(rest, ":")
			if len(parts) < 5 {
				continue
			}
			version, scope := parts[len(parts)-2], parts[len(parts)-1]
			if requested == "" {
				requested = version
			}
			stack = append(stack[:depth], parts[0]+":"+parts[1])
			relationship := Transitive
			if depth == 0 {
				relationship = Direct
			}
			entry := Entry{Group: parts[0], Artifact: parts[1], Requested: requested, Resolved: version, Scope: scope, Evidence: Resolved,
				Relationship: relationship, Path: append([]string{root}, stack[:depth]...)}
			if requested != version {
				entry.Reason = "version managed from " + requested
			}
			entries = append(entries, entry)
			if err := checkEntryCount(entries); err != nil {
				return nil, nil, err
			}
			continue
		}
		if root == "" && !strings.HasPrefix(line, "[") && strings.Count(line, ":") >= 3 && !strings.ContainsAny(line, " ") {
			parts := strings.Split(line, ":")
			root = parts[0] + ":" + parts[1]
		}
	}
	return entries, nil, nil
}

var (
	gradleString = regexp.MustCompile(`(?m)\b(implementation|api|compileOnly|runtimeOnly|compile|runtime|annotationProcessor|kapt|testCompile|testRuntime|\w+Implementation|\w+Api|\w+RuntimeOnly|\w+CompileOnly|\w+AnnotationProcessor)\s*\(?\s*(?:platform\()?\s*['"]([^'":\s]+):([^'":\s]+)(?::([^'"\s]+))?['"]`)
	gradleMap    = regexp.MustCompile(`(?m)\b(\w+)\s*\(?\s*group\s*[:=]\s*['"]([^'"]+)['"]\s*,\s*name\s*[:=]\s*['"]([^'"]+)['"](?:\s*,\s*version\s*[:=]\s*['"]([^'"]+)['"])?`)
	gradleForce  = regexp.MustCompile(`(?m)\bforce\s*\(?\s*['"]([^'":\s]+):([^'":\s]+):([^'"\s]+)['"]`)
	gradleRules  = regexp.MustCompile(`resolutionStrategy|eachDependency|dependencySubstitution|\bconstraints\s*\{|\bforce\b|strictly|enforcedPlatform`)
)

func parseStatic(source string, data []byte) ([]Entry, []string, error) {
	if strings.HasSuffix(strings.ToLower(source), ".xml") {
		return parsePom(data)
	}
	text := string(data)
	var entries []Entry
	for _, match := range gradleString.FindAllStringSubmatch(text, -1) {
		entries = append(entries, declared(match[2], match[3], match[4], match[1], Direct, ""))
	}
	for _, match := range gradleMap.FindAllStringSubmatch(text, -1) {
		if match[1] == "force" {
			continue
		}
		entries = append(entries, declared(match[2], match[3], match[4], match[1], Direct, ""))
	}
	for _, match := range gradleForce.FindAllStringSubmatch(text, -1) {
		entries = append(entries, declared(match[1], match[2], match[3], "resolutionStrategy", Unknown, "force declared in resolutionStrategy; the version is forced, whatever other paths request"))
	}
	if err := checkEntryCount(entries); err != nil {
		return nil, nil, err
	}
	var warnings []string
	if gradleRules.MatchString(text) {
		warnings = append(warnings, "build file overrides or constrains versions (resolutionStrategy/force/constraints); the resolved version is unknown from the static read: supply gradle dependencies output")
	}
	return entries, warnings, nil
}

func declared(group, artifact, version, scope string, relationship Relationship, reason string) Entry {
	return Entry{Group: group, Artifact: artifact, Requested: version, Scope: scope, Relationship: relationship, Path: []string{}, Evidence: Declared, Reason: reason}
}

type pomDependency struct{ group, artifact, version, scope, kind string }

func parsePom(data []byte) ([]Entry, []string, error) {
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	decoder.Strict = false
	var path []string
	properties := map[string]string{}
	var found []pomDependency
	var current *pomDependency
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("pom.xml: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			path = append(path, element.Name.Local)
			joined := strings.Join(path, "/")
			switch joined {
			case "project/dependencies/dependency":
				current = &pomDependency{kind: "direct", scope: "compile"}
			case "project/dependencyManagement/dependencies/dependency":
				current = &pomDependency{kind: "managed", scope: "dependencyManagement"}
			}
		case xml.EndElement:
			joined := strings.Join(path, "/")
			if current != nil && (joined == "project/dependencies/dependency" || joined == "project/dependencyManagement/dependencies/dependency") {
				found = append(found, *current)
				current = nil
			}
			path = path[:len(path)-1]
		case xml.CharData:
			value := strings.TrimSpace(string(element))
			if value == "" {
				continue
			}
			joined := strings.Join(path, "/")
			if strings.HasPrefix(joined, "project/properties/") && len(path) == 3 {
				properties[path[2]] = value
			}
			if current != nil && len(path) > 0 {
				prefix := "project/dependencies/dependency/"
				if current.kind == "managed" {
					prefix = "project/dependencyManagement/dependencies/dependency/"
				}
				switch strings.TrimPrefix(joined, prefix) {
				case "groupId":
					current.group = value
				case "artifactId":
					current.artifact = value
				case "version":
					current.version = value
				case "scope":
					if current.kind == "direct" {
						current.scope = value
					}
				}
			}
		}
	}
	var entries []Entry
	for _, item := range found {
		version := item.version
		if strings.HasPrefix(version, "${") && strings.HasSuffix(version, "}") {
			if value, ok := properties[version[2:len(version)-1]]; ok {
				version = value
			}
		}
		relationship := Direct
		reason := ""
		if item.kind == "managed" {
			relationship = Unknown
			reason = "dependencyManagement entry: pins the version only if the dependency is used"
		}
		entries = append(entries, declared(item.group, item.artifact, version, item.scope, relationship, reason))
	}
	if err := checkEntryCount(entries); err != nil {
		return nil, nil, err
	}
	return entries, nil, nil
}
