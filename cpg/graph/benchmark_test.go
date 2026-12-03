package graph_test

import (
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/workload"
)

var benchmarkSum uint64

func BenchmarkBuild100K(basis *testing.B) { benchmarkBuild(basis, 100000) }

func BenchmarkBuildMillionNodesFiveMillionEdges(basis *testing.B) { benchmarkBuild(basis, 1000000) }

func benchmarkBuild(basis *testing.B, nodes uint32) {
	basis.ReportAllocs()
	for i := 0; i < basis.N; i++ {
		store, err := workload.Build(nodes)
		if err != nil {
			basis.Fatal(err)
		}
		stats := store.Stats()
		basis.ReportMetric(float64(stats.StorageBytes)/float64(nodes), "store-B/node")
		if stats.Nodes != nodes || stats.Edges != nodes*5 {
			basis.Fatal("invalid workload")
		}
		if err := store.Close(); err != nil {
			basis.Fatal(err)
		}
	}
}

func BenchmarkNeighbors(basis *testing.B) {
	store, err := workload.Build(10000)
	if err != nil {
		basis.Fatal(err)
	}
	defer store.Close()
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		cursor := store.Out(schema.NodeID(i%10000+1), schema.ReachingDef)
		for cursor.Next() {
			benchmarkSum += uint64(cursor.Node())
		}
	}
}

func BenchmarkStringLookup(basis *testing.B) {
	store, err := workload.Build(10000)
	if err != nil {
		basis.Fatal(err)
	}
	defer store.Close()
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		benchmarkSum += uint64(len(store.String(schema.NodeID(i%10000+1), schema.Name)))
	}
}

func BenchmarkSave100K(basis *testing.B) {
	store, err := workload.Build(100000)
	if err != nil {
		basis.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(basis.TempDir(), "benchmark.cpg")
	basis.SetBytes(int64(store.Stats().StorageBytes))
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		if err := store.Save(path); err != nil {
			basis.Fatal(err)
		}
	}
}

func BenchmarkOpen100K(basis *testing.B) {
	store, err := workload.Build(100000)
	if err != nil {
		basis.Fatal(err)
	}
	path := filepath.Join(basis.TempDir(), "benchmark.cpg")
	if err := store.Save(path); err != nil {
		basis.Fatal(err)
	}
	size := store.Stats().StorageBytes
	_ = store.Close()
	basis.SetBytes(int64(size))
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		mapped, err := graph.Open(path)
		if err != nil {
			basis.Fatal(err)
		}
		benchmarkSum += uint64(mapped.NodeCount())
		if err := mapped.Close(); err != nil {
			basis.Fatal(err)
		}
	}
}
