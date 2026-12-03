package passes

import (
	"fmt"
	"math/bits"
	"slices"
	"strings"

	"goern/cpg/schema"
	"goern/semantics"
)

// definition is a value of symbol that the CFG node node generates; source is the
// node that value flows out of (the node itself, or the argument of a call that
// defines it).
//
// A symbol is a variable (the declaration) or a member path of one, such as
// data['k'] or self.items (Joern's CallCode definitions). root is the variable the
// symbol belongs to and code is the member path, empty for the variable itself.
// rebinds is set when the definition replaces the variable, which also replaces
// every member of the old value.
type definition struct {
	symbol, node, source, root schema.NodeID
	code                       string
	rebinds                    bool
	// call is set when the definition is the one a call makes of an argument that its callee
	// may write: it covers the whole argument, whichever member the callee stored into.
	call bool
}

func (runner *runner) reachingDefinitions() {
	predecessors, err := runner.cfg.ReverseContext(runner.ctx, runner.store.NodeCount())
	if err != nil {
		runner.err = err
		return
	}
	positions := make([]uint32, int(runner.store.NodeCount())+1)
	for _, method := range runner.index.Methods {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		nodes := []schema.NodeID{method}
		positions[method] = 1
		for head := 0; head < len(nodes); head++ {
			for _, target := range runner.cfg.Out(nodes[head]) {
				if runner.index.Owner[target] == method && positions[target] == 0 {
					positions[target] = uint32(len(nodes) + 1)
					nodes = append(nodes, target)
				}
			}
		}
		var aliases map[schema.NodeID]schema.NodeID
		if runner.language == languageC {
			aliases = runner.pointerAliases(method)
		}
		var definitions []definition
		generated := make(map[schema.NodeID][]int)
		bySymbol := make(map[schema.NodeID][]int)
		byRoot := make(map[schema.NodeID][]int)
		pathSymbols := make(map[string]schema.NodeID)
		add := func(symbol, node, from schema.NodeID, rebinds bool) {
			if symbol == 0 {
				return
			}
			position := len(definitions)
			definitions = append(definitions, definition{symbol: symbol, node: node, source: from, root: symbol, rebinds: rebinds})
			generated[node] = append(generated[node], position)
			bySymbol[symbol] = append(bySymbol[symbol], position)
		}
		// addPath defines a member path. All definitions of one path in the method
		// share a symbol, so a later store to the path replaces the earlier ones.
		addPath := func(path, node, from schema.NodeID) {
			root, code, ok := runner.memberPath(path)
			if !ok {
				return
			}
			key := fmt.Sprintf("%d\x00%s", root, code)
			symbol := pathSymbols[key]
			if symbol == 0 {
				symbol = path
				pathSymbols[key] = symbol
			}
			position := len(definitions)
			definitions = append(definitions, definition{symbol: symbol, node: node, source: from, root: root, code: code})
			generated[node] = append(generated[node], position)
			bySymbol[symbol] = append(bySymbol[symbol], position)
			// Joern's killIndex lets a new binding of the variable kill the attribute
			// paths of its old value but not the subscripts (it keeps data['k'] after
			// data = {}), and so does this.
			if isFieldOperator(runner.name(path)) {
				byRoot[root] = append(byRoot[root], position)
			}
		}
		for _, node := range nodes {
			switch runner.kind(node) {
			case schema.MethodParameterIn:
				add(node, node, node, false)
			case schema.Call:
				if strings.HasPrefix(runner.name(node), "<operator>.assignment") {
					target := runner.index.Argument(node, 1)
					for _, identifier := range runner.patternIdentifiers(target) {
						// "p = &s" again, where p only ever points to s, rebinds nothing: what was
						// stored through p is still stored in s (Joern keeps the alias).
						pointee := runner.addressTarget(runner.index.Argument(node, 2))
						stable := pointee != 0 && aliases[runner.refs[identifier]] == pointee
						add(runner.refs[identifier], node, node, !stable)
					}
					addPath(target, node, target)
				}
				if isUpdateOperator(runner.name(node)) {
					// ++ and -- write their operand, which is read first.
					target := runner.index.Argument(node, 1)
					if runner.kind(target) == schema.Identifier {
						add(runner.refs[target], node, node, true)
					} else {
						addPath(target, node, node)
					}
				}
				for _, argument := range runner.definedArguments(node) {
					first := len(definitions)
					if runner.kind(argument) == schema.Identifier {
						add(runner.refs[argument], node, argument, false)
					} else {
						addPath(argument, node, argument)
					}
					for position := first; position < len(definitions); position++ {
						definitions[position].call = true
					}
				}
			case schema.ControlStructure:
				if runner.language == languagePython && runner.store.String(node, schema.ControlStructureType) == "FOR" {
					children := runner.index.AST(node)
					if len(children) > 0 {
						for _, identifier := range runner.patternIdentifiers(children[0]) {
							add(runner.refs[identifier], node, node, true)
						}
					}
				}
			}
		}
		words := (len(definitions) + 63) / 64
		estimate := int64(len(nodes))*int64(words)*8 + int64(len(nodes))*64 + int64(len(definitions))*64
		if estimate > runner.options.MaxMethodBytes {
			runner.err = fmt.Errorf("reaching-def: method %q requires %d scratch bytes (budget %d)", runner.store.String(method, schema.FullName), estimate, runner.options.MaxMethodBytes)
			return
		}
		out := make([]uint64, len(nodes)*words)
		scratch := make([]uint64, words)
		queued := make([]bool, len(nodes))
		queue := make([]int, len(nodes)+1)
		head, tail := 0, 0
		enqueue := func(position int) {
			if !queued[position] {
				queue[tail] = position
				tail = (tail + 1) % len(queue)
				queued[position] = true
			}
		}
		for position := range nodes {
			enqueue(position)
		}
		steps := 0
		union := func(node schema.NodeID) {
			clear(scratch)
			for _, parent := range predecessors.Out(node) {
				if positions[parent] != 0 {
					row := out[int(positions[parent]-1)*words : int(positions[parent])*words]
					for i, value := range row {
						scratch[i] |= value
					}
				}
			}
		}
		for head != tail {
			position := queue[head]
			head = (head + 1) % len(queue)
			queued[position] = false
			node := nodes[position]
			steps++
			if steps&1023 == 0 {
				if err := runner.ctx.Err(); err != nil {
					runner.err = err
					return
				}
			}
			union(node)
			for _, def := range generated[node] {
				for _, killed := range bySymbol[definitions[def].symbol] {
					scratch[killed/64] &^= uint64(1) << uint(killed%64)
				}
				if definitions[def].rebinds {
					// Binding the variable again drops the attributes stored into its old value.
					for _, killed := range byRoot[definitions[def].symbol] {
						scratch[killed/64] &^= uint64(1) << uint(killed%64)
					}
				}
			}
			for _, def := range generated[node] {
				scratch[def/64] |= uint64(1) << uint(def%64)
			}
			row := out[position*words : (position+1)*words]
			changed := false
			for i, value := range scratch {
				if row[i] != value {
					row[i] = value
					changed = true
				}
			}
			if changed {
				for _, target := range runner.cfg.Out(node) {
					if positions[target] != 0 {
						enqueue(int(positions[target] - 1))
					}
				}
			}
		}
		// An out-parameter reads the parameter's value at the end of the method, and
		// always receives the in-parameter itself (Joern's addEdgesToMethodParameterOut).
		outOf := make(map[schema.NodeID]schema.NodeID)
		for _, member := range runner.index.AST(method) {
			if runner.kind(member) == schema.MethodParameterIn {
				cursor := runner.store.Out(member, schema.ParameterLink)
				for cursor.Next() {
					outOf[cursor.Node()] = member
				}
			}
		}
		for _, node := range nodes {
			var symbol schema.NodeID
			code := ""
			outParameter := false
			switch runner.kind(node) {
			case schema.Identifier:
				if runner.refs[node] == 0 || !runner.isRead(node) {
					continue
				}
				symbol = runner.refs[node]
			case schema.MethodParameterOut:
				symbol = outOf[node]
				if symbol == 0 {
					continue
				}
				runner.edge(schema.ReachingDef, symbol, node, runner.store.StringID(symbol, schema.Name))
				outParameter = true
			case schema.Call:
				// A member path that is evaluated reads the definitions of the path, of
				// the paths it contains or is contained in, and of the variable.
				root, text, ok := runner.memberPath(node)
				if !ok || runner.isStoreTarget(node) {
					continue
				}
				symbol, code = root, text
			default:
				continue
			}
			union(node)
			base := runner.isPathBase(node)
			label := runner.store.StringID(symbol, schema.Name)
			extent := code
			if runner.language == languageJava && base {
				extent = runner.accessExtent(node, code)
			}
			for word, value := range scratch {
				for value != 0 {
					bit := bits.TrailingZeros64(value)
					value &= value - 1
					def := definitions[word*64+bit]
					if def.source == node {
						continue
					}
					related := def.root == symbol && runner.related(def.code, code, base)
					if !related && aliases != nil {
						// A pointer that points to one variable shares its paths with it.
						switch {
						case aliases[def.root] == symbol:
							related = aliasedAccess(def.code, code, true, base)
						case aliases[symbol] == def.root:
							related = aliasedAccess(code, def.code, false, base)
						}
					}
					if !related {
						continue
					}
					property := label
					if runner.language == languageJava && def.root == symbol {
						property = runner.accessLabel(label, def, extent, outParameter)
					}
					runner.edge(schema.ReachingDef, def.source, node, property)
				}
			}
		}
		for _, node := range runner.index.Members(method) {
			runner.valueEdges(node)
		}
		for _, node := range nodes {
			positions[node] = 0
		}
		if runner.err != nil {
			return
		}
	}
}

