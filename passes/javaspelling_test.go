package passes

import (
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// scanClasses is the lookup the linker used before it kept an index: every class whose full
// name, read with "$" as ".", is the name or ends in "."+name, or whose full name ends in "$"+name.
func scanClasses(classes []string, name string) []string {
	var found []string
	for _, class := range classes {
		dotted := strings.ReplaceAll(class, "$", ".")
		if dotted == name || strings.HasSuffix(dotted, "."+name) || strings.HasSuffix(class, "$"+name) {
			found = append(found, class)
		}
	}
	return found
}

func linkerOf(classes []string) *javaLinker {
	known := make(map[string]bool)
	for _, class := range classes {
		known[class] = true
	}
	return &javaLinker{classes: &cppLinker{classes: classes}, known: known, spelled: spellings(classes)}
}

func scanResolveClass(classes []string, name string) string {
	found := ""
	for _, class := range scanClasses(classes, name) {
		if found != "" && found != class {
			return ""
		}
		found = class
	}
	return found
}

func TestJavaSpellingIndexMatchesScan(tester *testing.T) {
	classes := []string{
		"a.b.Outer", "a.b.Outer$Inner", "a.b.Outer$Inner$Deep", "c.Outer", "c.Outer$Inner", "c.Util",
		"Top", "Top$Nested", "d.e.f.Util", "x$y.Z", "a.b.Dup", "a.c.Dup", "a.b.Dup$Dup",
	}
	names := map[string]bool{"": true, "Missing": true, "a": true, "b.Outer": true, "Dup$Dup": true, "Inner$Deep": true}
	for _, class := range classes {
		for _, text := range []string{class, strings.ReplaceAll(class, "$", ".")} {
			names[text] = true
			for i := range text {
				if text[i] == '.' || text[i] == '$' {
					names[text[i+1:]] = true
				}
			}
			names[text[:len(text)/2]] = true
		}
	}
	var ordered []string
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	linker := linkerOf(classes)
	for _, name := range ordered {
		want := scanClasses(classes, name)
		if name != "" && linker.known[name] {
			want = []string{name}
		}
		if name == "" {
			want = nil
		}
		got := linker.resolveAll(name)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			tester.Errorf("resolveAll(%q) = %v, scan finds %v", name, got, want)
		}
		wantOne := scanResolveClass(classes, name)
		if name == "" {
			wantOne = ""
		} else if linker.known[name] {
			wantOne = name
		}
		if one := linker.resolveClass(name); one != wantOne {
			tester.Errorf("resolveClass(%q) = %q, scan finds %q", name, one, wantOne)
		}
	}
}

func TestJavaSpellingIndexMatchesScanOnRandomNames(tester *testing.T) {
	random := rand.New(rand.NewSource(7))
	parts := []string{"a", "b", "C", "D", "Inner", "x"}
	build := func() string {
		var text strings.Builder
		for i, count := 0, 1+random.Intn(4); i < count; i++ {
			if i > 0 {
				text.WriteString([]string{".", ".", "$"}[random.Intn(3)])
			}
			text.WriteString(parts[random.Intn(len(parts))])
		}
		return text.String()
	}
	seen := make(map[string]bool)
	var classes []string
	for len(classes) < 40 {
		if class := build(); !seen[class] {
			seen[class] = true
			classes = append(classes, class)
		}
	}
	linker := linkerOf(classes)
	for i := 0; i < 5000; i++ {
		name := build()
		if linker.known[name] {
			continue
		}
		if got, want := strings.Join(linker.resolveAll(name), ","), strings.Join(scanClasses(classes, name), ","); got != want {
			tester.Fatalf("resolveAll(%q) = %q, scan finds %q", name, got, want)
		}
		if got, want := linker.resolveClass(name), scanResolveClass(classes, name); got != want {
			tester.Fatalf("resolveClass(%q) = %q, scan finds %q", name, got, want)
		}
	}
}
