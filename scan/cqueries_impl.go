package scan

import (
	"regexp"
	"strconv"
	"strings"

	"goern/cpg/schema"
)

// copyLoops: assignments whose target is an array access whose subscript names a
// variable assigned in the header of a loop that encloses it. Result: the array.
func (q *queryRun) copyLoops() {
	p := q.p
	for _, call := range q.calls {
		if !isAssignmentName(p.name(call)) {
			continue
		}
		// target.arrayAccess: the first array access in the target's AST.
		var access schema.NodeID
		for _, node := range p.descendants(p.argument(call, 1)) {
			if p.kind(node) == schema.Call && isArrayAccessName(p.name(node)) {
				access = node
				break
			}
		}
		if access == 0 {
			continue
		}
		array := p.argument(access, 1)
		subscripts := make(map[string]bool)
		for _, node := range p.descendants(p.argument(access, 2)) {
			if p.kind(node) == schema.Identifier {
				subscripts[p.code(node)] = true
			}
		}
		counters := make(map[string]bool)
		for _, ancestor := range p.ancestors(array) {
			if p.kind(ancestor) != schema.ControlStructure || p.store.String(ancestor, schema.ControlStructureType) != "FOR" {
				continue
			}
			children := p.index.AST(ancestor)
			for i, child := range children {
				// Every child but the loop body.
				if p.kind(child) == schema.Block && i == len(children)-1 {
					continue
				}
				for _, node := range p.descendants(child) {
					if p.kind(node) == schema.Call && isAssignmentName(p.name(node)) {
						counters[p.code(p.argument(node, 1))] = true
					}
				}
			}
		}
		for name := range subscripts {
			if counters[name] {
				q.report("c.copy-loop", array)
				break
			}
		}
	}
}

var (
	setuidName = regexp.MustCompile(`^(?i:set(res|re|e|)uid)$`)
	setgidName = regexp.MustCompile(`^(?i:set(res|re|e|)gid)$`)
	setgidCall = regexp.MustCompile(`^set(res|re|e|)?gid$`)
)

// dominatedByCallNamed reports whether a call that matches dominates the node.
func (q *queryRun) dominatedByCallNamed(node schema.NodeID, pattern *regexp.Regexp) bool {
	for _, dominator := range q.p.dominatedBy(node) {
		if q.p.kind(dominator) == schema.Call && pattern.MatchString(q.p.name(dominator)) {
			return true
		}
	}
	return false
}

func (q *queryRun) setuid() {
	for _, call := range q.callsMatching(setuidName) {
		if !q.dominatedByCallNamed(call, setgidCall) {
			q.report("c.setuid-without-setgid", call)
		}
	}
}

func (q *queryRun) setgid() {
	groups := regexp.MustCompile(`^setgroups$`)
	for _, call := range q.callsMatching(setgidName) {
		if !q.dominatedByCallNamed(call, groups) {
			q.report("c.setgid-without-setgroups", call)
		}
	}
}

var fileOperations = map[string][]int32{
	"access": {1}, "chdir": {1}, "chmod": {1}, "chown": {1}, "creat": {1}, "faccessat": {2}, "fchmodat": {2},
	"fopen": {1}, "fstatat": {2}, "lchown": {1}, "linkat": {2, 4}, "link": {1, 2}, "lstat": {1}, "mkdirat": {2},
	"mkdir": {1}, "mkfifoat": {2}, "mkfifo": {1}, "mknodat": {2}, "mknod": {1}, "openat": {2}, "open": {1},
	"readlinkat": {2}, "readlink": {1}, "renameat": {2, 4}, "rename": {1, 2}, "rmdir": {1}, "stat": {1},
	"unlinkat": {2}, "unlink": {1},
}

// fileRace: a file operation whose non-literal path argument has the same code as
// a path argument of another file operation of the same method.
func (q *queryRun) fileRace() {
	p := q.p
	fileArguments := func(call schema.NodeID) []string {
		var codes []string
		for _, argument := range p.index.Arguments(call) {
			if p.kind(argument) == schema.Literal {
				continue
			}
			for _, position := range fileOperations[p.name(call)] {
				if p.store.Int(argument, schema.ArgumentIndex) == position {
					codes = append(codes, p.code(argument))
				}
			}
		}
		return codes
	}
	byMethod := make(map[schema.NodeID][]schema.NodeID)
	for _, call := range q.calls {
		if _, ok := fileOperations[p.name(call)]; ok {
			byMethod[p.index.Owner[call]] = append(byMethod[p.index.Owner[call]], call)
		}
	}
	for _, call := range q.calls {
		if _, ok := fileOperations[p.name(call)]; !ok {
			continue
		}
		others := make(map[string]bool)
		for _, other := range byMethod[p.index.Owner[call]] {
			if other != call {
				for _, code := range fileArguments(other) {
					others[code] = true
				}
			}
		}
		for _, code := range fileArguments(call) {
			if others[code] {
				q.report("c.file-operation-race", call)
				break
			}
		}
	}
}