func (runner *runner) patternIdentifiers(node schema.NodeID) []schema.NodeID {
	if node == 0 {
		return nil
	}
	if runner.kind(node) == schema.Identifier {
		return []schema.NodeID{node}
	}
	name := runner.name(node)
	if name != "<operator>.tuple_pattern" && name != "<operator>.list_pattern" && name != "<operator>.pattern_list" && name != "<operator>.tuple" && name != "<operator>.list" {
		return nil
	}
	var result []schema.NodeID
	for _, child := range runner.index.AST(node) {
		result = append(result, runner.patternIdentifiers(child)...)
	}
	return result
}
func (runner *runner) isRead(node schema.NodeID) bool {
	child := node
	for parent := runner.index.Parent[child]; parent != 0; parent = runner.index.Parent[parent] {
		if runner.kind(parent) == schema.Call && strings.HasPrefix(runner.name(parent), "<operator>.assignment") {
			if runner.index.Argument(parent, 1) == child && runner.name(parent) == "<operator>.assignment" {
				return false
			}
			return true
		}
		name := runner.name(parent)
		if !strings.HasSuffix(name, "_pattern") && name != "<operator>.pattern_list" {
			break
		}
		child = parent
	}
	return true
}
func (runner *runner) valueEdges(node schema.NodeID) {
	switch runner.kind(node) {
	case schema.Block:
		// A block used as an expression (a comprehension, a C++ new-expression) has the
		// value of its last expression.
		if parent := runner.index.Parent[node]; parent != 0 && runner.kind(parent) == schema.Call {
			children := runner.index.AST(node)
			for i := len(children) - 1; i >= 0; i-- {
				if runner.kind(children[i]) != schema.Local {
					runner.edge(schema.ReachingDef, children[i], node, 0)
					break
				}
			}
		}
	case schema.Unknown:
		for _, child := range runner.index.AST(node) {
			runner.edge(schema.ReachingDef, child, node, 0)
		}
	case schema.Return:
		for _, child := range runner.index.AST(node) {
			runner.edge(schema.ReachingDef, child, node, 0)
		}
		runner.edge(schema.ReachingDef, node, runner.index.Exit[runner.index.Owner[node]], 0)
	case schema.Call:
		name := runner.name(node)
		// Go: operators with their own value flow (channel send); see golink.go.
		if runner.language == languageGo && runner.goValueEdges(node) {
			return
		}
		if !strings.HasPrefix(name, "<operator>.") {
			if flows, kind := runner.summary(node); kind != summaryNone {
				runner.applySummary(node, flows, kind)
				return
			}
		}
		if strings.HasPrefix(name, "<operator>.assignment") {
			runner.edge(schema.ReachingDef, runner.index.Argument(node, 2), node, 0)
			// What is stored into a member path is the value of that path afterwards.
			if target := runner.index.Argument(node, 1); runner.isStoredPath(target) {
				runner.edge(schema.ReachingDef, runner.index.Argument(node, 2), target, 0)
			}
			if name != "<operator>.assignment" {
				runner.edge(schema.ReachingDef, runner.index.Argument(node, 1), node, 0)
			}
			return
		}
		runner.argumentFlows(node)
		if len(runner.callees.Out(node)) != 0 {
			return
		}
		sources, restricted := operatorResults[name]
		for _, argument := range runner.index.Arguments(node) {
			if runner.kind(argument) == schema.FieldIdentifier || runner.kind(argument) == schema.TypeRef {
				continue
			}
			if restricted && !slices.Contains(sources, runner.store.Int(argument, schema.ArgumentIndex)) {
				continue
			}
			runner.edge(schema.ReachingDef, argument, node, 0)
		}
	case schema.ControlStructure:
		if runner.language == languagePython && runner.store.String(node, schema.ControlStructureType) == "FOR" {
			children := runner.index.AST(node)
			if len(children) > 1 {
				runner.edge(schema.ReachingDef, children[1], node, 0)
			}
		}
	}
}

