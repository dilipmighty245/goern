package passes

import (
	"fmt"
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

// fall is the body of the next clause of a Go switch (the target of fallthrough).
type loopTargets struct{ stop, next, fall schema.NodeID }
type cfgBuilder struct {
	runner *runner
	pairs  []uint64
	exit   schema.NodeID
	// leave is where a return statement continues: the first out-parameter of the
	// method (Joern's CFG places the out-parameters between the body and the exit),
	// or the exit when there is none.
	leave schema.NodeID
	depth int
	// labels maps a label of the method being built to its JUMP_TARGET (C goto).
	labels map[string]schema.NodeID
	// golabels is the Go label state (gocfg.go).
	golabels goLabels
	// java is the Java label state (javacfg.go).
	java javaLabels
}

func (runner *runner) buildCFG() {
	builder := cfgBuilder{runner: runner}
	for _, method := range runner.index.Methods {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		builder.exit = runner.index.Exit[method]
		if builder.exit == 0 {
			runner.err = fmt.Errorf("cfg: method %d has no METHOD_RETURN", method)
			return
		}
		builder.leave = builder.exit
		builder.labels = nil
		if runner.language == languageC || runner.language == languageGo {
			for _, member := range runner.index.Members(method) {
				if runner.kind(member) == schema.JumpTarget {
					if builder.labels == nil {
						builder.labels = make(map[string]schema.NodeID)
					}
					builder.labels[runner.name(member)] = member
				}
			}
		}
		for _, child := range runner.index.AST(method) {
			if runner.kind(child) == schema.MethodParameterOut {
				builder.leave = child
				break
			}
		}
		entry := builder.sequence(runner.index.AST(method), builder.exit, loopTargets{})
		builder.edge(method, entry)
		if runner.err != nil {
			return
		}
	}
	runner.cfg = analysis.BuildRelation(runner.store.NodeCount(), builder.pairs)
	for node := schema.NodeID(1); uint32(node) <= runner.store.NodeCount(); node++ {
		for _, target := range runner.cfg.Out(node) {
			runner.edge(schema.CFG, node, target, 0)
		}
	}
}
func (builder *cfgBuilder) edge(source, target schema.NodeID) {
	if source == 0 || target == 0 || builder.runner.err != nil {
		return
	}
	if uint64(len(builder.pairs)) >= uint64(builder.runner.options.MaxEdges) {
		builder.runner.err = fmt.Errorf("cfg: edge budget exceeded")
		return
	}
	builder.pairs = append(builder.pairs, analysis.Pair(source, target))
}
func (builder *cfgBuilder) sequence(nodes []schema.NodeID, follow schema.NodeID, loop loopTargets) schema.NodeID {
	if builder.runner.language == languageJava || builder.runner.language == languageJS {
		return builder.javaSequence(nodes, follow, loop)
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		follow = builder.statement(nodes[i], follow, loop)
	}
	return follow
}
func (builder *cfgBuilder) statement(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner := builder.runner
	if runner.err != nil {
		return follow
	}
	builder.depth++
	defer func() { builder.depth-- }()
	if builder.depth > 1024 {
		runner.err = fmt.Errorf("cfg: AST nesting exceeds 1024")
		return follow
	}
	switch runner.kind(node) {
	case schema.Local, schema.MethodReturn, schema.Method, schema.TypeDecl, schema.Annotation, schema.Modifier, schema.TypeRef:
		return follow
	case schema.Block:
		if runner.language == languageGo && runner.store.String(node, schema.CanonicalName) == "multi_assign" {
			return builder.goMultiAssign(node, follow, loop)
		}
		return builder.sequence(runner.index.AST(node), follow, loop)
	case schema.JumpTarget:
		// Go: a label leads to its statement. C keeps treating it as a plain node.
		if runner.language == languageGo && runner.store.String(node, schema.ParserTypeName) == "label" {
			return builder.goLabel(node, follow, loop)
		}
		return builder.expression(node, follow, loop)
	case schema.Return:
		builder.edge(node, builder.leave)
		return builder.sequence(runner.index.AST(node), node, loop)
	case schema.ControlStructure:
		return builder.control(node, follow, loop)
	default:
		if runner.kind(node) == schema.Unknown {
			builder.edge(node, follow)
			return builder.sequence(runner.index.AST(node), node, loop)
		}
		return builder.expression(node, follow, loop)
	}
}
func (builder *cfgBuilder) expression(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner := builder.runner
	if runner.kind(node) == schema.FieldIdentifier {
		return follow
	}
	builder.edge(node, follow)
	if runner.kind(node) != schema.Call {
		return node
	}
	arguments := runner.index.Arguments(node)
	if strings.HasPrefix(runner.name(node), "<operator>.assignment") {
		right := runner.index.Argument(node, 2)
		left := runner.index.Argument(node, 1)
		entry := builder.statement(right, node, loop)
		if runner.kind(left) != schema.Identifier || runner.name(node) != "<operator>.assignment" {
			entry = builder.statement(left, entry, loop)
		}
		return entry
	}
	// Both possible short-circuit outcomes lead to the operator result, while
	// only one evaluates the right operand. Branch predicates remain unproven.
	if (runner.name(node) == "<operator>.logicalAnd" || runner.name(node) == "<operator>.logicalOr") && len(arguments) == 2 {
		right := builder.statement(arguments[1], node, loop)
		left := builder.statement(arguments[0], right, loop)
		builder.edge(arguments[0], node)
		return left
	}
	return builder.sequence(arguments, node, loop)
}
func (builder *cfgBuilder) control(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner, index := builder.runner, builder.runner.index
	control := runner.store.String(node, schema.ControlStructureType)
	children := index.AST(node)
	if runner.language == languageGo {
		if entry, handled := builder.goControl(node, control, follow, loop); handled {
			return entry
		}
	}
	if runner.language == languageJava {
		if entry, handled := builder.javaControl(node, control, follow, loop); handled {
			return entry
		}
	}
	if runner.language == languageJS {
		if entry, handled := builder.jsControl(node, control, follow, loop); handled {
			return entry
		}
	}
	if runner.language == languageC {
		switch control {
		case "FOR":
			return builder.forLoop(node, follow, loop)
		case "DO":
			return builder.doLoop(node, follow, loop)
		case "SWITCH":
			return builder.switchStatement(node, follow, loop)
		case "GOTO":
			builder.edge(node, builder.labels[runner.store.String(node, schema.Name)])
			return node
		}
	}
	switch control {
	case "BREAK":
		builder.edge(node, loop.stop)
		return node
	case "CONTINUE":
		builder.edge(node, loop.next)
		return node
	case "RAISE", "THROW":
		builder.edge(node, builder.exit)
		return builder.sequence(children, node, loop)
	case "IF":
		var condition, body, alternative schema.NodeID
		cursor := runner.store.Out(node, schema.Condition)
		if cursor.Next() {
			condition = cursor.Node()
		}
		for _, child := range children {
			if runner.kind(child) == schema.Block && body == 0 {
				body = child
			}
			if runner.kind(child) == schema.ControlStructure {
				alternative = child
			}
		}
		yes := builder.statement(body, follow, loop)
		no := follow
		if alternative != 0 {
			no = builder.statement(alternative, follow, loop)
		}
		builder.edge(node, yes)
		builder.edge(node, no)
		if condition != 0 {
			return builder.statement(condition, node, loop)
		}
		return node
	case "WHILE", "FOR":
		var condition, body, alternative schema.NodeID
		cursor := runner.store.Out(node, schema.Condition)
		if cursor.Next() {
			condition = cursor.Node()
		}
		var expressions []schema.NodeID
		for _, child := range children {
			if runner.kind(child) == schema.Block && body == 0 {
				body = child
			} else if runner.kind(child) == schema.ControlStructure {
				alternative = child
			} else if child != condition {
				expressions = append(expressions, child)
			}
		}
		repeat := node
		if condition != 0 {
			repeat = builder.statement(condition, node, loop)
		}
		after := follow
		if alternative != 0 {
			after = builder.statement(alternative, follow, loop)
		}
		inner := loopTargets{stop: follow, next: repeat}
		bodyEntry := builder.statement(body, repeat, inner)
		builder.edge(node, bodyEntry)
		builder.edge(node, after)
		if control == "FOR" && len(expressions) > 1 {
			return builder.statement(expressions[1], node, loop)
		}
		return repeat
	case "TRY":
		var body, otherwise, cleanup schema.NodeID
		var handlers []schema.NodeID
		for _, child := range children {
			switch runner.store.String(child, schema.ControlStructureType) {
			case "CATCH":
				handlers = append(handlers, child)
			case "ELSE":
				otherwise = child
			case "FINALLY":
				cleanup = child
			default:
				if runner.kind(child) == schema.Block && body == 0 {
					body = child
				}
			}
		}
		tail := follow
		if cleanup != 0 {
			tail = builder.statement(cleanup, follow, loop)
		}
		normal := tail
		if otherwise != 0 {
			normal = builder.statement(otherwise, tail, loop)
		}
		var catches []schema.NodeID
		for _, handler := range handlers {
			catches = append(catches, builder.statement(handler, tail, loop))
		}
		start := len(builder.pairs)
		entry := builder.statement(body, normal, loop)
		// Any evaluated call in the protected body may transfer to a handler.
		stop := len(builder.pairs)
		for i := start; i < stop; i++ {
			source := schema.NodeID(builder.pairs[i] >> 32)
			if runner.kind(source) == schema.Call || runner.store.String(source, schema.ControlStructureType) == "RAISE" || runner.store.String(source, schema.ControlStructureType) == "THROW" {
				for _, handler := range catches {
					builder.edge(source, handler)
				}
			}
		}
		builder.edge(node, entry)
		return node
	default:
		entry := builder.sequence(children, follow, loop)
		builder.edge(node, entry)
		return node
	}
}

// conditionOf is the CONDITION target of a control structure, or zero.
func (builder *cfgBuilder) conditionOf(node schema.NodeID) schema.NodeID {
	cursor := builder.runner.store.Out(node, schema.Condition)
	if cursor.Next() {
		return cursor.Node()
	}
	return 0
}

// forLoop builds "for (init; condition; update) body": the initializer runs
// once, then the condition decides between the body and leaving, and the update
// follows the body (and a continue) before the condition is evaluated again.
func (builder *cfgBuilder) forLoop(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner, index := builder.runner, builder.runner.index
	condition := builder.conditionOf(node)
	var initializer, body, update schema.NodeID
	for _, child := range index.AST(node) {
		switch {
		case child == condition:
		case runner.kind(child) == schema.Block && runner.store.String(child, schema.ParserTypeName) == "for_initializer":
			initializer = child
		case runner.kind(child) == schema.Block:
			body = child
		default:
			update = child
		}
	}
	repeat := node
	if condition != 0 {
		repeat = builder.statement(condition, node, loop)
	}
	next := repeat
	if update != 0 {
		next = builder.statement(update, repeat, loop)
	}
	bodyEntry := builder.statement(body, next, loopTargets{stop: follow, next: next})
	builder.edge(node, bodyEntry)
	if condition != 0 {
		builder.edge(node, follow)
	}
	if initializer != 0 {
		return builder.statement(initializer, repeat, loop)
	}
	return repeat
}

// doLoop builds "do body while (condition)": the body runs before the first test.
func (builder *cfgBuilder) doLoop(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	index := builder.runner.index
	var body schema.NodeID
	for _, child := range index.AST(node) {
		if builder.runner.kind(child) == schema.Block {
			body = child
		}
	}
	test := node
	if condition := builder.conditionOf(node); condition != 0 {
		test = builder.statement(condition, node, loop)
	}
	bodyEntry := builder.statement(body, test, loopTargets{stop: follow, next: test})
	builder.edge(node, bodyEntry)
	builder.edge(node, follow)
	return bodyEntry
}

// switchStatement builds a switch: the condition is evaluated, then control
// jumps to a case label (or past the switch when there is no default), and the
// statements of the body run in order, so a case falls through to the next one
// unless a break leaves.
func (builder *cfgBuilder) switchStatement(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner, index := builder.runner, builder.runner.index
	var body schema.NodeID
	for _, child := range index.AST(node) {
		if runner.kind(child) == schema.Block {
			body = child
		}
	}
	inner := loopTargets{stop: follow, next: loop.next}
	next := follow
	hasDefault := false
	if body != 0 {
		statements := index.AST(body)
		for i := len(statements) - 1; i >= 0; i-- {
			entry := builder.statement(statements[i], next, inner)
			if runner.kind(statements[i]) == schema.ControlStructure {
				switch runner.store.String(statements[i], schema.ControlStructureType) {
				case "CASE":
					builder.edge(node, entry)
				case "DEFAULT":
					builder.edge(node, entry)
					hasDefault = true
				}
			}
			next = entry
		}
	}
	if !hasDefault {
		builder.edge(node, follow)
	}
	if condition := builder.conditionOf(node); condition != 0 {
		return builder.statement(condition, node, loop)
	}
	return node
}
