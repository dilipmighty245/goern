//go:build cgo

package python

import (
	"fmt"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// A comprehension is lowered as pysrc2cpg does (createComprehensionLowering):
//
//	[elt for x in it if cond]  =>  { tmp = []; for x in it: if cond: tmp.append(elt); tmp }
//
// with tmp.add(elt) for a set, tmp[key] = value for a dictionary, and
// <operator>.genExp for a generator expression (which, like Joern, is evaluated
// eagerly). The names a comprehension binds belong to the comprehension, not to the
// enclosing function (an outer variable of the same name is untouched), so they are
// renamed within it: the identifier keeps its code and gets a name that no other
// variable has, and a local of that name is declared in the function.

// comprehensionScope is the names a comprehension binds, by the name they are given.
type comprehensionScope map[string]string

func (creator *creator) comprehension(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	creator.comprehensions++
	id := creator.comprehensions
	block := creator.add(schema.Block, node, parent, current, "")
	creator.string(block, schema.ParserTypeName, node.Kind())
	tmp := fmt.Sprintf("tmp%d", id)
	local := creator.add(schema.Local, node, current.owner, current, tmp)
	creator.string(local, schema.Name, tmp)
	literal := map[string]string{"list_comprehension": "<operator>.listLiteral", "set_comprehension": "<operator>.setLiteral",
		"dictionary_comprehension": "<operator>.dictLiteral", "generator_expression": "<operator>.genExp"}[node.Kind()]
	init := creator.call(node, block, current, "<operator>.assignment")
	creator.argument(init, creator.tmpIdentifier(node, tmp, init, current), 1, "")
	creator.argument(init, creator.call(node, init, current, literal), 2, "")
	// The clauses in order: each for_in_clause opens a loop, the if_clauses after it guard what follows.
	var clauses []*ts.Node
	body := field(node, "body")
	for i := uint(0); i < node.NamedChildCount(); i++ {
		switch child := node.NamedChild(i); child.Kind() {
		case "for_in_clause", "if_clause":
			clauses = append(clauses, child)
		}
	}
	scopes := len(creator.bound)
	creator.loops(node, body, tmp, clauses, 0, block, current, id)
	creator.bound = creator.bound[:scopes]
	creator.tmpIdentifier(node, tmp, block, current)
	return block
}

func (creator *creator) tmpIdentifier(node *ts.Node, name string, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Identifier, node, parent, current, name)
	creator.string(handle, schema.Name, name)
	return handle
}

// loops lowers clauses[position:] below parent and, innermost, the element.
func (creator *creator) loops(node, body *ts.Node, tmp string, clauses []*ts.Node, position int, parent graph.Handle, current *scope, id int) {
	if creator.err != nil {
		return
	}
	if position == len(clauses) {
		creator.element(node, body, tmp, parent, current)
		return
	}
	clause := clauses[position]
	if clause.Kind() == "if_clause" {
		guard := creator.add(schema.ControlStructure, clause, parent, current, creator.text(clause))
		creator.string(guard, schema.ControlStructureType, "IF")
		creator.string(guard, schema.ParserTypeName, clause.Kind())
		creator.edge(schema.Condition, guard, creator.expression(clause.NamedChild(0), guard, current))
		inner := creator.add(schema.Block, clause, guard, current, "")
		creator.loops(node, body, tmp, clauses, position+1, inner, current, id)
		return
	}
	loop := creator.add(schema.ControlStructure, clause, parent, current, creator.text(clause))
	creator.string(loop, schema.ControlStructureType, "FOR")
	creator.string(loop, schema.ParserTypeName, clause.Kind())
	// The loop's children are the target and then the iterable, as for a for statement. The
	// target is lowered with its names bound; the iterable is evaluated before they are, so
	// it is lowered without them; what follows sees them.
	left, right := field(clause, "left"), field(clause, "right")
	scoped := creator.bind(left, current, id)
	creator.bound = append(creator.bound, scoped)
	creator.expression(left, loop, current)
	creator.bound = creator.bound[:len(creator.bound)-1]
	creator.expression(right, loop, current)
	creator.bound = append(creator.bound, scoped)
	block := creator.add(schema.Block, clause, loop, current, "")
	creator.loops(node, body, tmp, clauses, position+1, block, current, id)
}

// bind declares the variables a for_in_clause target binds, under names of their
// own, and returns them.
func (creator *creator) bind(target *ts.Node, current *scope, id int) comprehensionScope {
	scoped := comprehensionScope{}
	var walk func(*ts.Node)
	walk = func(pattern *ts.Node) {
		if pattern == nil {
			return
		}
		switch pattern.Kind() {
		case "identifier":
			name := creator.text(pattern)
			if _, done := scoped[name]; !done {
				renamed := fmt.Sprintf("%s<comp%d>", name, id)
				scoped[name] = renamed
				local := creator.add(schema.Local, pattern, current.owner, current, renamed)
				creator.string(local, schema.Name, renamed)
				current.locals[renamed] = true
			}
		case "attribute", "subscript":
		default:
			for i := uint(0); i < pattern.NamedChildCount(); i++ {
				walk(pattern.NamedChild(i))
			}
		}
	}
	walk(target)
	return scoped
}

// element is the innermost statement: the append, add or store of the element.
func (creator *creator) element(node, body *ts.Node, tmp string, parent graph.Handle, current *scope) {
	switch node.Kind() {
	case "dictionary_comprehension":
		store := creator.call(node, parent, current, "<operator>.assignment")
		access := creator.call(node, store, current, "<operator>.indexAccess")
		creator.argument(access, creator.tmpIdentifier(node, tmp, access, current), 1, "")
		creator.argument(access, creator.expression(field(body, "key"), access, current), 2, "")
		creator.argument(store, access, 1, "")
		creator.argument(store, creator.expression(field(body, "value"), store, current), 2, "")
	default:
		name := "append"
		if node.Kind() == "set_comprehension" {
			name = "add"
		}
		call := creator.call(node, parent, current, name)
		receiver := creator.tmpIdentifier(node, tmp, call, current)
		creator.argument(call, receiver, 0, "")
		creator.edge(schema.Receiver, call, receiver)
		creator.argument(call, creator.expression(body, call, current), 1, "")
	}
}

// renamed is the name a variable has inside the comprehensions that bind it.
func (creator *creator) renamed(name string) string {
	for i := len(creator.bound) - 1; i >= 0; i-- {
		if renamed, ok := creator.bound[i][name]; ok {
			return renamed
		}
	}
	return name
}
