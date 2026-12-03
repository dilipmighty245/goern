package scan

import (
	"context"
	"regexp"

	"goern/cpg/schema"
	"goern/query/taint"
)

// The queries below are Joern's C queries (querydb scanners.c) ported to Goern's
// graph: CopyLoops, CredentialDrop, FileOpRace, HeapBasedOverflow,
// IntegerTruncations, MissingLengthCheck, NullTermination, RetvalChecks,
// SignedLeftShift, SocketApi, UseAfterFree and Metrics. Each keeps the logic of
// the Scala query, including its heuristics, and reports the node that the Scala
// query returns. Where Joern asks a traversal step Goern has no equivalent for, the
// port says what it uses instead.

var cQueryCatalog = []Rule{
	{ID: "c.copy-loop", Name: "Copy loop detected", Description: "Detects loops that copy data into an array with a loop counter as the index; consider memcpy or a bounds check.", CWE: "CWE-120", Language: "c", Tags: []string{"default"}},
	{ID: "c.setuid-without-setgid", Name: "Setuid without setgid", Description: "A call to setuid, seteuid, setreuid or setresuid is not dominated by a call to setgid: dropping the user id before the group id can keep elevated group privileges.", CWE: "CWE-273", Language: "c", Tags: []string{"setxid", "default"}},
	{ID: "c.setgid-without-setgroups", Name: "Setgid without setgroups", Description: "A call to setgid, setegid, setregid or setresgid is not dominated by a call to setgroups: supplementary groups are kept.", CWE: "CWE-273", Language: "c", Tags: []string{"setxid", "default"}},
	{ID: "c.file-operation-race", Name: "Possible file operation race", Description: "The same path argument is used by two file operations in one function; the file may change between them.", CWE: "CWE-367", Language: "c", Tags: []string{"raceCondition", "default"}},
	{ID: "c.malloc-memcpy-int-overflow", Name: "Dangerous copy-operation into heap-allocated buffer", Description: "A buffer allocated with an arithmetic size is the destination of memcpy with a different size; an integer overflow in the size may overflow the buffer.", CWE: "CWE-122", Language: "c", Tags: []string{"integers", "default"}},
	{ID: "c.strlen-truncation", Name: "Truncation in assignment involving strlen", Description: "The result of strlen is assigned to an int, which can truncate it.", CWE: "CWE-197", Language: "c", Tags: []string{"integers", "default"}},
	{ID: "c.constant-array-access-no-check", Name: "Array access at fixed offset but sufficient length check not determined", Description: "An array parameter or global is accessed at a constant offset and no check of a variable that looks like its length covers the offset.", CWE: "CWE-125", Language: "c", Tags: []string{"default"}},
	{ID: "c.strncpy-no-null-term", Name: "strncpy is used and no null termination is nearby", Description: "strncpy copies into a heap buffer allocated with the copy size and nothing writes a terminating zero.", CWE: "CWE-170", Language: "c", Tags: []string{"strings", "default"}},
	{ID: "c.unchecked-read-recv-malloc", Name: "Unchecked read/recv/malloc", Description: "The return value of a read, recv or malloc call is not checked directly and does not appear in a condition.", CWE: "CWE-252", Language: "c", Tags: []string{"default"}},
	{ID: "c.signed-left-shift", Name: "Signed shift may cause undefined behavior", Description: "A left shift of a signed int or long that is not between two literals can overflow, which is undefined behavior.", CWE: "CWE-190", Language: "c", Tags: []string{"integers", "default"}},
	{ID: "c.socket-send", Name: "Unchecked call to send", Description: "The return value of send is not checked: fewer bytes than requested may have been sent.", CWE: "CWE-252", Language: "c", Tags: []string{"default", "posix"}},
	{ID: "c.free-field-no-reassign", Name: "A field of a parameter is freed and not reassigned on all paths", Description: "A field of a parameter is freed, never cleared or freed again, and the parameter flows to the return value: the caller may use the freed field.", CWE: "CWE-416", Language: "c", Tags: []string{"uaf", "default"}},
	{ID: "c.free-returned-value", Name: "A value that is returned through a parameter is freed in a path", Description: "A value stored through a pointer parameter is also freed after the store.", CWE: "CWE-416", Language: "c", Tags: []string{"uaf"}},
	{ID: "c.free-follows-value-reuse", Name: "A value that is freed is reused without reassignment", Description: "A variable is used after it was passed to free and before it is assigned again.", CWE: "CWE-416", Language: "c", Tags: []string{"uaf"}},
	{ID: "c.too-many-params", Name: "Number of parameters larger than 4", Description: "A function has more than 4 parameters.", CWE: "", Language: "c", Tags: []string{"metrics"}},
	{ID: "c.too-high-complexity", Name: "Cyclomatic complexity higher than 4", Description: "A function has more than 4 control structures.", CWE: "", Language: "c", Tags: []string{"metrics"}},
	{ID: "c.too-long", Name: "More than 1000 lines", Description: "A function is longer than 1000 lines.", CWE: "", Language: "c", Tags: []string{"metrics"}},
	{ID: "c.multiple-returns", Name: "Multiple returns", Description: "A function has more than one return statement.", CWE: "", Language: "c", Tags: []string{"metrics"}},
	{ID: "c.too-many-loops", Name: "More than 4 loops", Description: "A function has more than 4 loops.", CWE: "", Language: "c", Tags: []string{"metrics"}},
	{ID: "c.too-nested", Name: "Nesting level higher than 3", Description: "Control structures are nested deeper than 3 levels.", CWE: "", Language: "c", Tags: []string{"metrics"}},
}

