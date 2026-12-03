package passes

import (
	"goern/cpg/schema"
)

// This file builds the control flow of the Java statements that the shared builder (cfg.go)
// does not know as they are lowered: for with initializers, condition and updates in any
// combination, do, switch over a flat body of case labels (with arrow rules that do not fall
// through), and labeled break and continue. try, catch, finally, throw, if, while and
// return are built by the shared code, as for C++.

// javaLabels carries a label from its statement to the loop or switch it labels.
type javaLabels struct {
	pending string
	targets map[string]loopTargets
}

// javaTake returns the label of the statement being built, once.
func (builder *cfgBuilder) javaTake() string {
	label := builder.java.pending
	builder.java.pending = ""
	return label
}

// javaRegister makes the targets of a labeled statement known to break and continue.
func (builder *cfgBuilder) javaRegister(label string, targets loopTargets) {
	if label == "" {
		return
	}
	if builder.java.targets == nil {
		builder.java.targets = make(map[string]loopTargets)
	}
	builder.java.targets[label] = targets
}

// javaSequence builds a list of statements. A label (a JUMP_TARGET written before the
// statement it labels) names the statement that follows it: a loop or switch records its own
// break and continue targets, any other statement is left by a break to its end.
func (builder *cfgBuilder) javaSequence(nodes []schema.NodeID, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner := builder.runner
	for i := len(nodes) - 1; i >= 0; i-- {
		label := ""
		if i > 0 && runner.kind(nodes[i-1]) == schema.JumpTarget && runner.store.String(nodes[i-1], schema.ParserTypeName) == "labeled_statement" {
			label = runner.name(nodes[i-1])
		}
		if label != "" {
			if runner.language == languageJS && builder.jsIsLoopBlock(nodes[i]) {
				builder.java.pending = label
			} else if runner.kind(nodes[i]) == schema.ControlStructure {
				switch runner.store.String(nodes[i], schema.ControlStructureType) {
				case "FOR", "WHILE", "DO", "SWITCH":
					builder.java.pending = label
				default:
					builder.javaRegister(label, loopTargets{stop: follow})
				}
			} else {
				builder.javaRegister(label, loopTargets{stop: follow})
			}
		}
		follow = builder.statement(nodes[i], follow, loop)
		builder.java.pending = ""
	}
	return follow
}

// javaControl builds the Java control structures; it reports false for those the shared
// builder handles as they are.
func (builder *cfgBuilder) javaControl(node schema.NodeID, control string, follow schema.NodeID, loop loopTargets) (schema.NodeID, bool) {
	runner, index := builder.runner, builder.runner.index
	switch control {
	case "BREAK", "CONTINUE":
		target := loop.stop
		if control == "CONTINUE" {
			target = loop.next
		}
		for _, child := range index.AST(node) {
			if runner.kind(child) == schema.JumpLabel {
				labeled := builder.java.targets[runner.name(child)]
				target = labeled.stop
				if control == "CONTINUE" {
					target = labeled.next
				}
			}
		}
		builder.edge(node, target)
		return node, true
	case "FOR":
		return builder.javaFor(node, follow, loop), true
	case "WHILE":
		label := builder.javaTake()
		condition := builder.conditionOf(node)
		var body schema.NodeID
		for _, child := range index.AST(node) {
			if runner.kind(child) == schema.Block && body == 0 {
				body = child
			}
		}
		repeat := node
		if condition != 0 {
			repeat = builder.statement(condition, node, loop)
		}
		builder.javaRegister(label, loopTargets{stop: follow, next: repeat})
		bodyEntry := builder.statement(body, repeat, loopTargets{stop: follow, next: repeat})
		builder.edge(node, bodyEntry)
		builder.edge(node, follow)
		return repeat, true
	case "DO":
		label := builder.javaTake()
		var body schema.NodeID
		for _, child := range index.AST(node) {
			if runner.kind(child) == schema.Block {
				body = child
			}
		}
		test := node
		if condition := builder.conditionOf(node); condition != 0 {
			test = builder.statement(condition, node, loop)
		}
		builder.javaRegister(label, loopTargets{stop: follow, next: test})
		bodyEntry := builder.statement(body, test, loopTargets{stop: follow, next: test})
		builder.edge(node, bodyEntry)
		builder.edge(node, follow)
		return bodyEntry, true
	case "SWITCH":
		return builder.javaSwitch(node, follow, loop), true
	}
	return 0, false
}

