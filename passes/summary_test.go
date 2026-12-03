//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/frontend/python"
	"goern/passes"
	"goern/semantics"
)

func analyzeWith(tester *testing.T, code string, options passes.Options) (sink func(line uint32) int, hops func(line uint32) int) {
	tester.Helper()
	root := tester.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.py"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), root, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	paths := func(line uint32) int {
		return len(flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, line)).Paths)
	}
	hopCount := func(line uint32) int {
		result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, line))
		if len(result.Paths) == 0 {
			return -1
		}
		return len(result.Paths[0].ArgumentFlows)
	}
	return paths, hopCount
}

// Container mutators of unresolved method calls are summarized by name, so what a
// path crosses is a modeled flow, not the assumption that every argument may have
// been stored into every other.
func TestBuiltInMutatorsReplaceTheArgumentAssumption(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
		hops       int
	}{
		{"append_taints_the_receiver_by_contract", "def run(items):\n    items.append(source())\n    sink(items)\n", 3, true, 0},
		{"unknown_method_keeps_the_assumption", "def run(items):\n    items.frobnicate(source())\n    sink(items)\n", 3, true, 1},
		{"extend_update_add_and_friends", "def run(items):\n    items.extend(source())\n    sink(items)\n", 3, true, 0},
		{"keyword_argument_of_update", "def run(table):\n    table.update(key=source())\n    sink(table)\n", 3, true, 0},
		{"insert_stores_only_the_value", "def run(items):\n    items.insert(0, source())\n    sink(items)\n", 3, true, 0},
		{"insert_position_is_not_stored", "def run(items):\n    items.insert(source(), 'x')\n    sink(items)\n", 3, false, 0},
		{"mutators_return_nothing", "def run(items):\n    result = items.append(source())\n    sink(result)\n", 3, false, 0},
		{"a_constant_adds_nothing", "def run(items):\n    data = source()\n    items.append('constant')\n    sink(items)\n", 4, false, 0},
		{"the_receiver_does_not_flow_back_into_the_value", "def run(other):\n    items = source()\n    items.append(other)\n    sink(other)\n", 4, false, 0},
		{"unknown_method_flows_both_ways", "def run(other):\n    items = source()\n    items.frobnicate(other)\n    sink(other)\n", 4, true, 1},
		{"setdefault_returns_the_stored_value", "def run(table):\n    value = table.setdefault('k', source())\n    sink(value)\n", 3, true, 0},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			paths, hops := analyzeWith(tester, test.code, passes.Options{})
			if (paths(test.sinkLine) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", paths(test.sinkLine), test.want)
			}
			if test.want && hops(test.sinkLine) != test.hops {
				tester.Fatalf("hops=%d want %d", hops(test.sinkLine), test.hops)
			}
		})
	}
}

func TestMutatorSummariesNeverOverrideAnalyzedCodeOrRules(tester *testing.T) {
	const own = "class Log:\n    def append(self, value):\n        pass\n"
	paths, _ := analyzeWith(tester, own+"def run():\n    log = Log()\n    log.append(source())\n    sink(log)\n", passes.Options{})
	if paths(7) != 0 {
		tester.Fatal("a resolved method named like a mutator was summarized by name")
	}
	rules, err := semantics.Load(strings.NewReader(`{"version":1,"functions":[{"name":"append","flows":[]}]}`), "json")
	if err != nil {
		tester.Fatal(err)
	}
	paths, _ = analyzeWith(tester, "def run(items):\n    items.append(source())\n    sink(items)\n", passes.Options{Semantics: rules})
	if paths(3) != 0 {
		tester.Fatal("a loaded rule did not take precedence over the built-in summary")
	}
	paths, hops := analyzeWith(tester, "def run(items):\n    items.append(source())\n    sink(items)\n", passes.Options{NoDefaultSemantics: true})
	if paths(3) == 0 || hops(3) != 1 {
		tester.Fatal("disabling the built-in summaries must restore the argument assumption")
	}
}

// Strict mode drops Joern's assumption for unresolved calls that no summary
// describes, and keeps what the summaries and the callees' out-parameters model.
func TestNoArgumentAssumptionKeepsModeledFlowsOnly(tester *testing.T) {
	strict := passes.Options{NoArgumentAssumption: true}
	paths, _ := analyzeWith(tester, "def run(items):\n    items.frobnicate(source())\n    sink(items)\n", strict)
	if paths(3) != 0 {
		tester.Fatal("an unmodeled call still stored its argument into the receiver")
	}
	paths, hops := analyzeWith(tester, "def run(items):\n    items.append(source())\n    sink(items)\n", strict)
	if paths(3) == 0 || hops(3) != 0 {
		tester.Fatal("a summarized mutator was lost")
	}
	paths, _ = analyzeWith(tester, "def fill(buffer):\n    buffer.append(source())\ndef run():\n    data = []\n    fill(data)\n    sink(data)\n", strict)
	if paths(6) == 0 {
		tester.Fatal("the out-parameter flow of a resolved callee was lost")
	}
	paths, _ = analyzeWith(tester, "def run(items):\n    result = items.frobnicate(source())\n    sink(result)\n", strict)
	if paths(3) == 0 {
		tester.Fatal("the argument to result flow of an unresolved call was lost")
	}
}
