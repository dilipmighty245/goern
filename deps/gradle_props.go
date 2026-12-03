package deps

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	// gradleAssign matches the plain string assignments build scripts use for versions:
	// ext { name = '1.0' }, ext.name = "1.0", def name = '1.0', val name = "1.0", set("name", "1.0"),
	// extra["name"] = "1.0" and extra.set("name", "1.0").
	gradleAssign = regexp.MustCompile(`(?m)(?:^|[\s;{(])(?:(?:ext|extra|project\.ext|rootProject\.ext)\.|(?:def|val|var|String)\s+)?([A-Za-z_][\w.]*)\s*=\s*(?:'([^'\n]*)'|"([^"\n]*)")\s*$`)
	gradleSet    = regexp.MustCompile(`(?m)\b(?:ext|extra)(?:\.set)?\s*[\[(]\s*['"]([\w.]+)['"]\s*[\])]?\s*(?:=|,)\s*(?:'([^'\n]*)'|"([^"\n]*)")`)
	gradleRef    = regexp.MustCompile(`\$\{([^}]*)\}|\$([A-Za-z_][\w]*(?:\.[A-Za-z_]\w*)*)`)
	gradleRefPfx = []string{"rootProject.ext.", "project.ext.", "rootProject.extra.", "project.extra.", "rootProject.", "project.", "ext.", "extra."}
)

// gradleVariables reads the version variables a Gradle build file can see without running Gradle:
// gradle.properties and the plain string assignments of the build scripts, from the file's directory up
// to the root project (the first directory that holds settings.gradle(.kts)). A variable defined nearer
// to the file wins, and a build script wins over gradle.properties in the same directory, as in Gradle.
// Only text is read; nothing is evaluated.
func gradleVariables(buildFile string) map[string]string {
	directory := filepath.Dir(buildFile)
	var chain []string
	for current := directory; ; current = filepath.Dir(current) {
		chain = append(chain, current)
		if fileExists(filepath.Join(current, "settings.gradle")) || fileExists(filepath.Join(current, "settings.gradle.kts")) {
			break
		}
		if parent := filepath.Dir(current); parent == current {
			chain = []string{directory}
			break
		}
	}
	variables := map[string]string{}
	for index := len(chain) - 1; index >= 0; index-- {
		current := chain[index]
		if data, err := readBounded(filepath.Join(current, "gradle.properties")); err == nil {
			for name, value := range parseJavaProperties(string(data)) {
				variables[name] = value
			}
		}
		for _, name := range []string{"build.gradle", "build.gradle.kts"} {
			path := filepath.Join(current, name)
			if data, err := readBounded(path); err == nil {
				for key, value := range parseGradleAssignments(string(data)) {
					variables[key] = value
				}
			}
		}
	}
	return variables
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// parseJavaProperties reads a .properties file: "key=value", "key:value" or "key value", with # and !
// comments.
func parseJavaProperties(text string) map[string]string {
	properties := map[string]string{}
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		end := strings.IndexAny(line, "=: \t")
		if end <= 0 {
			continue
		}
		key := line[:end]
		value := strings.TrimLeft(line[end:], " \t")
		if value != "" && (value[0] == '=' || value[0] == ':') {
			value = strings.TrimLeft(value[1:], " \t")
		}
		properties[key] = strings.TrimSpace(value)
	}
	return properties
}

func parseGradleAssignments(text string) map[string]string {
	assigned := map[string]string{}
	for _, match := range gradleAssign.FindAllStringSubmatch(text, -1) {
		assigned[match[1]] = firstNonEmpty(match[2], match[3])
	}
	for _, match := range gradleSet.FindAllStringSubmatch(text, -1) {
		assigned[match[1]] = firstNonEmpty(match[2], match[3])
	}
	return assigned
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// substituteGradle replaces ${name} and $name with the value of the variable, repeatedly (a variable
// may refer to another, up to a fixed depth). It returns the text and the names it could not resolve.
func substituteGradle(text string, variables map[string]string) (string, []string) {
	missing := map[string]bool{}
	for round := 0; round < 5 && strings.Contains(text, "$"); round++ {
		changed := false
		text = gradleRef.ReplaceAllStringFunc(text, func(reference string) string {
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(reference, "${"), "}"))
			if !strings.HasPrefix(reference, "${") {
				name = reference[1:]
			}
			value, ok := lookupGradle(name, variables)
			if !ok {
				return reference
			}
			changed = true
			return value
		})
		if !changed {
			break
		}
	}
	for _, match := range gradleRef.FindAllStringSubmatch(text, -1) {
		missing[strings.TrimSpace(firstNonEmpty(match[1], match[2]))] = true
	}
	var names []string
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	return text, names
}

func lookupGradle(name string, variables map[string]string) (string, bool) {
	if value, ok := variables[name]; ok {
		return value, true
	}
	for _, prefix := range gradleRefPfx {
		if strings.HasPrefix(name, prefix) {
			if value, ok := variables[strings.TrimPrefix(name, prefix)]; ok {
				return value, true
			}
		}
	}
	return "", false
}

// substituteGradleEntries resolves the variables in the requested versions of the entries read from a
// build script, and in the BOMs found there. Names that stay undefined are reported once.
func substituteGradleEntries(source string, entries []Entry, boms []Bom) ([]Entry, []Bom, []string) {
	variables := gradleVariables(source)
	unresolved := map[string]bool{}
	for index := range entries {
		var missing []string
		entries[index].Requested, missing = substituteGradle(entries[index].Requested, variables)
		for _, name := range missing {
			unresolved[name] = true
		}
	}
	for index := range boms {
		var missing []string
		boms[index].Version, missing = substituteGradle(boms[index].Version, variables)
		for _, name := range missing {
			unresolved[name] = true
		}
	}
	var warnings []string
	if len(unresolved) > 0 {
		warnings = append(warnings, source+": version variable(s) not defined in gradle.properties or a plain assignment, so these versions are unknown: "+
			joinSorted(unresolved, ", "))
	}
	return entries, boms, warnings
}