// definedArguments are the arguments that a call defines: identifiers of local
// variables and parameters, and member paths rooted at one. Joern's
// ReachingDefProblem generates a definition for every identifier and call
// argument of every call, because the callee may store into the object that an
// argument names (a receiver, a buffer). Goern follows it for the calls of
// functions and methods and for variables it can resolve to a declaration of
// the enclosing scope: a local variable or a parameter. Operators, calls that
// a flow summary models, and callee, module and import names define nothing.
func (runner *runner) definedArguments(call schema.NodeID) []schema.NodeID {
	// Go: a channel send defines the channel (golink.go).
	if runner.language == languageGo && runner.name(call) == "<operator>.send" {
		return runner.goSendTargets(call)
	}
	// JavaScript: new A(...) is a call of the constructor, which may store into the new object.
	if strings.HasPrefix(runner.name(call), "<operator>.") && runner.name(call) != "<operator>.new" {
		return nil
	}
	// A summarized call defines only the arguments that its flows write to.
	flows, kind := runner.summary(call)
	var written map[schema.NodeID]bool
	if kind != summaryNone {
		written = make(map[schema.NodeID]bool)
		for _, flow := range flows {
			if flow.To >= 0 {
				written[runner.index.Argument(call, flow.To)] = true
			}
		}
	}
	var result []schema.NodeID
	for _, argument := range runner.index.Arguments(call) {
		if kind != summaryNone && !written[argument] {
			continue
		}
		// Passing &x lets the callee write x (C): the variable inside is defined.
		if runner.kind(argument) == schema.Call && runner.name(argument) == "<operator>.addressOf" {
			if inner := runner.index.Argument(argument, 1); inner != 0 {
				argument = inner
			}
		}
		if _, _, ok := runner.memberPath(argument); ok {
			result = append(result, argument)
			continue
		}
		if runner.kind(argument) != schema.Identifier {
			continue
		}
		declaration := runner.refs[argument]
		switch runner.kind(declaration) {
		case schema.MethodParameterIn:
		case schema.Local:
			if runner.store.String(declaration, schema.ParserTypeName) == "import_binding" {
				continue
			}
		default:
			continue
		}
		result = append(result, argument)
	}
	return result
}

