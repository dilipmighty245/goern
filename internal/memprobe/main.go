// Command memprobe measures a synthetic graph in an isolated process. Use an
// operating system RSS tool around the compiled executable, not around go run.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"goern/cpg/graph"
	"goern/frontend/python"
	"goern/internal/workload"
	"goern/passes"
	"goern/scan"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "build", "build, write, mmap or python")
	source := flag.String("source", "", "Python source root for python mode")
	iterations := flag.Int("iterations", 1, "Number of Python parse/enrich cycles")
	workers := flag.Int("workers", 4, "Python parsing workers")
	scanEnabled := flag.Bool("scan", false, "Run the built-in Python candidate scan after parsing/enrichment")
	nodes := flag.Uint("nodes", 1000000, "synthetic nodes; five edges per node")
	path := flag.String("file", "", "CPG file for write or mmap")
	maxRSS := flag.Uint64("max-rss", 150000000, "peak RSS limit in bytes; zero disables enforcement")
	flag.Parse()
	if *nodes == 0 || uint64(*nodes) > 100000000 {
		return fmt.Errorf("invalid node count")
	}
	started := time.Now()
	var store *graph.Graph
	var err error
	switch *mode {
	case "build", "write":
		store, err = workload.Build(uint32(*nodes))
	case "mmap":
		store, err = graph.Open(*path)
	case "python":
		if *source == "" || *iterations < 1 || *iterations > 1000 {
			return fmt.Errorf("python mode requires -source and 1..1000 iterations")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		for i := 0; i < *iterations; i++ {
			if store != nil {
				store.Close()
				store = nil
			}
			store, _, err = python.Parse(ctx, *source, python.Options{Workers: *workers})
			if err != nil {
				return err
			}
			enriched, _, failure := passes.Run(ctx, store, passes.Options{})
			if failure != nil {
				store.Close()
				return failure
			}
			store = enriched
		}
	default:
		return fmt.Errorf("unknown mode %q", *mode)
	}
	if err != nil {
		return err
	}
	defer store.Close()
	candidates := 0
	if *scanEnabled {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		report, err := scan.Run(ctx, store, scan.Options{})
		if err != nil {
			return err
		}
		candidates = len(report.Findings)
	}
	if *mode == "write" {
		if *path == "" {
			return fmt.Errorf("write requires -file")
		}
		if err := store.Save(*path); err != nil {
			return err
		}
	}
	checksum := workload.Touch(store)
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	peak, err := peakRSS()
	if err != nil {
		return err
	}
	result := struct {
		Mode       string
		Elapsed    string
		Checksum   uint64
		HeapAlloc  uint64
		HeapInuse  uint64
		PeakRSS    uint64
		Graph      graph.Stats
		Candidates int `json:"candidates,omitempty"`
	}{*mode, time.Since(started).String(), checksum, memory.HeapAlloc, memory.HeapInuse, peak, store.Stats(), candidates}
	runtime.KeepAlive(store)
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	if *maxRSS > 0 && (peak == 0 || peak > *maxRSS) {
		return fmt.Errorf("peak RSS %d exceeds limit %d (zero means unsupported)", peak, *maxRSS)
	}
	return nil
}