// javaFor builds "for (init; condition; update) body". The children are the locals, the
// initializers, the condition, the updates and the body, in that order; when there is no
// condition its slot of the child orders is left empty, which is how the initializers are
// told from the updates.
func (builder *cfgBuilder) javaFor(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner, index := builder.runner, builder.runner.index
	label := builder.javaTake()
	condition := builder.conditionOf(node)
	children := index.AST(node)
	var body schema.NodeID
	if len(children) > 0 && runner.kind(children[len(children)-1]) == schema.Block {
		body = children[len(children)-1]
	}
	missing := uint32(0)
	if condition == 0 {
		used := make(map[uint32]bool, len(children))
		for _, child := range children {
			used[runner.store.Uint(child, schema.Order)] = true
		}
		for order := uint32(1); order <= uint32(len(children))+1; order++ {
			if !used[order] {
				missing = order
				break
			}
		}
	}
	var initializers, updates []schema.NodeID
	passed := false
	for _, child := range children {
		switch {
		case child == body || runner.kind(child) == schema.Local:
		case child == condition:
			passed = true
		case condition != 0 && !passed:
			initializers = append(initializers, child)
		case condition != 0:
			updates = append(updates, child)
		case missing == 0 || runner.store.Uint(child, schema.Order) < missing:
			initializers = append(initializers, child)
		default:
			updates = append(updates, child)
		}
	}
	repeat := node
	if condition != 0 {
		repeat = builder.statement(condition, node, loop)
	}
	next := repeat
	if len(updates) > 0 {
		next = builder.sequence(updates, repeat, loop)
	}
	builder.javaRegister(label, loopTargets{stop: follow, next: next})
	bodyEntry := builder.statement(body, next, loopTargets{stop: follow, next: next})
	builder.edge(node, bodyEntry)
	if condition != 0 {
		builder.edge(node, follow)
	}
	if len(initializers) > 0 {
		return builder.sequence(initializers, repeat, loop)
	}
	return repeat
}

// javaSwitch builds a switch whose body is a flat list of JUMP_TARGETs named case or default,
// each followed by the expression and the statements it guards. The selector jumps to every
// label, and past the switch without a default. A label falls through into the next one except
// the last label of an arrow rule, whose statements leave the switch.
func (builder *cfgBuilder) javaSwitch(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner, index := builder.runner, builder.runner.index
	label := builder.javaTake()
	builder.javaRegister(label, loopTargets{stop: follow})
	var body schema.NodeID
	for _, child := range index.AST(node) {
		if runner.kind(child) == schema.Block {
			body = child
		}
	}
	inner := loopTargets{stop: follow, next: loop.next}
	hasDefault := false
	if body != 0 {
		statements := index.AST(body)
		isLabel := func(i int) bool {
			if i < 0 || i >= len(statements) || runner.kind(statements[i]) != schema.JumpTarget {
				return false
			}
			name := runner.name(statements[i])
			return name == "case" || name == "default"
		}
		endsRule := make([]bool, len(statements))
		inRule := false
		for i, statement := range statements {
			if isLabel(i) {
				inRule = runner.store.String(statement, schema.ParserTypeName) == "switch_rule"
			}
			endsRule[i] = inRule
		}
		next := follow
		for i := len(statements) - 1; i >= 0; i-- {
			if isLabel(i) {
				entry := builder.statement(statements[i], next, inner)
				builder.edge(node, entry)
				if runner.name(statements[i]) == "default" {
					hasDefault = true
				}
				next = entry
				continue
			}
			target := next
			if endsRule[i] && (i == len(statements)-1 || isLabel(i+1)) {
				target = follow
			}
			next = builder.statement(statements[i], target, inner)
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
