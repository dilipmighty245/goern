//go:build cgo

package passes_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/frontend/python"
	"goern/passes"
)

func analyzeCapped(tester *testing.T, code string, options passes.Options) (*graph.Graph, passes.Report, error) {
	tester.Helper()
	root := tester.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.py"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), root, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		return nil, report, err
	}
	tester.Cleanup(func() { store.Close() })
	return store, report, nil
}

// classes returns n unrelated classes C0..C(n-1) that each define send.
func classes(n int) string {
	var code strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&code, "class C%d:\n    def send(self, url):\n        sink(url)\n", i)
	}
	return code.String()
}

// union builds a receiver that may be any of n classes.
func union(n int) string {
	var code strings.Builder
	code.WriteString(classes(n))
	code.WriteString("def run(flag):\n    if flag == 0:\n        obj = C0()\n")
	for i := 1; i < n; i++ {
		fmt.Fprintf(&code, "    elif flag == %d:\n        obj = C%d()\n", i, i)
	}
	code.WriteString("    obj.send(source())\n")
	return code.String()
}

func TestCandidateCapIsMeasuredAndConfigurable(tester *testing.T) {
	store, report, err := analyzeCapped(tester, union(9), passes.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	requireUnresolved(tester, store, lastCall(store, "send"))
	if report.CandidateCapHits == 0 || report.LargestDroppedUnion != 9 {
		tester.Fatalf("cap hits=%d largest=%d", report.CandidateCapHits, report.LargestDroppedUnion)
	}
	store, report, err = analyzeCapped(tester, union(9), passes.Options{MaxCandidates: 9})
	if err != nil {
		tester.Fatal(err)
	}
	if got := len(sortedTargets(store, lastCall(store, "send"))); got != 9 || report.CandidateCapHits != 0 {
		tester.Fatalf("targets=%d cap hits=%d", got, report.CandidateCapHits)
	}
	// The edge count of a call never exceeds the cap, whatever it is.
	if report.CallEdges > 9 {
		tester.Fatalf("call edges=%d", report.CallEdges)
	}
	_, report, err = analyzeCapped(tester, union(8), passes.Options{})
	if err != nil || report.CandidateCapHits != 0 {
		tester.Fatalf("a union of exactly the cap must not count as a hit: err=%v hits=%d", err, report.CandidateCapHits)
	}
}

func TestCandidateCapBounds(tester *testing.T) {
	for _, bad := range []int{-1, 65, 1000} {
		if _, _, err := analyzeCapped(tester, "x = 1\n", passes.Options{MaxCandidates: bad}); err == nil {
			tester.Fatalf("MaxCandidates=%d accepted", bad)
		}
	}
	if _, _, err := analyzeCapped(tester, "x = 1\n", passes.Options{MaxCandidates: 64}); err != nil {
		tester.Fatal(err)
	}
}

// self.run() may run any override in a subclass. When there are more overriding
// methods than the cap the call is left unresolved: it must not be resolved to
// the one method of the enclosing class as if there were no other.
func TestSelfCallsWithTooManyOverridesStayUnresolved(tester *testing.T) {
	build := func(subclasses int) string {
		var code strings.Builder
		code.WriteString("class Base:\n    def hook(self):\n        return 0\n    def run(self):\n        self.hook()\n")
		for i := 0; i < subclasses; i++ {
			fmt.Fprintf(&code, "class Sub%d(Base):\n    def hook(self):\n        return %d\n", i, i+1)
		}
		return code.String()
	}
	store, report, err := analyzeCapped(tester, build(10), passes.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	requireUnresolved(tester, store, lastCall(store, "hook"))
	if report.SelfCallOverflows == 0 {
		tester.Fatal("overflow not counted")
	}
	store, report, err = analyzeCapped(tester, build(10), passes.Options{MaxCandidates: 16})
	if err != nil {
		tester.Fatal(err)
	}
	if got := len(sortedTargets(store, lastCall(store, "hook"))); got != 11 || report.SelfCallOverflows != 0 {
		tester.Fatalf("targets=%d overflows=%d", got, report.SelfCallOverflows)
	}
	store, _, err = analyzeCapped(tester, build(3), passes.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	if got := len(sortedTargets(store, lastCall(store, "hook"))); got != 4 {
		tester.Fatalf("a hierarchy within the cap must resolve to every override, got %d", got)
	}
}