// operatorResults are the arguments of an operator that its result is computed from,
// where that is fewer than all of them: Joern's DefaultSemantics maps indexAccess
// (1, -1) and conditional (2, -1), (3, -1). The index of a subscript and the
// condition of a conditional only choose, they are not part of the value. An operator
// that is not listed has every argument flow to its result, as a call without
// semantics does in Joern.
var operatorResults = map[string][]int32{
	"<operator>.indexAccess": {1},
	// C: the subscript of a[i] and the condition of a ternary only choose.
	"<operator>.indirectIndexAccess": {1},
	"<operator>.conditional":         {2, 3},
}

type summaryKind uint8

const (
	summaryNone summaryKind = iota
	summaryRule             // a loaded rule: the call is modeled, not uncertain
	summaryName             // a built-in mutator summary of an unresolved call
)

// summary is the flow summary that describes a call: a loaded rule first, matched
// by the callee's full name or by name; otherwise, for a method call that
// resolves to no analyzed code, the built-in container mutators by name.
func (runner *runner) summary(call schema.NodeID) ([]semantics.Flow, summaryKind) {
	if runner.kind(call) != schema.Call || strings.HasPrefix(runner.name(call), "<operator>.") {
		return nil, summaryNone
	}
	fullName := runner.store.String(call, schema.MethodFullName)
	callees := runner.callees.Out(call)
	if len(callees) == 1 {
		fullName = runner.store.String(callees[0], schema.FullName)
	}
	if name := runner.java.libraryName(call); name != "" {
		fullName = name // the base graph keeps <unresolvedSignature>; the linker solved it
	}
	if flows, matched := runner.options.Semantics.Match(fullName, runner.name(call)); matched {
		return flows, summaryRule
	}
	if !runner.options.NoDefaultSemantics && len(callees) == 0 && runner.index.Argument(call, 0) != 0 {
		if flows, matched := runner.defaults.Match("", runner.name(call)); matched {
			return flows, summaryName
		}
	}
	return nil, summaryNone
}

