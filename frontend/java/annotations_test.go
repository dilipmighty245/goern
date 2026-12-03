//go:build cgo

package java

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// The expected trees below were taken from javasrc2cpg (Joern v4.0.690) run on the same sources:
// ANNOTATION > ANNOTATION_PARAMETER_ASSIGN > (ANNOTATION_PARAMETER, value), where the value is an
// ANNOTATION_LITERAL, an ARRAY_INITIALIZER or a nested ANNOTATION. Any other value expression has
// no node of its own; its text is the CODE of the assignment. Every edge is AST.

// at is the "line:column" of the nth (from 0) occurrence of needle in source.
func at(source, needle string, nth int) string {
	offset := -1
	for i := 0; i <= nth; i++ {
		next := strings.Index(source[offset+1:], needle)
		if next < 0 {
			panic("needle not found: " + needle)
		}
		offset += 1 + next
	}
	line := strings.Count(source[:offset], "\n") + 1
	column := offset - (strings.LastIndex(source[:offset], "\n") + 1) + 1
	return fmt.Sprintf("%d:%d", line, column)
}

func astChildren(store *graph.Graph, parent schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	cursor := store.Out(parent, schema.AST)
	for cursor.Next() {
		result = append(result, cursor.Node())
	}
	sort.SliceStable(result, func(i, j int) bool {
		return store.Uint(result[i], schema.Order) < store.Uint(result[j], schema.Order)
	})
	return result
}

// render prints a node and its AST children, one line each.
func render(store *graph.Graph, id schema.NodeID, depth int, positions, order bool) string {
	var line strings.Builder
	line.WriteString(strings.Repeat("  ", depth))
	line.WriteString(store.NodeKind(id).String())
	if row := store.Uint(id, schema.LineNumber); positions && row != 0 {
		fmt.Fprintf(&line, " @%d:%d", row, store.Uint(id, schema.ColumnNumber))
	}
	for _, property := range []struct {
		label string
		key   schema.StringProperty
	}{{"name", schema.Name}, {"full", schema.FullName}, {"code", schema.Code}} {
		if value := store.String(id, property.key); value != "" {
			fmt.Fprintf(&line, " %s=%s", property.label, strings.ReplaceAll(value, "\n", "\\n"))
		}
	}
	if index := store.Int(id, schema.ArgumentIndex); index != 0 {
		fmt.Fprintf(&line, " idx=%d", index)
	}
	if order {
		fmt.Fprintf(&line, " order=%d", store.Uint(id, schema.Order))
	}
	line.WriteString("\n")
	for _, child := range astChildren(store, id) {
		line.WriteString(render(store, child, depth+1, positions, true))
	}
	return line.String()
}

// annotationsOf renders the ANNOTATION children of every node of the kind with the name.
func annotationsOf(store *graph.Graph, kind schema.NodeKind, name string, positions bool) string {
	var out strings.Builder
	for _, parent := range named(store, kind, name) {
		for _, child := range astChildren(store, parent) {
			if store.NodeKind(child) == schema.Annotation {
				out.WriteString(render(store, child, 0, positions, false))
			}
		}
	}
	return out.String()
}

func countKind(store *graph.Graph, kind schema.NodeKind) int {
	first, end := store.NodeRange(kind)
	return int(end - first)
}

