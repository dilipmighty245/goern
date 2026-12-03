//go:build cgo

package passes_test

import (
	"testing"

	"goern/cpg/schema"
	"goern/passes"
)

const inheritedBase = `class Base:
    def __init__(self, url):
        self.url = url
    def send(self, url):
        sink(url)
`

func TestInheritedMethodsResolve(tester *testing.T) {
	for _, test := range []struct {
		name, code, want string
	}{
		{"direct_child", inheritedBase + "class Child(Base):\n    pass\ndef run():\n    Child(1).send(source())\n", "sample.py:<module>.Base.send"},
		{"two_levels", inheritedBase + "class Child(Base):\n    pass\nclass Leaf(Child):\n    pass\ndef run():\n    Leaf(1).send(source())\n", "sample.py:<module>.Base.send"},
		{"override_wins", inheritedBase + "class Child(Base):\n    def send(self, url):\n        return 0\ndef run():\n    Child(1).send(source())\n", "sample.py:<module>.Child.send"},
		{"self_call", inheritedBase + "class Child(Base):\n    def go(self, url):\n        self.send(url)\ndef run():\n    Child(1).go(source())\n", "sample.py:<module>.Base.send"},
		{"unresolved_base_after", inheritedBase + "class Child(Base, External):\n    pass\ndef run():\n    Child(1).send(source())\n", "sample.py:<module>.Base.send"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			targets := callTargets(store, lastCall(store, "send"))
			if len(targets) != 1 || targets[0] != test.want {
				tester.Fatalf("targets=%v want %s", targets, test.want)
			}
		})
	}
}

func TestInheritedLookupStaysUnresolvedWithoutProof(tester *testing.T) {
	for _, test := range []struct{ name, code string }{
		{"unresolved_base_first", inheritedBase + "class Child(External, Base):\n    pass\ndef run():\n    Child(1).send(source())\n"},
		{"ambiguous_base_name", inheritedBase + "class Other:\n    pass\nclass Base:\n    pass\nclass Child(Base):\n    pass\ndef run():\n    Child(1).send(source())\n"},
		{"missing_everywhere", "class Base:\n    pass\nclass Child(Base):\n    pass\ndef run():\n    Child().send(source())\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			call := lastCall(store, "send")
			if targets := callTargets(store, call); len(targets) != 0 {
				tester.Fatalf("resolved without proof: %v", targets)
			}
			if store.Byte(call, schema.Flags)&passes.UnknownCall == 0 {
				tester.Fatal("unresolved call is not marked uncertain")
			}
		})
	}
}

func TestInheritedMethodCarriesTaintAndKeepsSafeCallersClean(tester *testing.T) {
	code := inheritedBase + "class Child(Base):\n    pass\ndef tainted():\n    Child(1).send(source())\ndef safe():\n    source()\n    Child(1).send('constant')\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	for _, test := range []struct {
		name   string
		source uint32
		want   bool
	}{{"tainted", 9, true}, {"safe", 11, false}} {
		result := flow(tester, store, find(tester, store, schema.Call, "source", test.source), sinkArgument(tester, store, 5))
		if (len(result.Paths) > 0) != test.want {
			tester.Fatalf("%s: paths=%+v want %v", test.name, result, test.want)
		}
	}
}