// summarySources are the argument nodes that a flow reads from.
func (runner *runner) summarySources(call schema.NodeID, from int32) []schema.NodeID {
	if from != semantics.AnyArgument {
		if argument := runner.index.Argument(call, from); argument != 0 {
			return []schema.NodeID{argument}
		}
		return nil
	}
	var result []schema.NodeID
	for _, argument := range runner.index.Arguments(call) {
		if runner.store.Int(argument, schema.ArgumentIndex) != 0 && runner.kind(argument) != schema.FieldIdentifier {
			result = append(result, argument)
		}
	}
	return result
}

// applySummary adds the edges of a flow summary: into the call for a flow to the
// return value, into the argument that it names for a flow to a position. The
// target argument is a definition only when it is an identifier of a variable
// that the pass resolves (see definedArguments). A loaded rule makes the call
// modeled; a built-in summary leaves it unresolved and only adds NameModeledCall.
func (runner *runner) applySummary(call schema.NodeID, flows []semantics.Flow, kind summaryKind) {
	defined := make(map[schema.NodeID]bool)
	for _, argument := range runner.definedArguments(call) {
		defined[argument] = true
	}
	for _, flow := range flows {
		for _, source := range runner.summarySources(call, flow.From) {
			if flow.To == -1 {
				runner.edge(schema.ReachingDef, source, call, 0)
			} else if target := runner.index.Argument(call, flow.To); target != 0 && target != source && defined[target] {
				runner.edge(schema.ReachingDef, source, target, 0)
			}
		}
	}
	if runner.err != nil {
		return
	}
	flags := runner.store.Byte(call, schema.Flags)
	if kind == summaryRule {
		runner.err = runner.overlay.SetByte(call, schema.Flags, (flags&^UnknownCall)|ModeledCall)
	} else {
		runner.err = runner.overlay.SetByte(call, schema.Flags, flags|NameModeledCall)
	}
}

// argumentFlows links every argument of a call to the identifier arguments that
// the call defines (Joern's "for all calls, assume that input arguments taint
// corresponding output arguments"): what is passed in may be stored into the
// receiver or into another argument. The edge stays inside the call site and
// binds no formal, so it does not break matched call contexts; the argument to
// result edge of an unresolved call is added separately.
func (runner *runner) argumentFlows(call schema.NodeID) {
	if _, kind := runner.summary(call); kind != summaryNone || runner.options.NoArgumentAssumption {
		return
	}
	targets := runner.definedArguments(call)
	if len(targets) == 0 || len(runner.callees.Out(call)) != 0 {
		return
	}
	property, err := runner.overlay.Intern(AssumedEdge)
	if err != nil {
		runner.err = err
		return
	}
	for _, argument := range runner.index.Arguments(call) {
		if runner.kind(argument) == schema.FieldIdentifier {
			continue
		}
		for _, target := range targets {
			if target != argument && runner.index.Parent[target] != argument {
				runner.edge(schema.ReachingDef, argument, target, property)
			}
		}
	}
}

// memberRoot is the declaration of the variable at the root of an attribute or
// subscript target (a.b[c].d is rooted at a), or zero when the target is not one.
func (runner *runner) memberRoot(target schema.NodeID) schema.NodeID {
	member := false
	for depth := 0; target != 0 && depth < 16; depth++ {
		switch {
		case runner.kind(target) == schema.Identifier:
			if member {
				return runner.refs[target]
			}
			return 0
		case runner.kind(target) == schema.Call && isMemberOperator(runner.name(target)):
			member = true
			target = runner.index.Argument(target, 1)
		default:
			return 0
		}
	}
	return 0
}

// memberPath recognizes a member path: attribute and subscript accesses rooted at
// a local variable or parameter, as in data['k'] or self.items. It returns the
// variable and the code of the path.
func (runner *runner) memberPath(node schema.NodeID) (schema.NodeID, string, bool) {
	if node == 0 || runner.kind(node) != schema.Call {
		return 0, "", false
	}
	if !isMemberOperator(runner.name(node)) {
		return 0, "", false
	}
	if runner.language == languageJava {
		return runner.javaMemberPath(node)
	}
	if runner.cLikeAccess() { // C and Go share the access-path algebra
		root, key, ok := runner.accessKey(node)
		// An Identifier root is a variable nothing declares (see linkC).
		if !ok || (runner.kind(root) != schema.Local && runner.kind(root) != schema.MethodParameterIn && runner.kind(root) != schema.Identifier) {
			return 0, "", false
		}
		return root, key, true
	}
	root := runner.memberRoot(node)
	switch runner.kind(root) {
	case schema.MethodParameterIn:
	case schema.Local:
		if runner.store.String(root, schema.ParserTypeName) == "import_binding" {
			return 0, "", false
		}
	default:
		return 0, "", false
	}
	return root, runner.store.String(node, schema.Code), true
}

