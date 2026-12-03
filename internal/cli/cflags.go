package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/c"
)

// cFlags are the preprocessor options of the C frontend, shared by parse and scan.
type cFlags struct {
	includes, systemIncludes, defines, undefines []string
	compilationDatabase, compiler                string
	autoDiscovery, noPreprocessor                bool
}

func (flags *cFlags) register(command *cobra.Command) {
	command.Flags().StringArrayVarP(&flags.includes, "include", "I", nil, "C: include directory (repeatable; relative to the source directory)")
	command.Flags().StringArrayVar(&flags.systemIncludes, "isystem", nil, "C: system include directory (repeatable)")
	command.Flags().StringArrayVarP(&flags.defines, "define", "D", nil, "C: macro definition NAME, NAME=VALUE or NAME(a)=BODY (repeatable); with it, inactive #if branches are removed")
	command.Flags().StringArrayVarP(&flags.undefines, "undefine", "U", nil, "C: undefine a macro (repeatable)")
	command.Flags().StringVar(&flags.compilationDatabase, "compilation-database", "", "C: compile_commands.json whose -D, -U, -I, -iquote and -isystem flags apply per file; with it, inactive #if branches are removed")
	command.Flags().BoolVar(&flags.autoDiscovery, "with-include-auto-discovery", false, "C: ask the C compiler for its system include directories")
	command.Flags().StringVar(&flags.compiler, "compiler", "", "C: compiler for --with-include-auto-discovery (default cc)")
	command.Flags().BoolVar(&flags.noPreprocessor, "no-preprocessor", false, "C: parse the text as written, without macro expansion or include handling")
}

// used reports whether any C-only flag was given.
func (flags *cFlags) used() bool {
	return len(flags.includes)+len(flags.systemIncludes)+len(flags.defines)+len(flags.undefines) > 0 ||
		flags.compilationDatabase != "" || flags.autoDiscovery || flags.compiler != "" || flags.noPreprocessor
}

func (flags *cFlags) options(shared frontend.Options) c.Options {
	return c.Options{
		Options: shared, NoPreprocessor: flags.noPreprocessor, IncludeDirs: flags.includes, SystemIncludeDirs: flags.systemIncludes,
		Defines: flags.defines, Undefines: flags.undefines, CompilationDatabase: flags.compilationDatabase,
		DiscoverSystemIncludes: flags.autoDiscovery, Compiler: flags.compiler,
	}
}

func (flags *cFlags) validate(language string) error {
	if flags.used() && language != "c" {
		return usage("the C preprocessor flags (-I, -D, -U, --isystem, --compilation-database, --with-include-auto-discovery, --compiler, --no-preprocessor) require --language c")
	}
	if flags.noPreprocessor && (len(flags.includes)+len(flags.systemIncludes)+len(flags.defines)+len(flags.undefines) > 0 || flags.compilationDatabase != "" || flags.autoDiscovery) {
		return usage("--no-preprocessor cannot be combined with the other C preprocessor flags")
	}
	return nil
}

// parseC parses C with the preprocessor flags; the report is returned as any so
// that parse can encode it next to the other languages' reports.
func parseC(ctx context.Context, input string, flags *cFlags, shared frontend.Options) (*graph.Graph, any, error) {
	store, report, err := c.Parse(ctx, input, flags.options(shared))
	if err != nil {
		return nil, nil, fmt.Errorf("%w", err)
	}
	return store, report, nil
}

// normalizeLanguage lower-cases a --language value. C++ is read by the same
// frontend as C (as in Joern's c2cpg, which chooses the grammar per file), so
// "cpp", "c++" and "cxx" select it.
func normalizeLanguage(language string) string {
	selected := strings.ToLower(language)
	switch selected {
	case "cpp", "c++", "cxx", "cc":
		return "c"
	case "js", "jsx", "jssrc", "ecmascript", "typescript", "ts", "tsx":
		return "javascript"
	}
	return selected
}
