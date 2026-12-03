//go:build cgo

package python

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/treesitter"
)

func fixture(tester testing.TB, code string) string {
	tester.Helper()
	path := filepath.Join(tester.TempDir(), "example.py")
	if err := os.WriteFile(path, []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	return path
}

func find(store *graph.Graph, kind schema.NodeKind, name string) []schema.NodeID {
	var found []schema.NodeID
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			found = append(found, id)
		}
	}
	return found
}

func TestPythonCanonicalLoweringAndOwnership(tester *testing.T) {
	path := fixture(tester, `import subprocess as process
from package.api import transform as convert

class Handler:
    def run(self, request, *args, enabled=True, **kwargs):
        value = request.form.get("value", "")
        command = f"echo {value}"
        if enabled and value:
            process.Popen(command, shell=True)
        else:
            value = convert(value)
        return value
`)
	store, report, err := Parse(context.Background(), path, Options{Workers: 4})
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()
	if report.Language != "PYTHONSRC" || len(report.Files) != 1 {
		tester.Fatalf("report: %+v", report)
	}
	for _, expected := range []struct {
		kind schema.NodeKind
		name string
	}{{schema.Method, "run"}, {schema.TypeDecl, "Handler"}, {schema.Local, "value"},
		{schema.Call, "get"}, {schema.Call, "Popen"}, {schema.Call, "<operator>.formatString"},
		{schema.Call, "<operator>.logicalAnd"}} {
		if len(find(store, expected.kind, expected.name)) == 0 {
			tester.Fatalf("missing %s %s", expected.kind, expected.name)
		}
	}
	if len(find(store, schema.Local, "value")) != 1 {
		tester.Fatal("reassignment created another local")
	}
	self := find(store, schema.MethodParameterIn, "self")
	if len(self) != 1 || store.Int(self[0], schema.Index) != 0 {
		tester.Fatal("self receiver index")
	}
	call := find(store, schema.Call, "Popen")[0]
	arguments := store.Out(call, schema.Argument)
	named, receiver := false, false
	for arguments.Next() {
		value := arguments.Node()
		if store.String(value, schema.ArgumentName) == "shell" {
			named = store.Int(value, schema.ArgumentIndex) == -1 && store.String(value, schema.Code) == "True"
		}
		receiver = receiver || store.Int(value, schema.ArgumentIndex) == 0
	}
	if !named || !receiver {
		tester.Fatal("keyword/receiver argument contracts lost")
	}
	imports := find(store, schema.Unknown, "convert")
	if len(imports) != 1 || store.String(imports[0], schema.FullName) != "package.api" ||
		store.String(imports[0], schema.Value) != "transform" {
		tester.Fatal("import alias metadata lost")
	}
	parsers, trees := treesitter.ActiveResources()
	if parsers != 0 || trees != 0 {
		tester.Fatalf("native objects survived lowering: %d %d", parsers, trees)
	}
	if store.String(call, schema.Name) != "Popen" {
		tester.Fatal("graph retained expired CST memory")
	}
}

func TestPythonSyntaxFailureAndCancellationRelease(tester *testing.T) {
	path := fixture(tester, "def broken(:\n    pass\n")
	for i := 0; i < 40; i++ {
		store, _, err := Parse(context.Background(), path, Options{})
		if err == nil || store != nil {
			tester.Fatal("syntax failure returned a graph")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Parse(ctx, path, Options{}); !errors.Is(err, context.Canceled) {
		tester.Fatalf("cancellation: %v", err)
	}
	parsers, trees := treesitter.ActiveResources()
	if parsers != 0 || trees != 0 {
		tester.Fatalf("native resource leak after errors: %d %d", parsers, trees)
	}
}

func BenchmarkPythonParse(basis *testing.B) {
	path := fixture(basis, "def handler(request):\n    value = request.args.get('q')\n    return value\n")
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		store, _, err := Parse(context.Background(), path, Options{Workers: 1})
		if err != nil {
			basis.Fatal(err)
		}
		if err := store.Close(); err != nil {
			basis.Fatal(err)
		}
	}
}

func TestUnsupportedExpressionRetainsUnknownKind(tester *testing.T) {
	path := fixture(tester, "async def handler(items):\n    return await items\n")
	store, _, err := Parse(context.Background(), path, Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()
	found := false
	first, end := store.NodeRange(schema.Unknown)
	for node := first; node < end; node++ {
		if store.String(node, schema.ParserTypeName) == "await" {
			found = true
		}
	}
	if !found || len(find(store, schema.Call, "<operator>.await")) != 0 {
		tester.Fatal("unsupported syntax presented as canonical operator")
	}
}

// A comprehension is lowered as pysrc2cpg does: a block that assigns a literal to a
// temporary, loops with the guards and appends the element, and yields the temporary.
// The names it binds are its own.
func TestComprehensionsAreLowered(tester *testing.T) {
	path := fixture(tester, "def handler(items, x):\n    a = [item for item in items if item]\n    b = {k: v for k, v in items}\n    c = {i for i in items}\n    d = (y for y in items)\n    return x\n")
	store, _, err := Parse(context.Background(), path, Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()
	for _, unsupported := range []string{"list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression", "for_in_clause", "if_clause"} {
		first, end := store.NodeRange(schema.Unknown)
		for node := first; node < end; node++ {
			if store.String(node, schema.ParserTypeName) == unsupported {
				tester.Errorf("%s was left unknown", unsupported)
			}
		}
	}
	blocks := 0
	first, end := store.NodeRange(schema.Block)
	for node := first; node < end; node++ {
		switch store.String(node, schema.ParserTypeName) {
		case "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression":
			blocks++
		}
	}
	if blocks != 4 {
		tester.Errorf("comprehension blocks %d, want 4", blocks)
	}
	for _, name := range []string{"<operator>.listLiteral", "<operator>.dictLiteral", "<operator>.setLiteral", "<operator>.genExp", "append", "add"} {
		if len(find(store, schema.Call, name)) == 0 {
			tester.Errorf("no call %s", name)
		}
	}
	// "item" is bound by the comprehension, so a local named by the comprehension exists and no local "item" does.
	if len(find(store, schema.Local, "item")) != 0 || len(find(store, schema.Local, "item<comp1>")) != 1 {
		tester.Error("a comprehension variable must be a local of its own")
	}
}