func TestAnnotationShapes(tester *testing.T) {
	type shape struct {
		name   string
		source string
		kind   schema.NodeKind
		parent string
		want   func(source string) string
	}
	lines := func(parts ...string) string { return strings.Join(parts, "\n") + "\n" }
	shapes := []shape{
		{"marker on a class", "@Deprecated\nclass C {}\n", schema.TypeDecl, "C", func(s string) string {
			return lines("ANNOTATION @1:1 name=Deprecated full=java.lang.Deprecated code=@Deprecated")
		}},
		{"single value", "@A(\"cls\")\nclass C {}\n", schema.TypeDecl, "C", func(s string) string {
			return lines(
				"ANNOTATION @1:1 name=A full=A code=@A(\"cls\")",
				"  ANNOTATION_PARAMETER_ASSIGN code=\"cls\" order=1",
				"    ANNOTATION_PARAMETER code=value order=1",
				"    ANNOTATION_LITERAL @"+at(s, `"cls"`, 0)+" name=cls code=cls idx=2 order=2")
		}},
		{"named values on a field", "class C {\n    @A(name = \"x\", n = 1)\n    String field;\n}\n", schema.Member, "field", func(s string) string {
			return lines(
				"ANNOTATION @"+at(s, "@A", 0)+" name=A full=A code=@A(name = \"x\", n = 1)",
				"  ANNOTATION_PARAMETER_ASSIGN code=name = \"x\" order=1",
				"    ANNOTATION_PARAMETER code=name order=1",
				"    ANNOTATION_LITERAL @"+at(s, `"x"`, 0)+" name=x code=x idx=2 order=2",
				"  ANNOTATION_PARAMETER_ASSIGN code=n = 1 order=2",
				"    ANNOTATION_PARAMETER code=n order=1",
				"    ANNOTATION_LITERAL @"+at(s, "1", 0)+" name=1 code=1 idx=2 order=2")
		}},
		{"array value", "class C {\n    @A({\"a\", \"b\"})\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
			return lines(
				"ANNOTATION @"+at(s, "@A", 0)+` name=A full=A code=@A({ "a", "b" })`,
				`  ANNOTATION_PARAMETER_ASSIGN code={ "a", "b" } order=1`,
				"    ANNOTATION_PARAMETER code=value order=1",
				`    ARRAY_INITIALIZER code={ "a", "b" } idx=2 order=2`,
				"      ANNOTATION_LITERAL @"+at(s, `"a"`, 0)+" name=a code=a idx=1 order=1",
				"      ANNOTATION_LITERAL @"+at(s, `"b"`, 0)+" name=b code=b idx=2 order=2")
		}},
		{"nested annotation", "class C {\n    @Nest(inner = @A(\"in\"))\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
			return lines(
				"ANNOTATION @"+at(s, "@Nest", 0)+` name=Nest full=Nest code=@Nest(inner = @A("in"))`,
				`  ANNOTATION_PARAMETER_ASSIGN code=inner = @A("in") order=1`,
				"    ANNOTATION_PARAMETER code=inner order=1",
				"    ANNOTATION @"+at(s, "@A", 0)+` name=A full=A code=@A("in") idx=2 order=2`,
				`      ANNOTATION_PARAMETER_ASSIGN code="in" order=1`,
				"        ANNOTATION_PARAMETER code=value order=1",
				"        ANNOTATION_LITERAL @"+at(s, `"in"`, 0)+" name=in code=in idx=2 order=2")
		}},
		{"array of annotations", "class C {\n    @AA({@A(\"1\"), @A(\"2\")})\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
			return lines(
				"ANNOTATION @"+at(s, "@AA", 0)+` name=AA full=AA code=@AA({ @A("1"), @A("2") })`,
				`  ANNOTATION_PARAMETER_ASSIGN code={ @A("1"), @A("2") } order=1`,
				"    ANNOTATION_PARAMETER code=value order=1",
				`    ARRAY_INITIALIZER code={ @A("1"), @A("2") } idx=2 order=2`,
				"      ANNOTATION @"+at(s, "@A(", 0)+` name=A full=A code=@A("1") idx=1 order=1`,
				`        ANNOTATION_PARAMETER_ASSIGN code="1" order=1`,
				"          ANNOTATION_PARAMETER code=value order=1",
				"          ANNOTATION_LITERAL @"+at(s, `"1"`, 0)+" name=1 code=1 idx=2 order=2",
				"      ANNOTATION @"+at(s, "@A(", 1)+` name=A full=A code=@A("2") idx=2 order=2`,
				`        ANNOTATION_PARAMETER_ASSIGN code="2" order=1`,
				"          ANNOTATION_PARAMETER code=value order=1",
				"          ANNOTATION_LITERAL @"+at(s, `"2"`, 0)+" name=2 code=2 idx=2 order=2")
		}},
		{"fully qualified name on a parameter",
			"class C {\n    void m(@org.springframework.web.bind.annotation.RequestParam(\"q\") String q) {}\n}\n",
			schema.MethodParameterIn, "q", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@org", 0)+" name=RequestParam full=org.springframework.web.bind.annotation.RequestParam"+
						` code=@org.springframework.web.bind.annotation.RequestParam("q")`,
					`  ANNOTATION_PARAMETER_ASSIGN code="q" order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					"    ANNOTATION_LITERAL @"+at(s, `"q"`, 0)+" name=q code=q idx=2 order=2")
			}},
		{"imported name on a parameter",
			"import org.springframework.web.bind.annotation.RequestBody;\nclass C {\n    void m(@RequestBody String body) {}\n}\n",
			schema.MethodParameterIn, "body", func(s string) string {
				return lines("ANNOTATION @" + at(s, "@RequestBody", 0) +
					" name=RequestBody full=org.springframework.web.bind.annotation.RequestBody code=@RequestBody")
			}},
		{"wildcard import is not resolved, the written name stays",
			"import org.springframework.web.bind.annotation.*;\nclass C {\n    void m(@RequestBody String body) {}\n}\n",
			schema.MethodParameterIn, "body", func(s string) string {
				return lines("ANNOTATION @" + at(s, "@RequestBody", 0) + " name=RequestBody full=RequestBody code=@RequestBody")
			}},
		{"two annotations and a final modifier on a parameter",
			"class C {\n    void m(@Valid @RequestBody final java.util.List<String> items) {}\n}\n",
			schema.MethodParameterIn, "items", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@Valid", 0)+" name=Valid full=Valid code=@Valid",
					"ANNOTATION @"+at(s, "@RequestBody", 0)+" name=RequestBody full=RequestBody code=@RequestBody")
			}},
		{"variadic parameter",
			"class C {\n    void m(@Lazy String... rest) {}\n}\n",
			schema.MethodParameterIn, "rest", func(s string) string {
				return lines("ANNOTATION @" + at(s, "@Lazy", 0) + " name=Lazy full=Lazy code=@Lazy")
			}},
		{"values that are not literals keep no value node",
			"class C {\n    @A(Foo.class) @B(-1) @C(1+2) @D(Consts.NAME) @E(NAME) @F((1)) @G(true ? 1 : 2) @H(\"a\" + \"b\")\n    void m() {}\n}\n",
			schema.Method, "m", func(s string) string {
				var out strings.Builder
				for _, c := range []struct{ name, value string }{
					{"A", "Foo.class"}, {"B", "-1"}, {"C", "1 + 2"}, {"D", "Consts.NAME"}, {"E", "NAME"}, {"F", "(1)"},
					{"G", "true ? 1 : 2"}, {"H", `"a" + "b"`}} {
					out.WriteString(lines(
						"ANNOTATION @"+at(s, "@"+c.name+"(", 0)+" name="+c.name+" full="+c.name+" code=@"+c.name+"("+c.value+")",
						"  ANNOTATION_PARAMETER_ASSIGN code="+c.value+" order=1",
						"    ANNOTATION_PARAMETER code=value order=1"))
				}
				return out.String()
			}},
		{"array keeps only literal and annotation elements",
			"class C {\n    @V({\"a\", Foo.X, \"b\"})\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@V", 0)+` name=V full=V code=@V({ "a", Foo.X, "b" })`,
					`  ANNOTATION_PARAMETER_ASSIGN code={ "a", Foo.X, "b" } order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					`    ARRAY_INITIALIZER code={ "a", Foo.X, "b" } idx=2 order=2`,
					"      ANNOTATION_LITERAL @"+at(s, `"a"`, 0)+" name=a code=a idx=1 order=1",
					"      ANNOTATION_LITERAL @"+at(s, `"b"`, 0)+" name=b code=b idx=2 order=2")
			}},
		{"empty parentheses and empty arrays",
			"class C {\n    @Empty() @E1({}) @E2({\"x\"})\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@Empty", 0)+" name=Empty full=Empty code=@Empty()",
					"ANNOTATION @"+at(s, "@E1", 0)+" name=E1 full=E1 code=@E1({})",
					"  ANNOTATION_PARAMETER_ASSIGN code={} order=1",
					"    ANNOTATION_PARAMETER code=value order=1",
					"    ARRAY_INITIALIZER code={} idx=2 order=2",
					"ANNOTATION @"+at(s, "@E2", 0)+` name=E2 full=E2 code=@E2({ "x" })`,
					`  ANNOTATION_PARAMETER_ASSIGN code={ "x" } order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					`    ARRAY_INITIALIZER code={ "x" } idx=2 order=2`,
					"      ANNOTATION_LITERAL @"+at(s, `"x"`, 0)+" name=x code=x idx=1 order=1")
			}},
		{"literal kinds",
			"class C {\n    @Ch('c') @Bo(true) @Nu(null) @Str(\"a\\\"b\") @Dbl(1.5) @L(1L) @X(0x10) @U(1_000)\n    void m() {}\n}\n",
			schema.Method, "m", func(s string) string {
				var out strings.Builder
				for _, c := range []struct{ name, text, value string }{
					{"Ch", `'c'`, "c"}, {"Bo", "true", "true"}, {"Nu", "null", "null"}, {"Str", `"a\"b"`, `a\"b`}, {"Dbl", "1.5", "1.5"},
					{"L", "1L", "1L"}, {"X", "0x10", "0x10"}, {"U", "1_000", "1_000"}} {
					out.WriteString(lines(
						"ANNOTATION @"+at(s, "@"+c.name+"(", 0)+" name="+c.name+" full="+c.name+" code=@"+c.name+"("+c.text+")",
						"  ANNOTATION_PARAMETER_ASSIGN code="+c.text+" order=1",
						"    ANNOTATION_PARAMETER code=value order=1",
						"    ANNOTATION_LITERAL @"+at(s, c.text, 0)+" name="+c.value+" code="+c.value+" idx=2 order=2"))
				}
				return out.String()
			}},
		{"explicit value name and a braced single value",
			"class C {\n    @V13(value = \"x\") @V14(value = {\"x\"})\n    void m() {}\n}\n", schema.Method, "m", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@V13", 0)+` name=V13 full=V13 code=@V13(value = "x")`,
					`  ANNOTATION_PARAMETER_ASSIGN code=value = "x" order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					"    ANNOTATION_LITERAL @"+at(s, `"x"`, 0)+" name=x code=x idx=2 order=2",
					"ANNOTATION @"+at(s, "@V14", 0)+` name=V14 full=V14 code=@V14(value = { "x" })`,
					`  ANNOTATION_PARAMETER_ASSIGN code=value = { "x" } order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					`    ARRAY_INITIALIZER code={ "x" } idx=2 order=2`,
					"      ANNOTATION_LITERAL @"+at(s, `"x"`, 1)+" name=x code=x idx=1 order=1")
			}},
		{"constructor, enum constructor and interface method",
			"class C {\n    @Own(\"k\") C() {}\n}\n", schema.Method, "<init>", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@Own", 0)+` name=Own full=Own code=@Own("k")`,
					`  ANNOTATION_PARAMETER_ASSIGN code="k" order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					"    ANNOTATION_LITERAL @"+at(s, `"k"`, 0)+" name=k code=k idx=2 order=2")
			}},
		{"interface method", "interface I {\n    @GetMapping(\"/x\") void f();\n}\n", schema.Method, "f", func(s string) string {
			return lines(
				"ANNOTATION @"+at(s, "@GetMapping", 0)+` name=GetMapping full=GetMapping code=@GetMapping("/x")`,
				`  ANNOTATION_PARAMETER_ASSIGN code="/x" order=1`,
				"    ANNOTATION_PARAMETER code=value order=1",
				"    ANNOTATION_LITERAL @"+at(s, `"/x"`, 0)+" name=/x code=/x idx=2 order=2")
		}},
		{"interface, enum, record and annotation type declarations",
			"@Own(\"i\") interface I {}\n", schema.TypeDecl, "I", func(s string) string {
				return lines(
					"ANNOTATION @1:1 name=Own full=Own code=@Own(\"i\")",
					`  ANNOTATION_PARAMETER_ASSIGN code="i" order=1`,
					"    ANNOTATION_PARAMETER code=value order=1",
					"    ANNOTATION_LITERAL @"+at(s, `"i"`, 0)+" name=i code=i idx=2 order=2")
			}},
		{"enum declaration", "@Own(\"e\") enum E { A }\n", schema.TypeDecl, "E", func(s string) string {
			return lines(
				"ANNOTATION @1:1 name=Own full=Own code=@Own(\"e\")",
				`  ANNOTATION_PARAMETER_ASSIGN code="e" order=1`,
				"    ANNOTATION_PARAMETER code=value order=1",
				"    ANNOTATION_LITERAL @"+at(s, `"e"`, 0)+" name=e code=e idx=2 order=2")
		}},
		{"record declaration", "@Own(\"r\") record R(int a) {}\n", schema.TypeDecl, "R", func(s string) string {
			return lines(
				"ANNOTATION @1:1 name=Own full=Own code=@Own(\"r\")",
				`  ANNOTATION_PARAMETER_ASSIGN code="r" order=1`,
				"    ANNOTATION_PARAMETER code=value order=1",
				"    ANNOTATION_LITERAL @"+at(s, `"r"`, 0)+" name=r code=r idx=2 order=2")
		}},
		{"annotation type declaration",
			"import java.lang.annotation.Retention;\n@Retention(RetentionPolicy.RUNTIME)\n@interface Own { String value() default \"\"; }\n",
			schema.TypeDecl, "Own", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@Retention", 0)+" name=Retention full=java.lang.annotation.Retention code=@Retention(RetentionPolicy.RUNTIME)",
					"  ANNOTATION_PARAMETER_ASSIGN code=RetentionPolicy.RUNTIME order=1",
					"    ANNOTATION_PARAMETER code=value order=1")
			}},
		{"record component annotates the constructor parameter",
			"record R(@NotNull String a, int b) {}\n", schema.MethodParameterIn, "a", func(s string) string {
				return lines("ANNOTATION @" + at(s, "@NotNull", 0) + " name=NotNull full=NotNull code=@NotNull")
			}},
		{"name declared in the same file and nested name",
			"@interface Own {}\nclass Outer {\n    @interface Inner {}\n    @Own @Outer.Inner @Inner void m() {}\n}\n", schema.Method, "m", func(s string) string {
				return lines(
					"ANNOTATION @"+at(s, "@Own", 0)+" name=Own full=Own code=@Own",
					"ANNOTATION @"+at(s, "@Outer.Inner", 0)+" name=Inner full=Outer$Inner code=@Outer.Inner",
					"ANNOTATION @"+at(s, "@Inner", 0)+" name=Inner full=Outer$Inner code=@Inner")
			}},
	}
	for _, c := range shapes {
		tester.Run(c.name, func(tester *testing.T) {
			store := parse(tester, c.source)
			defer store.Close()
			got := annotationsOf(store, c.kind, c.parent, true)
			if want := c.want(c.source); got != want {
				tester.Fatalf("annotations of %s %s:\ngot:\n%swant:\n%s", c.kind, c.parent, got, want)
			}
		})
	}
}

// Joern lowers annotations of declarations only: not those of local variables, lambda parameters,
// enum constants or the record's members.
func TestAnnotationsOnlyOnDeclarations(tester *testing.T) {
	for _, source := range []string{
		"class C { void f() { @SuppressWarnings(\"unchecked\") int local = 0; } }\n",
		"class C { void f() { java.util.function.Function<String,String> g = (@Anno String y) -> y; } }\n",
		"enum E { @Deprecated A, B }\n",
	} {
		store := parse(tester, source)
		if n := countKind(store, schema.Annotation); n != 0 {
			tester.Errorf("%q: %d ANNOTATION nodes", source, n)
		}
		store.Close()
	}
	store := parse(tester, "record R(@NotNull String a) {}\n")
	defer store.Close()
	if n := countKind(store, schema.Annotation); n != 1 {
		tester.Errorf("record component: %d ANNOTATION nodes, want one on the constructor parameter", n)
	}
	if got := annotationsOf(store, schema.Member, "a", false); got != "" {
		tester.Errorf("record member a carries %s", got)
	}
}

// A declaration with several declarators gives each member the annotations, as javasrc2cpg does.
func TestAnnotationOnEveryDeclarator(tester *testing.T) {
	store := parse(tester, "class C {\n    @A(1) int a, b;\n}\n")
	defer store.Close()
	for _, name := range []string{"a", "b"} {
		if got := annotationsOf(store, schema.Member, name, false); !strings.Contains(got, "name=A") || !strings.Contains(got, "name=1") {
			tester.Errorf("member %s: %s", name, got)
		}
	}
}

// The parent's child ORDER follows javasrc2cpg: on a type the annotations come before its modifiers, on a
// method after them, in source order.
func TestAnnotationOrder(tester *testing.T) {
	store := parse(tester, "@A @B\npublic class C {\n    @M1 @M2 public void f(@P1 @P2 int p) {}\n}\n")
	defer store.Close()
	orderOf := func(parent schema.NodeID, kind schema.NodeKind, code string) uint32 {
		for _, child := range astChildren(store, parent) {
			if store.NodeKind(child) == kind && (code == "" || store.String(child, schema.Code) == code) {
				return store.Uint(child, schema.Order)
			}
		}
		tester.Fatalf("no %s %q below %s", kind, code, store.String(parent, schema.Code))
		return 0
	}
	class := one(tester, store, schema.TypeDecl, "C")
	if a, b, modifier := orderOf(class, schema.Annotation, "@A"), orderOf(class, schema.Annotation, "@B"), orderOf(class, schema.Modifier, ""); !(a < b && b < modifier) {
		tester.Errorf("type: @A=%d @B=%d first modifier=%d", a, b, modifier)
	}
	method := one(tester, store, schema.Method, "f")
	if modifier, m1, m2 := orderOf(method, schema.Modifier, ""), orderOf(method, schema.Annotation, "@M1"), orderOf(method, schema.Annotation, "@M2"); !(modifier < m1 && m1 < m2) {
		tester.Errorf("method: modifier=%d @M1=%d @M2=%d", modifier, m1, m2)
	}
	parameter := one(tester, store, schema.MethodParameterIn, "p")
	if p1, p2 := orderOf(parameter, schema.Annotation, "@P1"), orderOf(parameter, schema.Annotation, "@P2"); p1 != 1 || p2 != 2 {
		tester.Errorf("parameter: @P1=%d @P2=%d", p1, p2)
	}
}

// Formatting never changes the nodes: the CODE of an annotation is rebuilt from its parts, as JavaParser's
// printer does for javasrc2cpg, so only the positions differ.
func TestAnnotationFormattingVariantsGiveTheSameNodes(tester *testing.T) {
	variants := []string{
		"class C {\n@Own(name = \"x\", n = 1)\nint f;\n}\n",
		"class C {\n    @  Own  (  name  =  \"x\"  ,\n        n=1 /* c */ )\n    int f;\n}\n",
		"class C { @Own(name=\"x\",n=1) int f; }\n",
		"class C {\n\t@Own(// line\n\t\tname = \"x\",\n\t\tn = 1\n\t)\n\tint\tf;\n}\n",
	}
	array := []string{
		"class C { @A({\"a\", \"b\"}) void f() {} }\n",
		"class C { @A( { \"a\" ,\n \"b\" , } ) void f() {} }\n",
		"class C { @A({\"a\",\"b\"}) void f() {} }\n",
	}
	for _, group := range []struct {
		kind     schema.NodeKind
		name     string
		variants []string
	}{{schema.Member, "f", variants}, {schema.Method, "f", array}} {
		var first string
		for i, source := range group.variants {
			store := parse(tester, source)
			got := annotationsOf(store, group.kind, group.name, false)
			store.Close()
			if got == "" {
				tester.Fatalf("variant %d: no annotation", i)
			}
			if i == 0 {
				first = got
			} else if got != first {
				tester.Errorf("variant %d differs:\n%s\nfrom:\n%s", i, got, first)
			}
		}
	}
}

// A spec matches a parameter by the FULL_NAME of its annotation: METHOD -AST-> METHOD_PARAMETER_IN -AST-> ANNOTATION.
func TestAnnotationReachableFromMethodParameter(tester *testing.T) {
	store := parse(tester, "import org.springframework.web.bind.annotation.RequestParam;\nclass C {\n    void m(@RequestParam(\"q\") String q, String other) {}\n}\n")
	defer store.Close()
	method := one(tester, store, schema.Method, "m")
	var matched []string
	for _, parameter := range astChildren(store, method) {
		if store.NodeKind(parameter) != schema.MethodParameterIn {
			continue
		}
		for _, child := range astChildren(store, parameter) {
			if store.NodeKind(child) == schema.Annotation && store.String(child, schema.FullName) == "org.springframework.web.bind.annotation.RequestParam" {
				matched = append(matched, store.String(parameter, schema.Name))
			}
		}
	}
	if len(matched) != 1 || matched[0] != "q" {
		tester.Fatalf("matched parameters %v", matched)
	}
}

// Two parses of the same source give identical annotation trees (names, order, positions).
func TestAnnotationLoweringIsDeterministic(tester *testing.T) {
	source := `package p;
import org.springframework.web.bind.annotation.*;
@RestController @RequestMapping(path = {"/a", "/b"}, method = RequestMethod.GET)
class C {
    @Autowired @Value("${x}") String f, g;
    @GetMapping(value = "/x", produces = {"a"}) @Nest(inner = @A({@B("1"), @B(2)}))
    public String m(@RequestParam(name = "q", required = false) String q, @RequestBody @Valid Body b, @PathVariable("id") long id) { return q; }
}
@interface A { String[] value() default {}; }
`
	var first string
	for i := 0; i < 3; i++ {
		store := parse(tester, source)
		var all strings.Builder
		for id := schema.NodeID(1); id <= schema.NodeID(store.NodeCount()); id++ {
			if store.NodeKind(id) == schema.Annotation {
				all.WriteString(render(store, id, 0, true, true))
			}
		}
		store.Close()
		if all.Len() == 0 {
			tester.Fatal("no annotations")
		}
		if i == 0 {
			first = all.String()
		} else if all.String() != first {
			tester.Fatalf("parse %d differs from the first", i)
		}
	}
}

func TestAnnotationTreesPassInvariants(tester *testing.T) {
	store := parse(tester, "class C { @A(x = {\"a\", @B(1)}, y = Foo.BAR) void f(@P(\"p\") int p) {} }\n")
	defer store.Close()
	checkInvariants(tester, store)
}

const annotationHeavy = `package p;
import org.springframework.web.bind.annotation.*;
@RestController
@RequestMapping(path = {"/a", "/b"}, method = RequestMethod.GET)
class Controller%d {
    @Autowired private Service service;
    @GetMapping(value = "/x", produces = {"application/json"})
    public String get(@RequestParam(name = "q", required = false) String q, @RequestBody @Valid Body body, @PathVariable("id") long id) {
        return service.run(q, body, id);
    }
    @PostMapping("/y")
    public void post(@RequestHeader("h") String h, @CookieValue(name = "c") String c) { service.go(h, c); }
}
`

func BenchmarkJavaParseAnnotated(basis *testing.B) {
	var source strings.Builder
	source.WriteString("package p;\nimport org.springframework.web.bind.annotation.*;\n")
	for i := 0; i < 50; i++ {
		source.WriteString(strings.SplitN(fmt.Sprintf(annotationHeavy, i), "\n", 3)[2])
	}
	basis.ReportAllocs()
	basis.SetBytes(int64(source.Len()))
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		store := parse(basis, source.String())
		store.Close()
	}
}
