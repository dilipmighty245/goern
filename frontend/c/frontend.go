// Package c lowers C translation units through the shared deterministic
// ingestion pipeline, following the shape of Joern's c2cpg: methods with
// parameters, locals, blocks, <operator> calls and control structures.
//
// Each file is preprocessed first (package preprocess): macros are expanded,
// conditional compilation is evaluated, and headers are read for the macros they
// define, found through -I directories, the project and, optionally, the C
// compiler's system include directories. As in c2cpg, the inactive branches of
// conditional compilation are kept unless defines or a compilation database are
// given. Tree-sitter then parses the result with error recovery: a region that
// still does not parse becomes an UNKNOWN node of parser type ERROR, which the
// overlay report counts. See docs/c-analysis.md for the extent of this frontend.
package c

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/c/preprocess"
)

var ErrUnavailable = errors.New("C parsing requires a CGo-enabled Goern build")

// Options are the shared ingestion options and the C preprocessor policy.
type Options struct {
	frontend.Options
	// NoPreprocessor parses the text as written, without macro expansion.
	NoPreprocessor bool
	// IncludeDirs are -I directories, relative to the input directory.
	IncludeDirs []string
	// SystemIncludeDirs are -isystem directories.
	SystemIncludeDirs []string
	// Defines are -D definitions: "NAME", "NAME=VALUE" or "NAME(a)=BODY".
	Defines []string
	// Undefines are -U names.
	Undefines []string
	// CompilationDatabase is the path of a compile_commands.json whose per-file
	// -D, -U, -I, -iquote and -isystem flags apply.
	CompilationDatabase string
	// DiscoverSystemIncludes asks the C compiler for its include directories.
	DiscoverSystemIncludes bool
	// Compiler is the compiler used for discovery; empty selects "cc".
	Compiler string
}

// Report is the shared ingestion report plus what the preprocessor did.
type Report struct {
	frontend.Report
	// Conditionals is "keep-inactive" or "evaluate": whether the inactive
	// branches of #if were kept in the parsed text.
	Conditionals string `json:"conditionals,omitempty"`
	// Preprocess totals the preprocessor's work; nil when it was disabled.
	Preprocess *preprocess.Stats `json:"preprocess,omitempty"`
	// UnresolvedIncludes are the include names that no directory or project file
	// matched, at most 200, most frequent first. Supplying -I for them can recover
	// the macros and types they define.
	UnresolvedIncludes []string `json:"unresolved_includes,omitempty"`
	// PreprocessFailures name the files that were parsed without preprocessing
	// because it exceeded a limit, at most 50.
	PreprocessFailures []string `json:"preprocess_failures,omitempty"`
	// PreprocessDiagnostics samples what the preprocessor tolerated (a malformed or
	// unbalanced directive, a recursive include), at most 50, ordered by file and line.
	PreprocessDiagnostics    []preprocess.Diagnostic `json:"preprocess_diagnostics,omitempty"`
	CompilationDatabaseFiles int                     `json:"compilation_database_files,omitempty"`
}

// Parse lowers the C files below input (or the one file) into a base graph.
func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	if !Available() {
		return nil, Report{}, ErrUnavailable
	}
	creator, err := newCreator(ctx, input, options)
	if err != nil {
		return nil, Report{}, err
	}
	store, report, err := frontend.Parse(ctx, input, options.Options, frontend.Frontend{
		Language: "NEWC", Extensions: append([]string{".c", ".h"}, cppExtensions...), Creator: creator,
	})
	if err != nil {
		return nil, Report{Report: report}, err
	}
	return store, creator.report(report), nil
}

// astCreator preprocesses and lowers one file at a time. It is safe for the
// pipeline's concurrent workers.
type astCreator struct {
	root     string
	pp       *preprocess.Preprocessor
	database *preprocess.CompilationDatabase
	keep     bool

	mu          sync.Mutex
	unresolved  map[string]int
	failures    []string
	diagnostics []preprocess.Diagnostic
}

