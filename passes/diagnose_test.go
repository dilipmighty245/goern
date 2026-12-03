//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/schema"
	"goern/frontend/python"
	"goern/passes"
)

func diagnose(tester *testing.T, code string) map[string]passes.ParameterDiagnosis {
	tester.Helper()
	root := tester.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.py"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), root, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	found := make(map[string]passes.ParameterDiagnosis)
	store, _, err := passes.Run(context.Background(), base, passes.Options{Diagnose: func(diagnosis passes.ParameterDiagnosis) {
		found[diagnosis.Method[len("sample.py:<module>."):]+"."+diagnosis.Parameter] = diagnosis
	}})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	store.Close()
	return found
}

func TestParameterDiagnosisNamesTheBlocker(tester *testing.T) {
	for _, test := range []struct {
		name, code, key, reason string
		line                    uint32
	}{
		{"variadic", "def f(*items):\n    pass\nf(1)\n", "f.items", passes.BlockVariadic, 0},
		{"escapes", "def f(x):\n    pass\ng = f\nf(1)\n", "f.x", passes.BlockEscapes, 0},
		{"decorated", "@wrap\ndef f(x):\n    pass\nf(1)\n", "f.x", passes.BlockDecorated, 0},
		{"unresolved_call", "class A:\n    pass\ndef f(x):\n    pass\nf(A())\nthing.f(1)\n", "f.x", passes.BlockUnresolvedCall, 6},
		{"unbound", "def f(x):\n    pass\nf()\n", "f.x", passes.BlockUnbound, 3},
		{"unknown_argument", "def f(x):\n    pass\nf(make())\n", "f.x", passes.BlockArgument, 3},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			diagnosis, ok := diagnose(tester, test.code)[test.key]
			if !ok || diagnosis.Reason != test.reason {
				tester.Fatalf("diagnosis=%+v ok=%v want reason %s", diagnosis, ok, test.reason)
			}
			if test.line != 0 && (diagnosis.Call == nil || diagnosis.Call.Line != test.line) {
				tester.Fatalf("call=%+v want line %d", diagnosis.Call, test.line)
			}
		})
	}
}

func TestParameterDiagnosisFollowsTheArgumentThroughParameters(tester *testing.T) {
	code := "class A:\n    pass\ndef inner(x):\n    pass\ndef outer(y):\n    inner(y)\nouter(A())\nthing.outer(2)\n"
	found := diagnose(tester, code)
	inner := found["inner.x"]
	if inner.Reason != passes.BlockArgument || inner.Cause == nil || inner.Cause.Parameter != "y" ||
		inner.Cause.Reason != passes.BlockUnresolvedCall {
		tester.Fatalf("inner=%+v cause=%+v", inner, inner.Cause)
	}
}

func TestTypedParametersAreNotDiagnosed(tester *testing.T) {
	code := "class A:\n    pass\ndef f(x):\n    pass\nf(A())\n"
	if found := diagnose(tester, code); len(found) != 0 {
		tester.Fatalf("diagnosed %v", found)
	}
}

// A local variable or parameter that shares a method's name reads that
// variable; only a use that can denote the method makes it escape.
func TestVariablesNamedLikeAMethodDoNotMakeItEscape(tester *testing.T) {
	const head = "class Handler:\n    def send(self):\n        pass\nclass Client:\n    def run(self, item):\n        item.send()\n" +
		"    def helper(self, item):\n        self.run(item)\nHANDLER = Handler()\n"
	for _, test := range []struct {
		name, tail string
		want       bool
	}{
		{"parameter_with_the_name", "def make(helper):\n    return helper\nClient().helper(Handler())\n", true},
		{"local_with_the_name", "def make():\n    helper = 1\n    return helper\nClient().helper(Handler())\n", true},
		{"method_read_as_a_value", "callback = Client().helper\nClient().helper(Handler())\n", false},
		{"function_named_like_the_method_read", "def helper():\n    pass\nalias = helper\nClient().helper(Handler())\n", false},
		{"method_read_through_the_parameter_name_stays_escaping", "def make(x):\n    return x.helper\nClient().helper(Handler())\n", false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", head + test.tail}})
			targets := callTargets(store, lastCall(store, "send"))
			if test.want != (len(targets) == 1) {
				tester.Fatalf("targets=%v want resolved=%v", targets, test.want)
			}
			_ = schema.Call
		})
	}
}
