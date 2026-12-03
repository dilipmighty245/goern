//go:build cgo

package passes_test

import (
	"strings"
	"testing"
)

func TestRecursiveCallsKeepTheFlowThroughTheRecursion(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"argument_forwarded", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    sink(value)\n" +
			"def run():\n    walk(source(), 3)\n", 4, true},
		{"arguments_swapped_by_the_recursion", "def walk(a, b, n):\n    if n:\n        return walk(b, a, n - 1)\n    sink(a)\n" +
			"def run():\n    walk('x', source(), 3)\n", 4, true},
		{"mutual_recursion_entered_at_the_sink_side", "def ping(value, n):\n    if n:\n        return pong(value, n - 1)\n    sink(value)\n" +
			"def pong(value, n):\n    return ping(value, n)\n" +
			"def run():\n    ping(source(), 2)\n", 4, true},
		{"mutual_recursion_entered_at_the_other_side", "def ping(value, n):\n    if n:\n        return pong(value, n - 1)\n    sink(value)\n" +
			"def pong(value, n):\n    return ping(value, n)\n" +
			"def run():\n    pong(source(), 2)\n", 4, true},
		{"constant_stays_clean", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    sink(value)\n" +
			"def run():\n    data = source()\n    walk('constant', 3)\n", 4, false},
		{"result_of_the_recursion", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    return value\n" +
			"def run():\n    sink(walk(source(), 3))\n", 6, true},
		{"result_of_the_recursion_stays_clean", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    return value\n" +
			"def run():\n    data = source()\n    sink(walk('constant', 3))\n", 7, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

// Every recursive call site used to add a context per level, so a function with
// several of them used up the state budget while the flow itself is tiny.
func TestManyRecursiveCallSitesDoNotExhaustTheStateBudget(tester *testing.T) {
	var code strings.Builder
	code.WriteString("def walk(value, n):\n")
	for i := 0; i < 5; i++ {
		code.WriteString("    if n == " + string(rune('0'+i)) + ":\n        return walk(value, n - 1)\n")
	}
	code.WriteString("    return value\ndef run():\n    data = source()\n    sink(walk('constant', 3))\n")
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code.String()}})
	result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 15))
	if result.Truncated || len(result.Paths) != 0 {
		tester.Fatalf("truncated=%v reasons=%v visited=%d paths=%d", result.Truncated, result.Reasons, result.Visited, len(result.Paths))
	}
	if result.Visited > 200 {
		tester.Fatalf("recursion multiplied the search: %d states", result.Visited)
	}
}
