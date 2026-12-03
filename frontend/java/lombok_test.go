//go:build cgo

package java

import (
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func callFullNames(store *graph.Graph, first, end schema.NodeID, name string) []string {
	var found []string
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			found = append(found, store.String(id, schema.MethodFullName))
		}
	}
	return found
}

func TestLombokLoggerFieldsResolveLikeDeclaredFields(tester *testing.T) {
	declared := parse(tester, `package p;
import org.slf4j.Logger;
class D { private static final Logger log = null; void f() { log.info("x"); } }
`)
	first, end := declared.NodeRange(schema.Call)
	want := callFullNames(declared, first, end, "info")
	if len(want) != 1 || want[0] != "org.slf4j.Logger.info:<unresolvedSignature>(1)" {
		tester.Fatalf("declared field baseline %v", want)
	}
	cases := []struct{ annotation, call, want string }{
		{"@Slf4j", `log.info("x")`, "org.slf4j.Logger.info:<unresolvedSignature>(1)"},
		{"@lombok.extern.slf4j.Slf4j", `log.error("x")`, "org.slf4j.Logger.error:<unresolvedSignature>(1)"},
		{"@Slf4j(topic = \"t\")", `log.warn("x")`, "org.slf4j.Logger.warn:<unresolvedSignature>(1)"},
		{"@XSlf4j", `log.entry()`, ""},
		{"@Log4j2", `log.fatal("x")`, "org.apache.logging.log4j.Logger.fatal:<unresolvedSignature>(1)"},
		{"@Log4j", `log.debug("x")`, "org.apache.log4j.Logger.debug:<unresolvedSignature>(1)"},
		{"@CommonsLog", `log.trace("x")`, "org.apache.commons.logging.Log.trace:<unresolvedSignature>(1)"},
		{"@Log", `log.info("x")`, "java.util.logging.Logger.info:<unresolvedSignature>(1)"},
		{"@JBossLog", `log.info("x")`, "org.jboss.logging.Logger.info:<unresolvedSignature>(1)"},
		{"@Flogger", `log.atInfo()`, ""},
	}
	for _, c := range cases {
		store := parse(tester, "package p;\n"+c.annotation+"\nclass C { void f() { "+c.call+"; } }\n")
		member := one(tester, store, schema.Member, "log")
		if c.want == "" {
			if store.String(member, schema.TypeFullName) == "" {
				tester.Errorf("%s: member has no type", c.annotation)
			}
			continue
		}
		first, end := store.NodeRange(schema.Call)
		name := c.call[4:strings_index(c.call)]
		got := callFullNames(store, first, end, name)
		if len(got) != 1 || got[0] != c.want {
			tester.Errorf("%s: got %v want %s", c.annotation, got, c.want)
		}
	}
}

func strings_index(call string) int {
	for i := 4; i < len(call); i++ {
		if call[i] == '(' {
			return i
		}
	}
	return len(call)
}

func TestLombokLoggerMemberShape(tester *testing.T) {
	store := parse(tester, "package p;\n@Slf4j\nclass C { void f() { log.info(\"x\"); } }\n")
	member := one(tester, store, schema.Member, "log")
	if got := store.String(member, schema.TypeFullName); got != "org.slf4j.Logger" {
		tester.Fatalf("member type %q", got)
	}
	mods := map[string]bool{}
	cursor := store.Out(member, schema.AST)
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == schema.Modifier {
			mods[store.String(cursor.Node(), schema.ModifierType)] = true
		}
	}
	if !mods["PRIVATE"] || !mods["STATIC"] || !mods["FINAL"] {
		tester.Fatalf("modifiers %v", mods)
	}
}

func TestLombokLoggerRespectsDeclarationsAndNesting(tester *testing.T) {
	// An explicit field named log is not duplicated.
	store := parse(tester, "package p;\nimport org.slf4j.Logger;\n@Slf4j\nclass C { Logger log; }\n")
	if got := len(named(store, schema.Member, "log")); got != 1 {
		tester.Fatalf("explicit log field: %d members", got)
	}
	// Nested classes carry their own annotation only.
	store = parse(tester, `package p;
@Slf4j
class Outer {
    static class Plain { void f() { log.info("x"); } }
    @Log4j2 static class Own { void g() { log.error("x"); } }
}
class Other { void h() { log.info("x"); } }
`)
	if got := len(named(store, schema.Member, "log")); got != 2 {
		tester.Fatalf("log members: %d, want 2 (Outer, Own)", got)
	}
	first, end := store.NodeRange(schema.Call)
	if got := callFullNames(store, first, end, "error"); len(got) != 1 || got[0] != "org.apache.logging.log4j.Logger.error:<unresolvedSignature>(1)" {
		tester.Fatalf("Own.error %v", got)
	}
	// Plain (nested, unannotated) sees Outer's generated static field exactly as
	// javac scoping does; Other is a separate top-level class and sees nothing.
	got := callFullNames(store, first, end, "info")
	if len(got) != 2 || got[0] != "org.slf4j.Logger.info:<unresolvedSignature>(1)" || got[1] != "<unresolvedNamespace>.info:<unresolvedSignature>(1)" {
		tester.Fatalf("info calls %v", got)
	}
}

func TestLombokUnknownAnnotationAddsNothing(tester *testing.T) {
	store := parse(tester, "package p;\n@Data\nclass C { }\n")
	if got := len(named(store, schema.Member, "log")); got != 0 {
		tester.Fatalf("%d log members", got)
	}
}
