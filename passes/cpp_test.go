//go:build cgo

package passes_test

import "testing"

func TestCppDataFlow(tester *testing.T) {
	for _, test := range cppCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, []sourceFile{{"sample.cpp", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}
