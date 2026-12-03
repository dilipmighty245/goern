// Package preprocess is a C preprocessor written for Goern's C frontend.
//
// It follows what Joern's c2cpg gets from Eclipse CDT: macros are expanded,
// directives are evaluated, headers are found through include paths and, when an
// include cannot be resolved by path, by name inside the project. Unless the user
// supplies defines or a compilation database, inactive branches of conditional
// compilation are kept in the output, as CDT's OPTION_PARSE_INACTIVE_CODE keeps
// them; with defines or a database they are removed.
//
// The output is the original text rewritten in place: directives, comments and
// inactive code become blanks, a macro invocation becomes its expansion, and
// every other byte stays where it was. Line numbers are therefore always those of
// the original file, and columns are too except on a line that contains a macro
// expansion, after the expansion.
//
// Included files are read for the macros they define. Their text is not emitted:
// a header that is part of the analyzed input is lowered as a file of its own.
//
// A Preprocessor is safe for concurrent use. It never follows a path that is not
// a regular file and it bounds include depth, included bytes, macro expansions and
// output size, so hostile or runaway input fails with an error instead of
// exhausting memory.
package preprocess