// queryRun is the state of one scan's C queries.
type queryRun struct {
	ctx     context.Context
	p       *program
	taint   taint.Options
	emit    func(rule string, node schema.NodeID)
	calls   []schema.NodeID
	methods []schema.NodeID
	err     error
}

// reach is Joern's sink.reachableBy(sources): the sources that reach a sink.
func (q *queryRun) reach(sink schema.NodeID, sources []schema.NodeID) []schema.NodeID {
	if q.err != nil || len(sources) == 0 || sink == 0 {
		return nil
	}
	result, err := taint.ReachableByFlows(q.ctx, q.p.store, []schema.NodeID{sink}, sources, q.taint)
	if err != nil {
		q.err = err
		return nil
	}
	var reached []schema.NodeID
	seen := make(map[schema.NodeID]bool)
	for _, path := range result.Paths {
		if source := path.Nodes[0]; !seen[source] {
			seen[source] = true
			reached = append(reached, source)
		}
	}
	return reached
}

// callsMatching are the calls whose name matches the whole of the pattern.
func (q *queryRun) callsMatching(pattern *regexp.Regexp) []schema.NodeID {
	var result []schema.NodeID
	for _, call := range q.calls {
		if pattern.MatchString(q.p.name(call)) {
			result = append(result, call)
		}
	}
	return result
}

// namedCalls are the calls whose name is one of the given names.
func (q *queryRun) namedCalls(names ...string) []schema.NodeID {
	var result []schema.NodeID
	for _, call := range q.calls {
		for _, name := range names {
			if q.p.name(call) == name {
				result = append(result, call)
				break
			}
		}
	}
	return result
}

func (q *queryRun) run(selected func(string) bool) error {
	for _, step := range []struct {
		rule string
		run  func()
	}{
		{"c.copy-loop", q.copyLoops},
		{"c.setuid-without-setgid", q.setuid},
		{"c.setgid-without-setgroups", q.setgid},
		{"c.file-operation-race", q.fileRace},
		{"c.malloc-memcpy-int-overflow", q.mallocMemcpy},
		{"c.strlen-truncation", q.strlenTruncation},
		{"c.constant-array-access-no-check", q.missingLengthCheck},
		{"c.strncpy-no-null-term", q.nullTermination},
		{"c.unchecked-read-recv-malloc", q.uncheckedReadRecvMalloc},
		{"c.signed-left-shift", q.signedLeftShift},
		{"c.socket-send", q.socketSend},
		{"c.free-field-no-reassign", q.freeFieldNoReassign},
		{"c.free-returned-value", q.freeReturnedValue},
		{"c.free-follows-value-reuse", q.freeFollowsReuse},
		{"c.too-many-params", q.tooManyParams},
		{"c.too-high-complexity", q.tooComplex},
		{"c.too-long", q.tooLong},
		{"c.multiple-returns", q.multipleReturns},
		{"c.too-many-loops", q.tooManyLoops},
		{"c.too-nested", q.tooNested},
	} {
		if q.err != nil {
			return q.err
		}
		if err := q.ctx.Err(); err != nil {
			return err
		}
		if selected(step.rule) {
			step.run()
		}
	}
	return q.err
}

func (q *queryRun) report(rule string, node schema.NodeID) {
	if node != 0 {
		q.emit(rule, node)
	}
}