var (
	mallocName  = regexp.MustCompile(`^.*malloc$`)
	memcpyName  = regexp.MustCompile(`^(?i:memcpy)$`)
	strncpyName = regexp.MustCompile(`^(?i:strncpy)$`)
)

func (q *queryRun) hasArithmetic(node schema.NodeID) bool {
	for _, descendant := range q.p.descendants(node) {
		if q.p.kind(descendant) == schema.Call && isArithmeticName(q.p.name(descendant)) {
			return true
		}
	}
	return false
}

// mallocMemcpy: memcpy into a buffer that a malloc with an arithmetic size
// allocated, when the copy size is not the allocation size.
func (q *queryRun) mallocMemcpy() {
	p := q.p
	var sources []schema.NodeID
	for _, call := range q.callsMatching(mallocName) {
		if size := p.argument(call, 1); size != 0 && q.hasArithmetic(size) {
			sources = append(sources, call)
		}
	}
	for _, copyCall := range q.callsMatching(memcpyName) {
		destination, size := p.argument(copyCall, 1), p.argument(copyCall, 3)
		if destination == 0 {
			continue
		}
		for _, source := range q.reach(destination, sources) {
			assignedToDestination := false
			for _, ancestor := range p.ancestors(source) {
				if p.kind(ancestor) == schema.Call && isAssignmentName(p.name(ancestor)) && p.code(p.argument(ancestor, 1)) == p.code(destination) {
					assignedToDestination = true
					break
				}
			}
			allocation := p.argument(source, 1)
			sameSize := size != 0 && allocation != 0 && p.code(allocation) == p.code(size)
			if assignedToDestination && !sameSize {
				q.report("c.malloc-memcpy-int-overflow", copyCall)
				break
			}
		}
	}
}

// isIntType is evalType("(g?)int").
func isIntType(text string) bool { return text == "int" || text == "gint" }

// strlenTruncation: the targets of the assignments around a strlen call that are
// typed int.
func (q *queryRun) strlenTruncation() {
	p := q.p
	strlen := regexp.MustCompile(`^(?i:strlen)$`)
	for _, call := range q.callsMatching(strlen) {
		for _, ancestor := range p.ancestors(call) {
			if p.kind(ancestor) == schema.Call && isAssignmentName(p.name(ancestor)) {
				if target := p.argument(ancestor, 1); isIntType(p.typeOf(target)) {
					q.report("c.strlen-truncation", target)
				}
			}
		}
	}
}

func (q *queryRun) missingLengthCheck() {
	p := q.p
	for _, method := range p.index.Methods {
		var locals map[string]bool
		for _, call := range p.calls(method) {
			if !isArrayAccessName(p.name(call)) {
				continue
			}
			array := p.argument(call, 1)
			if array == 0 || p.kind(array) != schema.Identifier {
				continue
			}
			name := p.name(array)
			if locals == nil {
				locals = make(map[string]bool)
				for _, local := range p.locals(method) {
					locals[p.name(local)] = true
				}
			}
			if locals[name] {
				continue
			}
			offset := p.argument(call, 2)
			literals := 0
			identifiers := false
			for _, node := range p.descendants(offset) {
				switch p.kind(node) {
				case schema.Identifier:
					identifiers = true
				case schema.Literal:
					literals++
				}
			}
			if !identifiers && literals != 1 {
				continue
			}
			lengths := q.potentialLengthFields(name, method)
			if len(lengths) > 0 && !q.checked(call, lengths) {
				q.report("c.constant-array-access-no-check", call)
			}
		}
	}
}

// potentialLengthFields are the parameters and locals whose names look like the
// length of the array: (?i)<name without a trailing s>(s?)(_?)(len|siz).*
func (q *queryRun) potentialLengthFields(array string, method schema.NodeID) []string {
	pattern, err := regexp.Compile("^(?i:" + regexp.QuoteMeta(strings.TrimSuffix(array, "s")) + "(s?)(_?)(len|siz).*)$")
	if err != nil {
		return nil
	}
	var names []string
	for _, parameter := range q.p.parameters(method) {
		if pattern.MatchString(q.p.name(parameter)) {
			names = append(names, q.p.name(parameter))
		}
	}
	for _, local := range q.p.locals(method) {
		if pattern.MatchString(q.p.name(local)) {
			names = append(names, q.p.name(local))
		}
	}
	return names
}

