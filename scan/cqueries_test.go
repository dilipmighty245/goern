//go:build cgo

package scan_test

import (
	"strings"
	"testing"

	"goern/scan"
)

func scanCWith(tester testing.TB, code string, tags ...string) scan.Report {
	tester.Helper()
	report, _ := scanCOptions(tester, code, scan.Options{Tags: tags})
	return report
}

func countRule(report scan.Report, rule string) int {
	count := 0
	for _, finding := range report.Findings {
		if finding.RuleID == rule {
			count++
		}
	}
	return count
}

// Each case is a program and the number of findings of one rule.
func TestJoernCQueries(tester *testing.T) {
	for _, test := range []struct {
		name, rule, code string
		want             int
	}{
		// CopyLoops
		{"copy_loop", "c.copy-loop", "void f(char *d, char *s, int n) {\n    for (int i = 0; i < n; i++) {\n        d[i] = s[i];\n    }\n}\n", 1},
		{"copy_loop_other_index", "c.copy-loop", "void f(char *d, char *s, int n, int k) {\n    for (int i = 0; i < n; i++) {\n        d[k] = s[i];\n    }\n}\n", 0},
		{"copy_outside_loop", "c.copy-loop", "void f(char *d, int i) {\n    d[i] = 0;\n}\n", 0},
		// CredentialDrop
		{"setuid_alone", "c.setuid-without-setgid", "void f(int u) {\n    setuid(u);\n}\n", 1},
		{"setuid_after_setgid", "c.setuid-without-setgid", "void f(int u, int g) {\n    setgid(g);\n    setuid(u);\n}\n", 0},
		{"setuid_variants", "c.setuid-without-setgid", "void f(int u) {\n    seteuid(u);\n    setresuid(u, u, u);\n    SETREUID(u, u);\n}\n", 3},
		{"setuid_gid_in_a_branch_only", "c.setuid-without-setgid", "void f(int u, int g, int c) {\n    if (c) {\n        setgid(g);\n    }\n    setuid(u);\n}\n", 1},
		{"setgid_alone", "c.setgid-without-setgroups", "void f(int g) {\n    setgid(g);\n}\n", 1},
		{"setgid_after_setgroups", "c.setgid-without-setgroups", "void f(int g) {\n    setgroups(0, 0);\n    setgid(g);\n}\n", 0},
		// FileOpRace
		{"stat_then_open", "c.file-operation-race", "void f(char *path) {\n    stat(path, 0);\n    open(path, 0);\n}\n", 2},
		{"different_paths", "c.file-operation-race", "void f(char *a, char *b) {\n    stat(a, 0);\n    open(b, 0);\n}\n", 0},
		{"literal_paths_are_ignored", "c.file-operation-race", "void f(void) {\n    stat(\"/tmp/x\", 0);\n    open(\"/tmp/x\", 0);\n}\n", 0},
		{"renameat_second_path", "c.file-operation-race", "void f(char *p, char *q) {\n    rename(p, q);\n    unlink(q);\n}\n", 2},
		// HeapBasedOverflow
		{"malloc_memcpy_overflow", "c.malloc-memcpy-int-overflow", "void f(unsigned len, char *src) {\n    char *dst = malloc(len + 8);\n    memcpy(dst, src, len + 7);\n}\n", 1},
		{"malloc_memcpy_same_size", "c.malloc-memcpy-int-overflow", "void f(unsigned len, char *src) {\n    char *dst = malloc(len + 8);\n    memcpy(dst, src, len + 8);\n}\n", 0},
		{"malloc_without_arithmetic", "c.malloc-memcpy-int-overflow", "void f(unsigned len, char *src) {\n    char *dst = malloc(len);\n    memcpy(dst, src, len + 7);\n}\n", 0},
		// IntegerTruncations
		{"strlen_into_int", "c.strlen-truncation", "void f(char *s) {\n    int n;\n    n = strlen(s);\n}\n", 1},
		{"strlen_into_size_t", "c.strlen-truncation", "void f(char *s) {\n    unsigned long n;\n    n = strlen(s);\n}\n", 0},
		{"strlen_initializer_into_int", "c.strlen-truncation", "void f(char *s) {\n    int n = strlen(s);\n}\n", 1},
		// MissingLengthCheck
		{"constant_access_unchecked", "c.constant-array-access-no-check", "int f(char *buf, int buf_len) {\n    return buf[5];\n}\n", 1},
		{"constant_access_checked", "c.constant-array-access-no-check", "int f(char *buf, int buf_len) {\n    if (buf_len > 5) {\n        return buf[5];\n    }\n    return 0;\n}\n", 0},
		{"constant_access_check_too_small", "c.constant-array-access-no-check", "int f(char *buf, int buf_len) {\n    if (buf_len > 2) {\n        return buf[5];\n    }\n    return 0;\n}\n", 1},
		{"local_array_is_ignored", "c.constant-array-access-no-check", "int f(int buf_len) {\n    char buf[8];\n    return buf[5];\n}\n", 0},
		{"no_length_variable", "c.constant-array-access-no-check", "int f(char *buf) {\n    return buf[5];\n}\n", 0},
		// NullTermination
		{"strncpy_no_terminator", "c.strncpy-no-null-term", "void f(char *src, unsigned n) {\n    char *dst = malloc(n);\n    strncpy(dst, src, n);\n}\n", 1},
		{"strncpy_terminated", "c.strncpy-no-null-term", "void f(char *src, unsigned n) {\n    char *dst = malloc(n);\n    strncpy(dst, src, n);\n    dst[n - 1] = 0;\n}\n", 0},
		{"strncpy_not_sized_by_the_allocation", "c.strncpy-no-null-term", "void f(char *src, unsigned n) {\n    char *dst = malloc(64);\n    strncpy(dst, src, n);\n}\n", 0},
		// RetvalChecks
		{"unchecked_malloc", "c.unchecked-read-recv-malloc", "void f(void) {\n    char *p = malloc(8);\n    p[0] = 1;\n}\n", 1},
		{"malloc_checked_in_the_condition", "c.unchecked-read-recv-malloc", "void f(void) {\n    if (malloc(8) == 0) {\n        return;\n    }\n}\n", 0},
		{"malloc_assigned_then_checked", "c.unchecked-read-recv-malloc", "void f(void) {\n    char *p = malloc(8);\n    if (p == 0) {\n        return;\n    }\n}\n", 0},
		{"malloc_returned", "c.unchecked-read-recv-malloc", "char *f(void) {\n    return malloc(8);\n}\n", 0},
		{"unchecked_read", "c.unchecked-read-recv-malloc", "void f(int fd, char *b) {\n    read(fd, b, 4);\n}\n", 1},
		// SignedLeftShift
		{"signed_shift", "c.signed-left-shift", "int f(int x) {\n    return x << 3;\n}\n", 1},
		{"signed_shift_assignment", "c.signed-left-shift", "void f(long x) {\n    x <<= 4;\n}\n", 1},
		{"unsigned_shift", "c.signed-left-shift", "unsigned f(unsigned x) {\n    return x << 3;\n}\n", 0},
		{"literal_shift", "c.signed-left-shift", "int f(void) {\n    return 1 << 3;\n}\n", 0},
		// SocketApi
		{"unchecked_send", "c.socket-send", "void f(int s, char *b) {\n    send(s, b, 4, 0);\n}\n", 1},
		{"checked_send", "c.socket-send", "void f(int s, char *b) {\n    if (send(s, b, 4, 0) < 0) {\n        return;\n    }\n}\n", 0},
		{"send_with_other_arity", "c.socket-send", "void f(int s) {\n    send(s);\n}\n", 0},
		// UseAfterFree
		{"free_field_returned", "c.free-field-no-reassign", "struct s { char *name; };\nstruct s *f(struct s *p) {\n    free(p->name);\n    return p;\n}\n", 1},
		{"free_field_cleared", "c.free-field-no-reassign", "struct s { char *name; };\nstruct s *f(struct s *p) {\n    free(p->name);\n    memset(p, 0, 8);\n    return p;\n}\n", 0},
		{"free_field_not_returned", "c.free-field-no-reassign", "struct s { char *name; };\nvoid f(struct s *p) {\n    free(p->name);\n}\n", 0},
		{"free_returned_value", "c.free-returned-value", "void f(char **out) {\n    char *v = malloc(4);\n    *out = v;\n    free(v);\n}\n", 1},
		{"value_returned_and_not_freed", "c.free-returned-value", "void f(char **out) {\n    char *v = malloc(4);\n    *out = v;\n}\n", 0},
		{"use_after_free", "c.free-follows-value-reuse", "void f(char *p) {\n    free(p);\n    use(p);\n}\n", 1},
		// As in Joern, an identifier inside any assignment counts as being assigned.
		{"use_inside_an_assignment_is_not_reported", "c.free-follows-value-reuse", "void f(char *p) {\n    free(p);\n    p[0] = 1;\n}\n", 0},
		{"reassigned_after_free", "c.free-follows-value-reuse", "void f(char *p) {\n    free(p);\n    p = 0;\n    p = malloc(1);\n}\n", 0},
		{"free_wrapper", "c.free-follows-value-reuse", "void f(char *p) {\n    my_free(p);\n    use(p);\n}\n", 1},
		// Metrics
		{"too_many_params", "c.too-many-params", "void f(int a, int b, int c, int d, int e) {\n}\n", 1},
		{"four_params_are_fine", "c.too-many-params", "void f(int a, int b, int c, int d) {\n}\n", 0},
		{"too_complex", "c.too-high-complexity", "void f(int x) {\n    if (x) {}\n    if (x) {}\n    if (x) {}\n    if (x) {}\n    if (x) {}\n}\n", 1},
		{"switch_cases_are_not_control_structures", "c.too-high-complexity", "void f(int x) {\n    switch (x) {\n    case 1: break;\n    case 2: break;\n    case 3: break;\n    }\n}\n", 0},
		{"multiple_returns", "c.multiple-returns", "int f(int x) {\n    if (x) {\n        return 1;\n    }\n    return 0;\n}\n", 1},
		{"single_return", "c.multiple-returns", "int f(int x) {\n    return x;\n}\n", 0},
		{"too_many_loops", "c.too-many-loops", "void f(int n) {\n    while (n) {}\n    while (n) {}\n    while (n) {}\n    while (n) {}\n    for (;;) {}\n}\n", 1},
		{"too_nested", "c.too-nested", "void f(int x) {\n    if (x) {\n        if (x) {\n            while (x) {\n                for (;;) {}\n            }\n        }\n    }\n}\n", 1},
		{"nesting_of_three_is_fine", "c.too-nested", "void f(int x) {\n    if (x) {\n        while (x) {\n            for (;;) {}\n        }\n    }\n}\n", 0},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			rule := test.rule
			if !strings.HasPrefix(rule, "c.") {
				rule = test.name
			}
			report := scanCWith(tester, test.code, "all")
			if got := countRule(report, rule); got != test.want {
				tester.Fatalf("%s: got %d findings, want %d (all: %v)", rule, got, test.want, ruleIDs(report))
			}
		})
	}
}

func TestDefaultTagsRunOnlyDefaultRules(tester *testing.T) {
	code := "void f(char **out, int a, int b, int c, int d, int e) {\n    char *v = malloc(4);\n    *out = v;\n    free(v);\n    use(v);\n}\n"
	defaults := scanCWith(tester, code)
	if countRule(defaults, "c.too-many-params") != 0 || countRule(defaults, "c.free-follows-value-reuse") != 0 {
		tester.Fatalf("non-default rules ran by default: %v", ruleIDs(defaults))
	}
	if countRule(defaults, "c.unchecked-read-recv-malloc") != 1 {
		tester.Fatalf("a default rule did not run: %v", ruleIDs(defaults))
	}
	metrics := scanCWith(tester, code, "metrics")
	if countRule(metrics, "c.too-many-params") != 1 || countRule(metrics, "c.unchecked-read-recv-malloc") != 0 {
		tester.Fatalf("tag selection: %v", ruleIDs(metrics))
	}
	uaf := scanCWith(tester, code, "uaf")
	if countRule(uaf, "c.free-follows-value-reuse") != 1 || countRule(uaf, "c.free-returned-value") != 1 {
		tester.Fatalf("uaf tag: %v", ruleIDs(uaf))
	}
}
