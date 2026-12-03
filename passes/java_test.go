//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/java"
	"goern/passes"
)

func analyzeJava(tester testing.TB, files []sourceFile) (*graph.Graph, passes.Report) {
	tester.Helper()
	return analyzeJavaWith(tester, files, passes.Options{})
}

func analyzeJavaWith(tester testing.TB, files []sourceFile, options passes.Options) (*graph.Graph, passes.Report) {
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
	base, _, err := java.Parse(context.Background(), root, frontend.Options{Workers: 2})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store, report
}

// analyzeJavaCase analyzes one program of a table as the class Case.
func analyzeJavaCase(tester testing.TB, code string) (*graph.Graph, passes.Report) {
	tester.Helper()
	return analyzeJava(tester, []sourceFile{{"Case.java", javaClass("Case", code)}})
}

func TestJavaDataFlow(tester *testing.T) {
	for _, test := range javaCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeJavaCase(tester, test.code)
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want flow=%v", len(result.Paths), test.want)
			}
		})
	}
}