// literalValue is Integer.decode of a literal.
func (q *queryRun) literalValue(node schema.NodeID) (int64, bool) {
	text := strings.TrimRight(q.p.code(node), "uUlL")
	value, err := strconv.ParseInt(text, 0, 64)
	return value, err == nil
}

// checked: a condition in the method names one of the length variables and holds
// a literal at least as large as the constant index, or tests the array itself
// (which counts as a bound of 0).
func (q *queryRun) checked(access schema.NodeID, lengths []string) bool {
	p := q.p
	index := int64(0)
	found := false
	for _, node := range p.descendants(p.argument(access, 2)) {
		if p.kind(node) == schema.Literal {
			if value, ok := q.literalValue(node); ok {
				index, found = value, true
				break
			}
		}
	}
	if !found {
		return true
	}
	method := p.index.Owner[access]
	var bounds []int64
	arrayChecked := false
	for _, control := range p.controlStructures(method) {
		condition := p.condition(control)
		if condition == 0 {
			continue
		}
		if p.code(condition) == p.code(p.argument(access, 1)) {
			arrayChecked = true
		}
		mentions := false
		for _, node := range p.descendants(condition) {
			if p.kind(node) == schema.Identifier {
				for _, length := range lengths {
					if p.name(node) == length {
						mentions = true
					}
				}
			}
		}
		if !mentions {
			continue
		}
		for _, node := range p.descendants(condition) {
			if p.kind(node) == schema.Literal {
				if value, ok := q.literalValue(node); ok {
					bounds = append(bounds, value)
				}
			}
		}
	}
	if arrayChecked {
		bounds = append(bounds, 0)
	}
	for _, bound := range bounds {
		if bound >= index {
			return true
		}
	}
	return false
}

