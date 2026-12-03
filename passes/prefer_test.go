//go:build cgo

package passes_test

import "testing"

// The search returns the path with the fewest assumed argument hops, then the
// shortest, so a short route that rests on Joern's call-site assumption never
// hides a longer route made of modeled flows.
func TestSearchPrefersPathsWithFewerAssumedHops(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		hops       int
	}{
		{"exact_route_beats_a_shorter_assumed_route", "def run():\n    data = source()\n    box = []\n    box.frobnicate(data)\n" +
			"    longer = data\n    longer2 = longer\n    box = box + longer2\n    sink(box)\n", 8, 0},
		{"assumed_route_when_it_is_the_only_one", "def run():\n    data = source()\n    box = []\n    box.frobnicate(data)\n    sink(box)\n", 5, 1},
		{"fewest_hops_among_assumed_routes", "def run():\n    data = source()\n    box = []\n    other = []\n    box.frobnicate(data)\n" +
			"    other.frobnicate(box)\n    box = box + other\n    sink(box)\n", 8, 1},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if len(result.Paths) == 0 {
				tester.Fatal("no path")
			}
			if hops := len(result.Paths[0].ArgumentFlows); hops != test.hops {
				tester.Fatalf("hops=%d want %d", hops, test.hops)
			}
		})
	}
}