// isStoreTarget reports whether the node is the target of a plain assignment, which
// writes it without reading it.
func (runner *runner) isStoreTarget(node schema.NodeID) bool {
	parent := runner.index.Parent[node]
	return parent != 0 && runner.kind(parent) == schema.Call && runner.name(parent) == "<operator>.assignment" &&
		runner.index.Argument(parent, 1) == node
}

// isPathBase reports whether a node is the object part of a member path, the data of
// data['k'] or the a.b of a.b['k']. What reaches it goes on into the path, so it may
// only carry what the path itself could see.
func (runner *runner) isPathBase(node schema.NodeID) bool {
	parent := runner.index.Parent[node]
	if parent == 0 || runner.kind(parent) != schema.Call {
		return false
	}
	name := runner.name(parent)
	return isMemberOperator(name) && runner.index.Argument(parent, 1) == node
}

// isMemberOperator recognizes the operators that build an access path: Python's
// attribute and subscript, and C's ".", "->", "[]" and "*".
func isMemberOperator(name string) bool {
	switch name {
	case "<operator>.fieldAccess", "<operator>.indexAccess", "<operator>.indirectFieldAccess",
		"<operator>.indirectIndexAccess", "<operator>.indirection":
		return true
	}
	return false
}

// isFieldOperator is a member operator that a new binding of the variable kills
// (Joern's killIndex keeps the index accesses).
func isFieldOperator(name string) bool {
	return name == "<operator>.fieldAccess" || name == "<operator>.indirectFieldAccess"
}

// isUpdateOperator is C's ++ and --, which write their operand.
func isUpdateOperator(name string) bool {
	switch name {
	case "<operator>.preIncrement", "<operator>.postIncrement", "<operator>.preDecrement", "<operator>.postDecrement":
		return true
	}
	return false
}

// relatedPaths reports whether a definition of the member path written is seen by a
// use of the member path read (Joern's sameVariable, isContainer and isPart): the
// definition is of the variable itself (empty path), of the same path, or of a path
// that contains the use. A definition of a path inside the use is seen too (a stored
// item reaches the container), unless the use is only the base of a longer path: then
// it would be passed on to the sibling paths of the stored one.
func relatedPaths(written, read string, base bool) bool {
	switch {
	case written == "" || written == read:
		return true
	case read == "":
		return !base
	}
	return containsPath(written, read) || (!base && containsPath(read, written))
}

// related is relatedPaths for the language of the graph.
func (runner *runner) related(written, read string, base bool) bool {
	if runner.cLikeAccess() {
		return relatedAccess(written, read, base)
	}
	return relatedPaths(written, read, base)
}

// containsPath reports whether outer is a prefix of inner that ends at a member
// boundary.
func containsPath(outer, inner string) bool {
	if len(inner) <= len(outer) || inner[:len(outer)] != outer {
		return false
	}
	return inner[len(outer)] == '.' || inner[len(outer)] == '[' || strings.HasPrefix(inner[len(outer):], "->")
}

// isStoredPath reports whether a node is a member path that an assignment writes.
func (runner *runner) isStoredPath(node schema.NodeID) bool {
	_, _, ok := runner.memberPath(node)
	return ok
}

// samePathInOneMethod reports whether a store and a read are of the same member path
// of a parameter that the method never reassigns, in the same method. The reaching
// definitions of the read are then exact (they follow the order, branches and
// overwrites), so the order-blind field-based edge between them would only add the
// stores that cannot reach the read.
func (runner *runner) samePathInOneMethod(store, read schema.NodeID) bool {
	if runner.index.Owner[store] != runner.index.Owner[read] {
		return false
	}
	storeRoot, storeCode, ok := runner.memberPath(runner.index.Argument(store, 1))
	if !ok {
		return false
	}
	readRoot, readCode, ok := runner.memberPath(read)
	return ok && storeRoot == readRoot && storeCode == readCode && runner.kind(storeRoot) == schema.MethodParameterIn &&
		len(runner.resolve.definitions[storeRoot]) == 0
}