func newCreator(ctx context.Context, input string, options Options) (*astCreator, error) {
	creator := &astCreator{unresolved: make(map[string]int)}
	if options.NoPreprocessor {
		return creator, nil
	}
	absolute, err := filepath.Abs(input)
	if err != nil {
		return nil, err
	}
	creator.root = absolute
	if info, err := os.Stat(absolute); err == nil && !info.IsDir() {
		creator.root = filepath.Dir(absolute)
	}
	config := preprocess.Config{
		Root: creator.root, IncludeDirs: options.IncludeDirs, SystemDirs: options.SystemIncludeDirs,
		Undefs: options.Undefines,
	}
	for _, define := range options.Defines {
		config.Defines = append(config.Defines, preprocess.ParseDefine(define))
	}
	if options.CompilationDatabase != "" {
		creator.database, err = preprocess.LoadCompilationDatabase(options.CompilationDatabase)
		if err != nil {
			return nil, fmt.Errorf("compilation database: %w", err)
		}
	}
	if options.DiscoverSystemIncludes {
		dirs, err := preprocess.DiscoverSystemIncludes(ctx, options.Compiler)
		if err != nil {
			return nil, fmt.Errorf("include auto-discovery: %w", err)
		}
		config.SystemDirs = append(config.SystemDirs, dirs...)
	}
	// c2cpg parses inactive code unless defines or a compilation database say
	// which configuration is meant.
	config.KeepInactive = creator.database == nil && len(options.Defines) == 0 && len(options.Undefines) == 0
	creator.keep = config.KeepInactive
	creator.pp = preprocess.New(config)
	return creator, nil
}

func (creator *astCreator) Lower(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	if creator.pp != nil {
		path := filepath.Join(creator.root, filepath.FromSlash(filename))
		result, err := creator.pp.Process(ctx, path, filename, source, creator.database.Lookup(path))
		switch {
		case err == nil:
			source = result.Text
			creator.note(result)
		case errors.Is(err, preprocess.ErrLimit):
			// Parse the text as written rather than lose the file.
			creator.fail(filename, err)
		default:
			return err
		}
	}
	return lowerFile(ctx, filename, source, output)
}

func (creator *astCreator) note(result preprocess.Result) {
	if len(result.Unresolved) == 0 && len(result.Diagnostics) == 0 {
		return
	}
	creator.mu.Lock()
	defer creator.mu.Unlock()
	for _, diagnostic := range result.Diagnostics {
		if len(creator.diagnostics) < 1000 {
			creator.diagnostics = append(creator.diagnostics, diagnostic)
		}
	}
	for _, name := range result.Unresolved {
		creator.unresolved[name]++
	}
}

func (creator *astCreator) fail(filename string, err error) {
	creator.mu.Lock()
	defer creator.mu.Unlock()
	if len(creator.failures) < 50 {
		creator.failures = append(creator.failures, fmt.Sprintf("%s: %v", filename, err))
	}
}

func (creator *astCreator) report(base frontend.Report) Report {
	report := Report{Report: base}
	if creator.pp == nil {
		return report
	}
	stats := creator.pp.Stats()
	report.Preprocess = &stats
	report.Conditionals = "evaluate"
	if creator.keep {
		report.Conditionals = "keep-inactive"
	}
	report.CompilationDatabaseFiles = creator.database.Len()
	creator.mu.Lock()
	defer creator.mu.Unlock()
	names := make([]string, 0, len(creator.unresolved))
	for name := range creator.unresolved {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if creator.unresolved[names[i]] != creator.unresolved[names[j]] {
			return creator.unresolved[names[i]] > creator.unresolved[names[j]]
		}
		return strings.Compare(names[i], names[j]) < 0
	})
	if len(names) > 200 {
		names = names[:200]
	}
	report.UnresolvedIncludes = names
	failures := append([]string(nil), creator.failures...)
	sort.Strings(failures)
	report.PreprocessFailures = failures
	diagnostics := append([]preprocess.Diagnostic(nil), creator.diagnostics...)
	sort.Slice(diagnostics, func(i, j int) bool {
		if diagnostics[i].File != diagnostics[j].File {
			return diagnostics[i].File < diagnostics[j].File
		}
		if diagnostics[i].Line != diagnostics[j].Line {
			return diagnostics[i].Line < diagnostics[j].Line
		}
		return diagnostics[i].Message < diagnostics[j].Message
	})
	if len(diagnostics) > 50 {
		diagnostics = diagnostics[:50]
	}
	report.PreprocessDiagnostics = diagnostics
	return report
}
