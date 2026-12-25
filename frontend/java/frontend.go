// Package java lowers Java source through the shared deterministic ingestion
// pipeline, following the shape of Joern's javasrc2cpg: a NAMESPACE_BLOCK per
// package, TYPE_DECLs with MEMBERs and METHODs, <operator> calls, control
// structures and the javasrc2cpg lowering of enhanced for, object creation and
// lambdas. Tree-sitter parses with error recovery: a region that does not parse
// becomes an UNKNOWN node of parser type ERROR (or MISSING).
//
// There is no symbol solver. Joern resolves types with JavaParser's symbol
// solver; here a type name is resolved only through the file's own imports,
// its own type declarations, the package and java.lang, and anything else keeps
// its declared text. Method calls are resolved only to methods declared in the
// same file, by name and arity. See the package notes in types.go.
package java

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"goern/cpg/graph"
	"goern/frontend"
)

var ErrUnavailable = errors.New("Java parsing requires a CGo-enabled Goern build")

type Options = frontend.Options
type Report = frontend.Report

// Parse lowers the Java files below input (or the one file) into a base graph.
func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	if !Available() {
		return nil, Report{}, ErrUnavailable
	}
	return frontend.Parse(ctx, input, options, frontend.Frontend{
		Language: "JAVASRC", Extensions: []string{".java"}, Creator: astCreator{siblings: collectSiblings(input)},
	})
}

// astCreator lowers one file at a time. siblings maps a directory, relative to the input and with
// forward slashes, to the simple names of the classes of the .java files in it: the files of one
// directory are taken to be one package, whose classes a file cannot otherwise see.
type astCreator struct {
	siblings map[string]map[string]struct{}
}

func (creator astCreator) Lower(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	return lowerFile(ctx, filename, source, output, creator.siblings[path.Dir(filename)])
}

// collectSiblings lists the .java files below a directory input by directory. It reads names only.
func collectSiblings(input string) map[string]map[string]struct{} {
	info, err := os.Stat(input)
	if err != nil || !info.IsDir() {
		return nil
	}
	siblings := make(map[string]map[string]struct{})
	_ = filepath.WalkDir(input, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(name, ".java") {
			return nil
		}
		relative, err := filepath.Rel(input, name)
		if err != nil {
			return nil
		}
		directory := path.Dir(filepath.ToSlash(relative))
		if siblings[directory] == nil {
			siblings[directory] = make(map[string]struct{})
		}
		siblings[directory][strings.TrimSuffix(path.Base(filepath.ToSlash(relative)), ".java")] = struct{}{}
		return nil
	})
	return siblings
}
