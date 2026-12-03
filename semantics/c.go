package semantics

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// This file is Joern's DefaultSemantics.cFlows (dataflowengineoss, v4.0.690): the flows of
// common external C library calls, which Joern applies to every language's default
// engine context. A pair (from, to) reads as in Joern: argument from reaches argument to,
// or the return value for -1. Only the listed flows are propagated, so strncpy does not
// carry its source into its destination here, exactly as in Joern. Joern's one
// pass-through entry, div, is left out: a pass-through is what Goern already assumes
// for a call it has no summary for.

var cFlows = []Function{
	{Name: "abs", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "abort", Flows: []Flow{}},
	{Name: "asctime", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "asctime_r", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "atof", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "atoi", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "atol", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "calloc", Flows: []Flow{{1, -1}, {2, -1}}},
	{Name: "ceil", Flows: []Flow{{1, 1}, {1, 1}}},
	{Name: "clock", Flows: []Flow{}},
	{Name: "ctime", Flows: []Flow{{1, -1}}},
	{Name: "ctime64", Flows: []Flow{{1, -1}}},
	{Name: "ctime_r", Flows: []Flow{{1, -1}}},
	{Name: "ctime64_r", Flows: []Flow{{1, -1}}},
	{Name: "difftime", Flows: []Flow{{1, -1}, {2, -1}}},
	{Name: "difftime64", Flows: []Flow{{1, -1}, {2, -1}}},
	{Name: "exit", Flows: []Flow{{1, 1}}},
	{Name: "exp", Flows: []Flow{{1, -1}}},
	{Name: "fabs", Flows: []Flow{{1, -1}}},
	{Name: "fclose", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "fdopen", Flows: []Flow{{1, -1}, {2, -1}}},
	{Name: "feof", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "ferror", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "fflush", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "fgetc", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "fwrite", Flows: []Flow{{1, 1}, {1, -1}, {2, -1}, {3, -1}, {4, -1}}},
	{Name: "free", Flows: []Flow{{1, 1}}},
	{Name: "getc", Flows: []Flow{{1, 1}}},
	{Name: "scanf", Flows: []Flow{{2, 2}}},
	{Name: "strcmp", Flows: []Flow{{1, 1}, {1, -1}, {2, 2}, {2, -1}}},
	{Name: "strlen", Flows: []Flow{{1, 1}, {1, -1}}},
	{Name: "strncpy", Flows: []Flow{{1, 1}, {2, 2}, {3, 3}, {1, -1}, {2, -1}}},
	{Name: "strncat", Flows: []Flow{{1, 1}, {2, 2}, {3, 3}, {1, -1}, {2, -1}}},
}

// JoernC returns Joern's default C library summaries, which match by function name.
func JoernC() *Set {
	functions := append([]Function(nil), cFlows...)
	canonical, _ := json.Marshal(document{Version: 1, Functions: functions})
	sum := sha256.Sum256(canonical)
	return &Set{functions: functions, digest: hex.EncodeToString(sum[:])}
}

// Combine returns the rules of first followed by those of second; the first match wins.
// A nil set contributes nothing.
func Combine(first, second *Set) *Set {
	switch {
	case first == nil:
		return second
	case second == nil:
		return first
	}
	functions := append(append([]Function(nil), first.functions...), second.functions...)
	canonical, _ := json.Marshal(document{Version: 1, Functions: functions})
	sum := sha256.Sum256(canonical)
	return &Set{functions: functions, digest: hex.EncodeToString(sum[:])}
}
