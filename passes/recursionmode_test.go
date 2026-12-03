//go:build cgo

package passes_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query/taint"
)

func flowWith(tester testing.TB, store *graph.Graph, source, sink schema.NodeID, options taint.Options) (taint.Result, error) {
	tester.Helper()
	return taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{source}, options)
}

var recursionModes = map[string]taint.RecursionMode{"groups": taint.RecursionGroups, "self": taint.RecursionSelf, "none": taint.RecursionNone}

// Whatever the mode, a flow that goes through a recursive call is found: the
// modes differ in how many call contexts the search keeps apart, not in reach.
func TestEveryRecursionModeFindsTheRecursiveFlows(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"argument_forwarded", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    sink(value)\ndef run():\n    walk(source(), 3)\n", 4, true},
		{"arguments_swapped", "def walk(a, b, n):\n    if n:\n        return walk(b, a, n - 1)\n    sink(a)\ndef run():\n    walk('x', source(), 3)\n", 4, true},
		{"mutual_recursion", "def ping(value, n):\n    if n:\n        return pong(value, n - 1)\n    sink(value)\ndef pong(value, n):\n    return ping(value, n)\ndef run():\n    ping(source(), 2)\n", 4, true},
		{"result_of_the_recursion", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    return value\ndef run():\n    sink(walk(source(), 3))\n", 6, true},
		{"constant_stays_clean", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    return value\ndef run():\n    data = source()\n    sink(walk('constant', 3))\n", 7, false},
		{"mutual_recursion_does_not_leak_between_callers", "def ping(value, n):\n    if n:\n        return pong(value, n - 1)\n    return value\ndef pong(value, n):\n    return ping(value, n)\ndef first():\n    return ping(source(), 2)\ndef second():\n    sink(pong('constant', 2))\n", 10, false},
		{"mutual_recursion_reaches_its_own_caller", "def ping(value, n):\n    if n:\n        return pong(value, n - 1)\n    return value\ndef pong(value, n):\n    return ping(value, n)\ndef first():\n    sink(ping(source(), 2))\ndef second():\n    return pong('constant', 2)\n", 8, true},
		{"another_caller_does_not_leak_into_the_result", "def walk(value, n):\n    if n:\n        return walk(value, n - 1)\n    return value\ndef first():\n    return walk(source(), 2)\ndef second():\n    sink(walk('constant', 2))\n", 8, false},
	} {
		for name, mode := range recursionModes {
			tester.Run(test.name+"/"+name, func(tester *testing.T) {
				store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
				result, err := flowWith(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine), taint.Options{Recursion: mode})
				if err != nil {
					tester.Fatal(err)
				}
				if (len(result.Paths) > 0) != test.want {
					tester.Fatalf("paths=%d want %v truncated=%v %v", len(result.Paths), test.want, result.Truncated, result.Reasons)
				}
			})
		}
	}
}

// recursive builds a function that calls itself from several places and whose
// result reaches the sink. A mutual variant spreads the calls over two functions.
func recursive(sites int, mutual bool) string {
	var code strings.Builder
	callee := "walk"
	if mutual {
		callee = "other"
	}
	code.WriteString("def walk(value, n):\n")
	for i := 0; i < sites; i++ {
		fmt.Fprintf(&code, "    if n == %d:\n        return %s(value, n - 1)\n", i, callee)
	}
	code.WriteString("    return value\n")
	if mutual {
		code.WriteString("def other(value, n):\n")
		for i := 0; i < sites; i++ {
			fmt.Fprintf(&code, "    if n == %d:\n        return walk(value, n - 1)\n", i)
		}
		code.WriteString("    return value\n")
	}
	code.WriteString("def run():\n    data = source()\n    sink(walk('constant', 3))\n")
	return code.String()
}

func TestRecursionModesDifferInHowManyContextsTheyKeep(tester *testing.T) {
	visited := func(code string, mode taint.RecursionMode) (int, bool) {
		store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
		lines := strings.Count(code, "\n")
		result, err := flowWith(tester, store, lastCall(store, "source"), sinkArgument(tester, store, uint32(lines)), taint.Options{Recursion: mode})
		if err != nil {
			tester.Fatal(err)
		}
		return result.Visited, result.Truncated
	}
	direct := recursive(5, false)
	groups, groupsTruncated := visited(direct, taint.RecursionGroups)
	self, selfTruncated := visited(direct, taint.RecursionSelf)
	none, noneTruncated := visited(direct, taint.RecursionNone)
	if groupsTruncated || selfTruncated || !noneTruncated || groups != self || none <= groups {
		tester.Fatalf("direct: groups=%d/%v self=%d/%v none=%d/%v", groups, groupsTruncated, self, selfTruncated, none, noneTruncated)
	}
	mutual := recursive(4, true)
	groups, groupsTruncated = visited(mutual, taint.RecursionGroups)
	self, selfTruncated = visited(mutual, taint.RecursionSelf)
	if groupsTruncated || self <= groups {
		tester.Fatalf("mutual: groups=%d/%v self=%d/%v: collapsing a group must cost fewer states than keeping its contexts apart", groups, groupsTruncated, self, selfTruncated)
	}
}

func TestInvalidRecursionModeIsRejected(tester *testing.T) {
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", "def run():\n    sink(source())\n"}})
	if _, err := flowWith(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 2), taint.Options{Recursion: taint.RecursionMode(9)}); err == nil {
		tester.Fatal("an unknown recursion mode was accepted")
	}
}
