package passes

import (
	"sort"
	"strconv"
	"strings"

	"goern/cpg/schema"
)

// globalAccess is a read or a write of a file-scope variable, or of a path
// rooted at one.
type globalAccess struct {
	// node is the value being stored (a write) or the expression being read.
	node schema.NodeID
	// owner is the function the access is in.
	owner schema.NodeID
	// code is the access path: empty for the variable itself.
	code string
	// base reports that a read is only the object part of a longer path.
	base bool
}

// globalEdges links, for every file-scope variable of a C program, each write in
// one function to the reads of the variable in the other functions with a
// context-free REACHING_DEF edge labeled like a heap edge. Within a function the
// definitions that reach a read are already exact. Variables of one name are one
// variable across files (extern declarations and definitions are separate
// LOCALs), so static linkage is not modeled.
func (runner *runner) globalEdges() {
	store, index := runner.store, runner.index
	globals := make(map[schema.NodeID]string)
	for _, method := range index.Methods {
		if runner.name(method) != "<global>" {
			continue
		}
		for _, node := range index.Members(method) {
			if runner.kind(node) == schema.Local {
				globals[node] = runner.name(node)
			}
		}
	}
	// The data members of C++ classes are variables shared by the member functions
	// of the class, and a local captured by a lambda is shared with it.
	if runner.cpp != nil {
		classes := append([]string(nil), runner.cpp.classes...)
		sort.Strings(classes)
		for _, class := range classes {
			names := make([]string, 0, len(runner.cpp.members[class]))
			for name := range runner.cpp.members[class] {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				globals[runner.cpp.members[class][name]] = class + "::" + name
			}
		}
		first, end := store.NodeRange(schema.Identifier)
		for node := first; node < end; node++ {
			if declaration := runner.refs[node]; declaration != 0 && globals[declaration] == "" &&
				index.Owner[declaration] != 0 && index.Owner[declaration] != index.Owner[node] {
				globals[declaration] = "capture:" + strconv.FormatUint(uint64(declaration), 10)
			}
		}
	}
	if len(globals) == 0 {
		return
	}
	type variable struct {
		writes, reads []globalAccess
	}
	variables := make(map[string]*variable)
	get := func(declaration schema.NodeID) *variable {
		name, ok := globals[declaration]
		if !ok {
			return nil
		}
		if variables[name] == nil {
			variables[name] = &variable{}
		}
		return variables[name]
	}
	// memberRoot maps a path rooted at an object of a class to the data member it
	// names: this->v, p->v and o.v are all the member v of the class.
	memberRoot := func(root schema.NodeID, key string) (*variable, string) {
		if runner.cpp == nil {
			return nil, ""
		}
		class := runner.cpp.classOfType(store.String(root, schema.TypeFullName))
		rest := strings.TrimPrefix(key, "*")
		if class == "" || !strings.HasPrefix(rest, ".") {
			return nil, ""
		}
		length := strings.IndexAny(rest[1:], ".[*&")
		if length < 0 {
			length = len(rest) - 1
		}
		member := runner.cpp.member(class, rest[1:1+length], 0)
		if member == 0 {
			return nil, ""
		}
		return get(member), rest[1+length:]
	}
	// rootOf finds the global that a store target or argument is rooted at, and the
	// access path of it.
	rootOf := func(node schema.NodeID) (*variable, string) {
		if runner.kind(node) == schema.Identifier {
			return get(runner.refs[node]), ""
		}
		if root, key, ok := runner.memberPath(node); ok {
			if v := get(root); v != nil {
				return v, key
			}
			return memberRoot(root, key)
		}
		return nil, ""
	}
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if uint32(call)&4095 == 0 {
			if runner.ctx.Err() != nil {
				runner.err = runner.ctx.Err()
				return
			}
		}
		name := runner.name(call)
		switch {
		case strings.HasPrefix(name, "<operator>.assignment"):
			if v, code := rootOf(index.Argument(call, 1)); v != nil {
				v.writes = append(v.writes, globalAccess{node: index.Argument(call, 2), owner: index.Owner[call], code: code})
			}
		case isUpdateOperator(name):
			if v, code := rootOf(index.Argument(call, 1)); v != nil {
				v.writes = append(v.writes, globalAccess{node: call, owner: index.Owner[call], code: code})
			}
		case !strings.HasPrefix(name, "<operator>."):
			// A call may write the variables among its arguments (see definedArguments).
			for _, argument := range runner.definedArguments(call) {
				if v, code := rootOf(argument); v != nil {
					v.writes = append(v.writes, globalAccess{node: argument, owner: index.Owner[call], code: code})
				}
			}
		}
	}
	first, end = store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if runner.refs[node] == 0 {
			continue
		}
		if v := get(runner.refs[node]); v != nil && runner.isRead(node) {
			v.reads = append(v.reads, globalAccess{node: node, owner: index.Owner[node], base: runner.isPathBase(node)})
		}
	}
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if !isMemberOperator(runner.name(call)) || runner.isStoreTarget(call) {
			continue
		}
		if v, code := rootOf(call); v != nil {
			v.reads = append(v.reads, globalAccess{node: call, owner: index.Owner[call], code: code, base: runner.isPathBase(call)})
		}
	}
	names := make([]string, 0, len(variables))
	for name := range variables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v := variables[name]
		if len(v.writes) == 0 || len(v.reads) == 0 {
			continue
		}
		if len(v.writes)*len(v.reads) > maxHeapPairs {
			runner.report.HeapFieldsSkipped++
			continue
		}
		property, err := runner.overlay.Intern(HeapEdgePrefix + name)
		if err != nil {
			runner.err = err
			return
		}
		linked := false
		for _, read := range v.reads {
			for _, write := range v.writes {
				if write.owner == read.owner && runner.name(write.owner) != "<global>" {
					continue
				}
				if !runner.related(write.code, read.code, read.base) {
					continue
				}
				runner.edge(schema.ReachingDef, write.node, read.node, property)
				linked = true
			}
			if runner.err != nil {
				return
			}
		}
		if linked {
			runner.report.HeapFieldsLinked++
		}
	}
}