// nullTermination: strncpy into a buffer that a malloc sized with the copy size
// allocated, in a method where no assignment to an element of the buffer stores a
// literal containing 0.
func (q *queryRun) nullTermination() {
	p := q.p
	var allocations []schema.NodeID
	for _, call := range q.callsMatching(mallocName) {
		if size := p.argument(call, 1); size != 0 {
			allocations = append(allocations, size)
		}
	}
	zero := regexp.MustCompile(`^.*0.*$`)
	for _, call := range q.callsMatching(strncpyName) {
		destination, size := p.argument(call, 1), p.argument(call, 3)
		if destination == 0 || size == 0 {
			continue
		}
		matches := false
		for _, allocation := range q.reach(destination, allocations) {
			if p.code(allocation) == p.code(size) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		element, err := regexp.Compile("^(?:" + p.code(destination) + ".*\\[.*)$")
		terminated := false
		for _, assignment := range p.calls(p.index.Owner[call]) {
			if err != nil || !isAssignmentName(p.name(assignment)) {
				continue
			}
			target, source := p.argument(assignment, 1), p.argument(assignment, 2)
			if p.kind(target) == schema.Call && isArrayAccessName(p.name(target)) && element.MatchString(p.code(target)) &&
				p.kind(source) == schema.Literal && zero.MatchString(p.code(source)) {
				terminated = true
				break
			}
		}
		if !terminated {
			q.report("c.strncpy-no-null-term", destination)
		}
	}
}

// returnValueNotChecked is Joern's QueryLangExtensions.returnValueNotChecked.
func (q *queryRun) returnValueNotChecked(call schema.NodeID) bool {
	p := q.p
	code := p.code(call)
	ancestors := p.ancestors(call)
	for _, ancestor := range ancestors {
		if p.kind(ancestor) == schema.ControlStructure {
			if condition := p.condition(ancestor); condition != 0 && strings.Contains(p.code(condition), code) {
				return false
			}
		}
	}
	method := p.index.Owner[call]
	checked := make(map[string]bool)
	for _, control := range p.controlStructures(method) {
		if condition := p.condition(control); condition != 0 {
			for _, node := range p.descendants(condition) {
				switch p.kind(node) {
				case schema.Identifier:
					checked[p.name(node)] = true
				case schema.Call:
					checked[p.code(node)] = true
				}
			}
		}
	}
	for _, ancestor := range ancestors {
		if p.kind(ancestor) == schema.Call && isAssignmentName(p.name(ancestor)) && checked[p.code(p.argument(ancestor, 1))] {
			return false
		}
	}
	for _, ancestor := range ancestors {
		if p.kind(ancestor) == schema.Return {
			return false
		}
	}
	return true
}

func (q *queryRun) uncheckedReadRecvMalloc() {
	for _, call := range q.callsMatching(regexp.MustCompile(`^(?i:(read|recv|malloc))$`)) {
		if q.returnValueNotChecked(call) {
			q.report("c.unchecked-read-recv-malloc", call)
		}
	}
}

// socketSend: calls of send with four arguments, which is how the stub method
// that Joern creates for the call gets its four parameters.
func (q *queryRun) socketSend() {
	for _, call := range q.namedCalls("send") {
		arguments := 0
		for _, argument := range q.p.index.Arguments(call) {
			if q.p.store.Int(argument, schema.ArgumentIndex) >= 1 {
				arguments++
			}
		}
		if arguments == 4 && q.returnValueNotChecked(call) {
			q.report("c.socket-send", call)
		}
	}
}

// signedType is fullNameExact("int", "long"), with the spellings C gives them.
func signedType(text string) bool {
	switch text {
	case "int", "long", "signed int", "signed", "long int", "signed long", "signed long int", "long signed int":
		return true
	}
	return false
}

func (q *queryRun) signedLeftShift() {
	p := q.p
	for _, call := range q.namedCalls("<operator>.shiftLeft", "<operator>.assignmentShiftLeft") {
		if !signedType(p.typeOf(p.argument(call, 1))) {
			continue
		}
		literals := 0
		for _, argument := range p.index.Arguments(call) {
			if p.kind(argument) == schema.Literal {
				literals++
			}
		}
		if literals != 2 {
			q.report("c.signed-left-shift", call)
		}
	}
}

func (q *queryRun) freeFieldNoReassign() {
	p := q.p
	fieldAccess := regexp.MustCompile(`^<operator>\..*[fF]ieldAccess.*$`)
	releasing := regexp.MustCompile(`^(?:.*free$|memset|bzero)$`)
	for _, call := range q.namedCalls("free") {
		argument := p.argument(call, 1)
		if argument == 0 || p.kind(argument) != schema.Call || !fieldAccess.MatchString(p.name(argument)) {
			continue
		}
		method := p.index.Owner[call]
		structure := p.argument(argument, 1)
		isParameter := false
		for _, parameter := range p.parameters(method) {
			if p.name(parameter) == p.code(structure) {
				isParameter = true
			}
		}
		if !isParameter {
			continue
		}
		cleared := false
		for _, other := range p.calls(method) {
			if releasing.MatchString(p.name(other)) && p.argument(other, 1) != 0 && p.code(p.argument(other, 1)) == p.code(structure) {
				cleared = true
				break
			}
		}
		if cleared {
			continue
		}
		if exit := p.index.Exit[method]; len(q.reach(exit, []schema.NodeID{argument})) > 0 {
			q.report("c.free-field-no-reassign", argument)
		}
	}
}

func (q *queryRun) freeReturnedValue() {
	p := q.p
	outParameter := regexp.MustCompile(`^.+\*.+$`)
	freeName := regexp.MustCompile(`^(.*_)?free$`)
	callOf := func(node schema.NodeID) schema.NodeID {
		if parent := p.index.Parent[node]; parent != 0 && p.kind(parent) == schema.Call {
			return parent
		}
		return 0
	}
	first := func(node schema.NodeID) bool { return p.store.Int(node, schema.ArgumentIndex) == 1 }
	for _, method := range p.index.Methods {
		for _, parameter := range p.parameters(method) {
			if !outParameter.MatchString(p.code(parameter)) {
				continue
			}
			references := p.referencingIdentifiers(parameter)
			excluded := false
			for _, reference := range references {
				if call := callOf(reference); call != 0 && first(reference) && (p.name(call) == "<operator>.assignment" || p.name(call) == "<operator>.addressOf") {
					excluded = true
				}
			}
			if excluded {
				continue
			}
			for _, reference := range references {
				access := callOf(reference)
				if access == 0 || !first(reference) {
					continue
				}
				switch p.name(access) {
				case "<operator>.indirectFieldAccess", "<operator>.indirection", "<operator>.indirectIndexAccess":
				default:
					continue
				}
				assignment := callOf(access)
				if assignment == 0 || !first(access) || p.name(assignment) != "<operator>.assignment" {
					continue
				}
				value := p.argument(assignment, 2)
				if value == 0 || p.kind(value) != schema.Identifier {
					continue
				}
				declaration := p.declaration(value)
				if declaration == 0 {
					continue
				}
				for _, use := range p.referencingIdentifiers(declaration) {
					freeCall := callOf(use)
					if freeCall == 0 || !freeName.MatchString(p.name(freeCall)) {
						continue
					}
					for _, dominator := range p.dominatedBy(freeCall) {
						if dominator == value {
							q.report("c.free-returned-value", value)
							break
						}
					}
				}
			}
		}
	}
}

func (q *queryRun) freeFollowsReuse() {
	p := q.p
	freeName := regexp.MustCompile(`^(.*_)?free$`)
	for _, call := range q.callsMatching(freeName) {
		arguments := p.index.Arguments(call)
		count := 0
		for _, argument := range arguments {
			if p.store.Int(argument, schema.ArgumentIndex) >= 1 {
				count++
			}
		}
		freed := p.argument(call, 1)
		if count != 1 || freed == 0 || p.kind(freed) != schema.Identifier {
			continue
		}
		code := p.code(freed)
		postDominators := p.postDominatedBy(call)
		reassigned := make(map[schema.NodeID]bool)
		inAssignment := func(node schema.NodeID) bool {
			for _, ancestor := range p.ancestors(node) {
				if p.kind(ancestor) == schema.Call && isAssignmentName(p.name(ancestor)) {
					return true
				}
			}
			return false
		}
		for _, node := range postDominators {
			if p.kind(node) == schema.Identifier && p.code(node) == code && inAssignment(node) {
				reassigned[node] = true
				for _, later := range p.postDominatedBy(node) {
					reassigned[later] = true
				}
			}
		}
		for _, node := range postDominators {
			if !reassigned[node] && p.kind(node) == schema.Identifier && p.code(node) == code {
				q.report("c.free-follows-value-reuse", node)
			}
		}
	}
}

func (q *queryRun) eachMethod(rule string, flagged func(method schema.NodeID) bool) {
	for _, method := range q.p.index.Methods {
		if q.p.name(method) != "<global>" && flagged(method) {
			q.report(rule, method)
		}
	}
}

func (q *queryRun) tooManyParams() {
	q.eachMethod("c.too-many-params", func(m schema.NodeID) bool { return len(q.p.parameters(m)) > 4 })
}

// controlCount counts the control structures of a method as c2cpg creates them:
// a case or default label is a jump target there, not a control structure.
func (q *queryRun) controlCount(method schema.NodeID, types *regexp.Regexp) int {
	count := 0
	for _, control := range q.p.controlStructures(method) {
		kind := q.p.store.String(control, schema.ControlStructureType)
		if kind == "CASE" || kind == "DEFAULT" {
			continue
		}
		if types == nil || types.MatchString(kind) {
			count++
		}
	}
	return count
}

func (q *queryRun) tooComplex() {
	q.eachMethod("c.too-high-complexity", func(m schema.NodeID) bool { return q.controlCount(m, nil) > 4 })
}

func (q *queryRun) tooLong() {
	q.eachMethod("c.too-long", func(m schema.NodeID) bool {
		first, last := q.p.store.Uint(m, schema.LineNumber), q.p.store.Uint(m, schema.LineNumberEnd)
		return first > 0 && last >= first && last-first+1 > 1000
	})
}

func (q *queryRun) multipleReturns() {
	q.eachMethod("c.multiple-returns", func(m schema.NodeID) bool {
		count := 0
		for _, node := range q.p.index.Members(m) {
			if q.p.kind(node) == schema.Return {
				count++
			}
		}
		return count > 1
	})
}

func (q *queryRun) tooManyLoops() {
	loops := regexp.MustCompile(`^(FOR|DO|WHILE)$`)
	q.eachMethod("c.too-many-loops", func(m schema.NodeID) bool { return q.controlCount(m, loops) > 4 })
}

// controlDepth is AstNode.depth(_.isControlStructure): the most control
// structures on one path from the node down.
func (q *queryRun) controlDepth(node schema.NodeID) int {
	deepest := 0
	for _, child := range q.p.index.AST(node) {
		if d := q.controlDepth(child); d > deepest {
			deepest = d
		}
	}
	if q.p.kind(node) == schema.ControlStructure {
		kind := q.p.store.String(node, schema.ControlStructureType)
		if kind != "CASE" && kind != "DEFAULT" {
			deepest++
		}
	}
	return deepest
}

func (q *queryRun) tooNested() {
	q.eachMethod("c.too-nested", func(m schema.NodeID) bool { return q.controlDepth(m) > 3 })
}
