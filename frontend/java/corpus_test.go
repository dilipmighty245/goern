//go:build cgo

package java

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"goern/cpg/schema"
)

// TestCorpus parses a directory of Java sources named by GOERN_JAVA_CORPUS and
// optionally saves the graph to GOERN_JAVA_GRAPH, for `go run ./evaluation/compare/unknowns`.
// It is skipped when the variable is unset.
func TestCorpus(tester *testing.T) {
	dir := os.Getenv("GOERN_JAVA_CORPUS")
	if dir == "" {
		tester.Skip("GOERN_JAVA_CORPUS is not set")
	}
	started := time.Now()
	store, report, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	tester.Logf("%d files, %d bytes, %d nodes in %v", len(report.Files), report.Bytes, store.NodeCount(), time.Since(started))
	checkInvariants(tester, store)
	counts := map[schema.NodeKind]int{}
	calls, unresolved, operators, untyped, identifiers := 0, 0, 0, 0, 0
	for id := schema.NodeID(1); id <= schema.NodeID(store.NodeCount()); id++ {
		kind := store.NodeKind(id)
		counts[kind]++
		switch kind {
		case schema.Call:
			name := store.String(id, schema.MethodFullName)
			switch {
			case strings.HasPrefix(name, "<operator>."):
				operators++
			case strings.Contains(name, "<unresolvedNamespace>") || strings.Contains(name, "<unresolvedSignature>"):
				calls++
				unresolved++
			default:
				calls++
			}
		case schema.Identifier:
			identifiers++
			if store.String(id, schema.TypeFullName) == "ANY" {
				untyped++
			}
		}
	}
	tester.Logf("nodes by kind %v", counts)
	tester.Logf("method calls %d (%d with an unresolved namespace or signature), operator calls %d, identifiers %d (%d typed ANY)",
		calls, unresolved, operators, identifiers, untyped)
	if path := os.Getenv("GOERN_JAVA_GRAPH"); path != "" {
		if err := store.Save(path); err != nil {
			tester.Fatal(err)
		}
	}
}
