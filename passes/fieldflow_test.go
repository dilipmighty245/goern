//go:build cgo

package passes_test

import (
	"strings"
	"testing"

	"goern/cpg/schema"
	"goern/passes"
)

// boxHead stores a constructor argument in a field and reads it in a second
// method. The read is on line 5.
const boxHead = `class Box:
    def __init__(self, url):
        self.url = url
    def read(self):
        sink(self.url)
`

func TestFieldWritesReachReadsInOtherMethods(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"constructor_tainted", boxHead + "def run():\n    Box(source()).read()\n", 5, true},
		{"constructor_constant", boxHead + "def run():\n    data = source()\n    Box('constant').read()\n", 5, false},
		{"constructor_keyword", boxHead + "def run():\n    Box(url=source()).read()\n", 5, true},
		{"setter_method", boxHead + "    def set(self, value):\n        self.url = value\n" +
			"def run():\n    box = Box('constant')\n    box.set(source())\n    box.read()\n", 5, true},
		{"setter_constant", boxHead + "    def set(self, value):\n        self.url = value\n" +
			"def run():\n    data = source()\n    box = Box('constant')\n    box.set('other')\n    box.read()\n", 5, false},
		{"alias_receiver", boxHead + "def run():\n    box = Box(source())\n    other = box\n    other.read()\n", 5, true},
		{"store_outside_the_class", boxHead + "def run():\n    box = Box('constant')\n    box.url = source()\n    box.read()\n", 5, true},
		{"inherited_reader", boxHead + "class Child(Box):\n    def show(self):\n        sink(self.url)\n" +
			"def run():\n    Child(source()).show()\n", 8, true},
		{"unrelated_class_store", boxHead + "class Other:\n    def __init__(self, url):\n        self.url = url\n" +
			"def run():\n    Other(source())\n    Box('constant').read()\n", 5, false},
		{"untyped_reader_with_one_owner", boxHead + "def peek(obj):\n    sink(obj.url)\ndef run():\n    Box(source())\n", 7, true},
		{"untyped_reader_with_two_owners", boxHead + "class Other:\n    def __init__(self, url):\n        self.url = url\n" +
			"def peek(obj):\n    sink(obj.url)\ndef run():\n    Other(source())\n    Box('constant')\n", 10, false},
		{"untyped_store_is_not_linked", boxHead + "def tamper(obj, value):\n    obj.url = value\n" +
			"def run():\n    tamper(thing(), source())\n    Box('constant').read()\n", 5, false},
		{"reader_not_a_store_target", boxHead + "def run():\n    box = Box('constant')\n    box.url\n    source()\n    box.read()\n", 5, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%+v want %v", result, test.want)
			}
		})
	}
}

func TestFieldFlowCrossesModulesAndStaysContextFree(tester *testing.T) {
	files := []sourceFile{
		{"pkg/models.py", "class Request:\n    def __init__(self, url):\n        self.url = url\n"},
		{"pkg/send.py", "def deliver(request):\n    sink(request.url)\n"},
		{"app.py", "from pkg.models import Request\nfrom pkg.send import deliver\n" +
			"def tainted():\n    deliver(Request(source()))\n" +
			"def safe():\n    deliver(Request('constant'))\n"},
	}
	store, _ := analyzeTree(tester, files)
	first, end := store.NodeRange(schema.Call)
	var sources []schema.NodeID
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == "source" {
			sources = append(sources, node)
		}
	}
	if len(sources) != 1 {
		tester.Fatalf("sources=%v", sources)
	}
	result := flow(tester, store, sources[0], sinkArgument(tester, store, 2))
	if len(result.Paths) == 0 {
		tester.Fatalf("no path across the field write: %+v", result)
	}
	for _, path := range result.Paths {
		for _, node := range path.Nodes {
			if strings.Contains(store.String(node, schema.Filename), "safe") {
				tester.Fatalf("path leaves the analyzed call chain: %+v", path)
			}
		}
	}
}

// A field read inside a callee is reached with a call frame on the traversal
// stack. The write happened in an unrelated call context, so the traversal has
// to drop that frame when it crosses the heap edge, or it could never bind the
// constructor parameter to its caller.
func TestHeapEdgeDropsTheCallContext(tester *testing.T) {
	code := boxHead + "def get(box):\n    return box.url\n" +
		"def run():\n    box = Box(source())\n    sink(get(box))\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	if result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 10)); len(result.Paths) == 0 {
		tester.Fatalf("no path through a read inside a callee: %+v", result)
	}
}

func TestHeapEdgesAreCountedAndMarked(tester *testing.T) {
	store, report := analyzeTree(tester, []sourceFile{{"sample.py", boxHead + "def run():\n    Box(source()).read()\n"}})
	if report.HeapFieldsLinked != 1 || report.HeapFieldsSkipped != 0 {
		tester.Fatalf("report=%+v", report)
	}
	marked := 0
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		cursor := store.Out(node, schema.ReachingDef)
		for cursor.Next() {
			if passes.IsHeapEdge(store.InternedString(cursor.Property())) {
				marked++
			}
		}
	}
	if marked == 0 {
		tester.Fatal("no REACHING_DEF edge carries the heap marker")
	}
}
