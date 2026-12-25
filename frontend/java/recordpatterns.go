//go:build cgo

package java

import (
	"strconv"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// recordPlan collects the parts of the match expression of one record pattern, in the order they
// are evaluated: the type checks, then the assignments that bind the components to their variables.
type recordPlan struct {
	checks []func(parent graph.Handle) graph.Handle
	binds  []func(parent graph.Handle) graph.Handle
	// scoped are the bindings to declare in the scope once the match is lowered, so that the value
	// being matched is not resolved against a binding that shadows a field of the same name.
	scoped []scopedBinding
}

type scopedBinding struct{ name, typeName string }

// recordSubject is how the planning code refers to the value being matched. first lowers its first
// use, which may evaluate an expression (the left side of instanceof, or an accessor call assigned
// to a temporary); ref lowers every later use.
type recordSubject struct {
	first, ref func(parent graph.Handle) graph.Handle
	typeName   string
	// text is the source text of the matched expression; temporary is the name of the LOCAL that
	// holds its value when it is not a plain name.
	text, temporary string
}

// recordMatch lowers `value instanceof R(c1, c2)` or a `case R(c1, c2)` label as javasrc2cpg does:
// the type checks joined by logical-and, and as the last operand a block that assigns each
// component, read through its accessor on the value cast to the record, to its binding variable and
// then yields true. A nested record pattern is matched through a temporary `$objN` that holds the
// component value. A binding is a LOCAL of localParent; with localParent 0, none is created.
func (creator *creator) recordMatch(pattern *ts.Node, subject recordSubject, code string, parent graph.Handle, localParent graph.Handle, current *scope) graph.Handle {
	var plan recordPlan
	creator.planRecord(pattern, subject, localParent, current, &plan, true)
	return creator.assembleMatch(pattern, &plan, code, parent, current)
}

// typeMatch lowers `value instanceof T name` and `case T name` the same way: the type check, then a
// block that assigns the value, cast to T, to the binding.
func (creator *creator) typeMatch(native, typeNode, nameNode *ts.Node, subject recordSubject, checkCode, code string, parent graph.Handle, localParent graph.Handle, current *scope) graph.Handle {
	var plan recordPlan
	typeName := creator.typeText(typeNode)
	name := creator.text(nameNode)
	first := subject.first
	plan.checks = append(plan.checks, func(parent graph.Handle) graph.Handle {
		call := creator.operator(native, parent, current, "<operator>.instanceOf", checkCode, "boolean")
		creator.argument(call, first(call), 1, "")
		creator.argument(call, creator.typeRef(typeNode, call, current, creator.text(typeNode), typeName), 2, "")
		return call
	})
	creator.patternLocalNode(nameNode, localParent, current, name, typeName, &plan, true)
	plan.binds = append(plan.binds, func(parent graph.Handle) graph.Handle {
		assignment := creator.operator(nameNode, parent, current, "<operator>.assignment", name+" = ("+typeName+")", typeName)
		creator.argument(assignment, creator.identifier(nameNode, assignment, current, name, typeName), 1, "")
		value := func(parent graph.Handle) graph.Handle {
			if subject.typeName == typeName {
				return subject.ref(parent)
			}
			cast := creator.operator(typeNode, parent, current, "<operator>.cast", "("+typeName+")", typeName)
			creator.argument(cast, creator.typeRef(typeNode, cast, current, typeName, typeName), 1, "")
			creator.argument(cast, subject.ref(cast), 2, "")
			return cast
		}
		creator.argument(assignment, value(assignment), 2, "")
		return assignment
	})
	return creator.assembleMatch(native, &plan, code, parent, current)
}

// assembleMatch builds the logical-and of the plan's checks and its assignment block.
func (creator *creator) assembleMatch(native *ts.Node, plan *recordPlan, code string, parent graph.Handle, current *scope) graph.Handle {
	if len(plan.checks) == 0 {
		return creator.unknown(native, parent, current)
	}
	top := creator.operator(native, parent, current, "<operator>.logicalAnd", code, "boolean")
	var fold func(count int, parent graph.Handle) graph.Handle
	fold = func(count int, parent graph.Handle) graph.Handle {
		if count == 0 {
			return plan.checks[0](parent)
		}
		both := creator.operator(native, parent, current, "<operator>.logicalAnd", "", "boolean")
		creator.argument(both, fold(count-1, both), 1, "")
		creator.argument(both, plan.checks[count](both), 2, "")
		return both
	}
	creator.argument(top, fold(len(plan.checks)-1, top), 1, "")
	assignments := creator.block(native, top, current, "")
	for _, bind := range plan.binds {
		bind(assignments)
	}
	creator.literal(nil, assignments, current, "true", "boolean")
	creator.argument(top, assignments, 2, "")
	creator.declareBindings(plan, current)
	return top
}

func (creator *creator) declareBindings(plan *recordPlan, current *scope) {
	if current == nil {
		return
	}
	for _, binding := range plan.scoped {
		current.declare(binding.name, binding.typeName)
	}
}

// patternLocalNode creates the LOCAL of a pattern variable in localParent, once for each name and
// type in that parent: a second case that binds the same name reuses it, as javasrc2cpg does.
func (creator *creator) patternLocalNode(native *ts.Node, localParent graph.Handle, current *scope, name, typeName string, plan *recordPlan, scoped bool) {
	if localParent == 0 {
		return
	}
	if scoped {
		plan.scoped = append(plan.scoped, scopedBinding{name, typeName})
	}
	key := patternKey{localParent, name, typeName}
	if creator.patternLocals[key] {
		return
	}
	creator.patternLocals[key] = true
	node := creator.add(schema.Local, native, localParent, current, name)
	creator.string(node, schema.Name, name)
	creator.typed(node, typeName)
}

type patternKey struct {
	parent         graph.Handle
	name, typeName string
}

// recordTypeName is the full name of the type a record pattern names. Its name is a plain identifier
// in the grammar, so it is resolved here like a type name.
func (creator *creator) recordTypeName(node *ts.Node) string {
	switch node.Kind() {
	case "identifier", "type_identifier":
		return creator.resolveName(creator.text(node))
	case "generic_type":
		if parts := children(node); len(parts) > 0 {
			return creator.recordTypeName(parts[0])
		}
	}
	return creator.typeText(node)
}

func (creator *creator) planRecord(pattern *ts.Node, subject recordSubject, localParent graph.Handle, current *scope, plan *recordPlan, emit bool) {
	parts := children(pattern)
	body := childOfKind(pattern, "record_pattern_body")
	if len(parts) == 0 || body == nil {
		return
	}
	typeNode := parts[0]
	recordType := creator.recordTypeName(typeNode)
	var components []param
	if info := creator.byName[recordType]; info != nil && info.node != nil {
		creator.withTypeParameters(info.tparams, func() {
			components = creator.parameters(field(info.node, "parameters"))
		})
	}
	if emit {
		first := subject.first
		plan.checks = append(plan.checks, func(parent graph.Handle) graph.Handle {
			call := creator.operator(pattern, parent, current, "<operator>.instanceOf", creator.text(typeNode), "boolean")
			creator.argument(call, first(call), 1, "")
			creator.argument(call, creator.typeRef(typeNode, call, current, creator.text(typeNode), recordType), 2, "")
			return call
		})
	}
	// Every later use of the value reads the record through a cast to the record type.
	recordRef := func(parent graph.Handle) graph.Handle {
		if subject.typeName == recordType {
			return subject.ref(parent)
		}
		cast := creator.operator(pattern, parent, current, "<operator>.cast", "("+recordType+")", recordType)
		creator.argument(cast, creator.typeRef(typeNode, cast, current, recordType, recordType), 1, "")
		creator.argument(cast, subject.ref(cast), 2, "")
		return cast
	}
	accessor := func(parent graph.Handle, component param) graph.Handle {
		signature := component.typeName + "()"
		call := creator.methodCall(pattern, parent, current, component.name+"()", component.name, recordType+"."+component.name+":"+signature, signature, component.typeName, "dynamic")
		creator.receiver(call, recordRef(call))
		return call
	}
	position := 0
	for _, part := range children(body) {
		switch part.Kind() {
		case "underscore_pattern", "record_pattern_component", "record_pattern":
		default:
			continue
		}
		index := position
		position++
		available := emit && index < len(components)
		declared := "ANY"
		if index < len(components) {
			declared = components[index].typeName
		}
		switch part.Kind() {
		case "record_pattern_component":
			bindingType, name := creator.componentBinding(part, declared)
			if name == "" {
				continue
			}
			creator.patternLocalNode(part, localParent, current, name, bindingType, plan, true)
			if !available {
				continue
			}
			component := components[index]
			plan.binds = append(plan.binds, func(parent graph.Handle) graph.Handle {
				assignment := creator.operator(part, parent, current, "<operator>.assignment", name+" = "+component.name+"()", bindingType)
				creator.argument(assignment, creator.identifier(part, assignment, current, name, bindingType), 1, "")
				creator.argument(assignment, accessor(assignment, component), 2, "")
				return assignment
			})
		case "record_pattern":
			nestedType := creator.recordTypeName(children(part)[0])
			if !available {
				creator.planRecord(part, recordSubject{typeName: nestedType}, localParent, current, plan, false)
				continue
			}
			temporary := "$obj" + strconv.Itoa(creator.patternTemps)
			creator.patternTemps++
			creator.patternLocalNode(part, localParent, current, temporary, nestedType, plan, false)
			component := components[index]
			nested := recordSubject{
				typeName: nestedType,
				ref: func(parent graph.Handle) graph.Handle {
					return creator.identifier(part, parent, current, temporary, nestedType)
				},
				first: func(parent graph.Handle) graph.Handle {
					assignment := creator.operator(part, parent, current, "<operator>.assignment", temporary+" = "+component.name+"()", component.typeName)
					creator.argument(assignment, creator.identifier(part, assignment, current, temporary, nestedType), 1, "")
					creator.argument(assignment, accessor(assignment, component), 2, "")
					return assignment
				},
			}
			creator.planRecord(part, nested, localParent, current, plan, true)
		}
	}
}

// componentBinding is the type and name a record pattern component binds: `var` takes the type the
// record declares for that component.
func (creator *creator) componentBinding(component *ts.Node, declared string) (typeName, name string) {
	var typeNode *ts.Node
	for _, part := range children(component) {
		if part.Kind() == "identifier" {
			name = creator.text(part)
		} else if typeNode == nil {
			typeNode = part
		}
	}
	if typeNode == nil || strings.TrimSpace(creator.text(typeNode)) == "var" {
		return declared, name
	}
	return creator.typeText(typeNode), name
}

// recordSubjectOf is the subject of a match against the value of expression: a name is referred to
// again by name; any other expression is evaluated once into a temporary.
func (creator *creator) recordSubjectOf(expression *ts.Node, localParent graph.Handle, current *scope) recordSubject {
	subject := recordSubject{typeName: "ANY", text: creator.text(expression)}
	if expression.Kind() == "identifier" {
		name := creator.text(expression)
		subject.first = func(parent graph.Handle) graph.Handle {
			handle := creator.expression(expression, parent, current)
			subject.typeName = creator.typeOf(handle)
			return handle
		}
		subject.ref = func(parent graph.Handle) graph.Handle {
			return creator.identifier(expression, parent, current, name, subject.typeName)
		}
		return subject
	}
	temporary := "$obj" + strconv.Itoa(creator.patternTemps)
	creator.patternTemps++
	subject.typeName = "java.lang.Object"
	subject.temporary = temporary
	if localParent != 0 {
		var none recordPlan
		creator.patternLocalNode(expression, localParent, current, temporary, subject.typeName, &none, false)
	}
	subject.first = func(parent graph.Handle) graph.Handle {
		assignment := creator.operator(expression, parent, current, "<operator>.assignment", temporary+" = "+creator.text(expression), subject.typeName)
		creator.argument(assignment, creator.identifier(expression, assignment, current, temporary, subject.typeName), 1, "")
		creator.argument(assignment, creator.expression(expression, assignment, current), 2, "")
		return assignment
	}
	subject.ref = func(parent graph.Handle) graph.Handle {
		return creator.identifier(expression, parent, current, temporary, subject.typeName)
	}
	return subject
}
