//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/python"
	"goern/passes"
)

type sourceFile struct{ name, code string }

func analyzeTree(tester testing.TB, files []sourceFile) (*graph.Graph, passes.Report) {
	tester.Helper()
	root := tester.TempDir()
	for _, file := range files {
		target := filepath.Join(root, file.name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(file.code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := python.Parse(context.Background(), root, python.Options{Workers: 2})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store, report
}

func callTargets(store *graph.Graph, call schema.NodeID) []string {
	var names []string
	cursor := store.Out(call, schema.CallEdge)
	for cursor.Next() {
		names = append(names, store.String(cursor.Node(), schema.FullName))
	}
	return names
}

const clientSource = `class Client:
    def __enter__(self):
        return self
    def __exit__(self, *args):
        pass
    def send(self, url):
        sink(url)
`

func TestWithAsBindsReceiverTypeThroughEnter(tester *testing.T) {
	for _, test := range []struct {
		name, body string
		call       uint32
		want       bool
	}{
		{"direct", "    with Client() as client:\n        client.send(data)\n", 11, true},
		{"alias", "    with Client() as client:\n        alias = client\n        alias.send(data)\n", 12, true},
		{"keyword", "    with Client() as client:\n        client.send(url=data)\n", 11, true},
		{"safe_argument", "    with Client() as client:\n        client.send('safe')\n", 11, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", clientSource + "def run():\n    data = source()\n" + test.body}})
			if len(callTargets(store, find(tester, store, schema.Call, "send", test.call))) != 1 {
				tester.Fatalf("send call is not resolved to exactly one method")
			}
			result := flow(tester, store, find(tester, store, schema.Call, "source", 9), sinkArgument(tester, store, 7))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%+v want %v", result, test.want)
			}
		})
	}
}

func TestWithAsUsesTheReturnTypeOfEnterNotTheManager(tester *testing.T) {
	code := "class Other:\n    def send(self, url):\n        return 0\n" +
		"class Manager:\n    def __enter__(self):\n        return Other()\n" +
		"    def send(self, url):\n        sink(url)\n" +
		"def run():\n    data = source()\n    with Manager() as other:\n        other.send(data)\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	targets := callTargets(store, find(tester, store, schema.Call, "send", 12))
	if len(targets) != 1 || targets[0] != "sample.py:<module>.Other.send" {
		tester.Fatalf("targets=%v", targets)
	}
	if result := flow(tester, store, find(tester, store, schema.Call, "source", 10), sinkArgument(tester, store, 8)); len(result.Paths) != 0 {
		tester.Fatalf("receiver was bound to the manager: %+v", result)
	}
}

// Conflicting definitions do not leave a call unresolved when every definition
// is provable: the receiver is a union and the call has one callee per class.
// The typing is flow-insensitive, so both are reported whichever branch runs.
func TestConflictingAssignmentsResolveToEveryClass(tester *testing.T) {
	code := clientSource + "class Other:\n    def send(self, url):\n        return 0\n" +
		"def run(flag):\n    data = source()\n    value = Client()\n    if flag:\n        value = Other()\n    value.send(data)\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	targets := callTargets(store, lastCall(store, "send"))
	if len(targets) != 2 {
		tester.Fatalf("targets=%v", targets)
	}
}

func TestUnprovenReceiverTypesStayUnresolved(tester *testing.T) {
	for _, test := range []struct{ name, code string }{
		{"conflicting_with_an_unprovable_definition", clientSource +
			"def run(flag):\n    data = source()\n    value = Client()\n    if flag:\n        value = make()\n    value.send(data)\n"},
		{"enter_without_provable_return", clientSource + "class Odd:\n    def __enter__(self):\n        return make()\n" +
			"    def send(self, url):\n        return 0\n" +
			"def run():\n    data = source()\n    with Odd() as value:\n        value.send(data)\n"},
		{"async_with", clientSource + "async def run():\n    data = source()\n    async with Client() as value:\n        value.send(data)\n"},
		{"mutually_recursive_returns", clientSource + "def first():\n    return second()\ndef second():\n    return first()\n" +
			"def run():\n    data = source()\n    value = first()\n    value.send(data)\n"},
		{"tuple_target", clientSource + "def run(pair):\n    data = source()\n    with Client() as (value, other):\n        value.send(data)\n"},
		{"augmented_definition", clientSource + "def run(extra):\n    data = source()\n    value = Client()\n    value += extra\n    value.send(data)\n"},
		{"manager_without_enter", "class Plain:\n    def send(self, url):\n        sink(url)\n" +
			"def run():\n    data = source()\n    with Plain() as value:\n        value.send(data)\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			call := find(tester, store, schema.Call, "send", 0)
			first, end := store.NodeRange(schema.Call)
			for node := first; node < end; node++ {
				if store.String(node, schema.Name) == "send" {
					call = node
				}
			}
			if targets := callTargets(store, call); len(targets) != 0 {
				tester.Fatalf("resolved without proof: %v", targets)
			}
			if store.Byte(call, schema.Flags)&passes.UnknownCall == 0 {
				tester.Fatal("unresolved call is not marked uncertain")
			}
		})
	}
}

func TestConstructorAndReturnTypesCrossModules(tester *testing.T) {
	files := []sourceFile{
		{"pkg/__init__.py", "from .api import request, session\n"},
		{"pkg/sessions.py", "class Session:\n    def __enter__(self):\n        return self\n    def __exit__(self, *args):\n        pass\n" +
			"    def request(self, method, url):\n        sink(url)\n"},
		{"pkg/api.py", "from . import sessions\n" +
			"def request(method, url):\n    with sessions.Session() as session:\n        return session.request(method=method, url=url)\n" +
			"def session():\n    return sessions.Session()\n"},
		{"app.py", "import pkg\n" +
			"def tainted():\n    data = source()\n    pkg.request('GET', data)\n" +
			"def safe():\n    data = source()\n    pkg.request('GET', 'constant')\n" +
			"def through_factory():\n    data = source()\n    client = pkg.session()\n    client.request('GET', data)\n"},
	}
	store, _ := analyzeTree(tester, files)
	const sinkLine = 7
	for _, test := range []struct {
		name   string
		source uint32
		want   bool
	}{{"tainted caller", 3, true}, {"safe caller", 6, false}, {"factory-built session", 9, true}} {
		result := flow(tester, store, find(tester, store, schema.Call, "source", test.source), sinkArgument(tester, store, sinkLine))
		if (len(result.Paths) > 0) != test.want {
			tester.Fatalf("%s: paths=%+v want %v", test.name, result, test.want)
		}
	}
}
