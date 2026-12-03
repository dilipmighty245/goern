package passes

import (
	"goern/cpg/schema"
)

// This file builds the control flow of the JavaScript statements. The frontend lowers them
// like jssrc2cpg: a label is a JUMP_TARGET written before the statement it labels (as in Java,
// so javaSequence and javaSwitch serve both), a switch body is a flat list of case and default
// JUMP_TARGETs, and the body of an if, while, do or for is whatever statements follow the
// condition, a block or a single statement. for-in and for-of are a block that ends in a
// while loop over an iterator. try, catch, finally and throw are built by the shared code.

// jsIsLoopBlock reports whether node is the block a for-in or for-of statement is lowered to:
// it ends in the while loop over the iterator.
func (builder *cfgBuilder) jsIsLoopBlock(node schema.NodeID) bool {
	runner := builder.runner
	if runner.kind(node) != schema.Block {
		return false
	}
	children := runner.index.AST(node)
	if len(children) == 0 {
		return false
	}
	last := children[len(children)-1]
	return runner.kind(last) == schema.ControlStructure && runner.store.String(last, schema.ParserTypeName) == "for_in_statement"
}

// jsBody is the statements of a control structure other than its condition and else part.
func (builder *cfgBuilder) jsBody(node, condition schema.NodeID) []schema.NodeID {
	runner := builder.runner
	var body []schema.NodeID
	for _, child := range runner.index.AST(node) {
		if child == condition || (runner.kind(child) == schema.ControlStructure && runner.store.String(child, schema.ControlStructureType) == "ELSE") {
			continue
		}
		body = append(body, child)
	}
	return body
}

// jsControl builds the JavaScript control structures; it reports false for those the shared
// builder or javaControl handle as they are.
func (builder *cfgBuilder) jsControl(node schema.NodeID, control string, follow schema.NodeID, loop loopTargets) (schema.NodeID, bool) {
	runner, index := builder.runner, builder.runner.index
	switch control {
	case "IF":
		condition := builder.conditionOf(node)
		yes := builder.sequence(builder.jsBody(node, condition), follow, loop)
		no := follow
		for _, child := range index.AST(node) {
			if runner.kind(child) == schema.ControlStructure && runner.store.String(child, schema.ControlStructureType) == "ELSE" {
				no = builder.statement(child, follow, loop)
			}
		}
		builder.edge(node, yes)
		builder.edge(node, no)
		if condition != 0 {
			return builder.statement(condition, node, loop), true
		}
		return node, true
	case "WHILE":
		label := builder.javaTake()
		condition := builder.conditionOf(node)
		repeat := node
		if condition != 0 {
			repeat = builder.statement(condition, node, loop)
		}
		builder.javaRegister(label, loopTargets{stop: follow, next: repeat})
		bodyEntry := builder.sequence(builder.jsBody(node, condition), repeat, loopTargets{stop: follow, next: repeat})
		builder.edge(node, bodyEntry)
		builder.edge(node, follow)
		return repeat, true
	case "DO":
		label := builder.javaTake()
		condition := builder.conditionOf(node)
		test := node
		if condition != 0 {
			test = builder.statement(condition, node, loop)
		}
		builder.javaRegister(label, loopTargets{stop: follow, next: test})
		bodyEntry := builder.sequence(builder.jsBody(node, condition), test, loopTargets{stop: follow, next: test})
		builder.edge(node, bodyEntry)
		builder.edge(node, follow)
		return bodyEntry, true
	case "FOR":
		return builder.jsFor(node, follow, loop), true
	}
	return builder.javaControl(node, control, follow, loop)
}

// jsFor builds "for (init; condition; update) body". The children are the initializer scope (a
// block), the condition (a literal true when it is left out), the update when there is one, and
// the body.
func (builder *cfgBuilder) jsFor(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner := builder.runner
	label := builder.javaTake()
	condition := builder.conditionOf(node)
	var scope []schema.NodeID
	var rest []schema.NodeID
	passed := condition == 0
	for _, child := range runner.index.AST(node) {
		switch {
		case child == condition:
			passed = true
		case !passed:
			scope = append(scope, child)
		case runner.kind(child) != schema.Local:
			rest = append(rest, child)
		}
	}
	var updates, body []schema.NodeID
	if len(rest) > 1 {
		updates, body = rest[:len(rest)-1], rest[len(rest)-1:]
	} else {
		body = rest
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
	bodyEntry := builder.sequence(body, next, loopTargets{stop: follow, next: next})
	builder.edge(node, bodyEntry)
	if condition != 0 {
		builder.edge(node, follow)
	}
	if len(scope) > 0 {
		return builder.sequence(scope, repeat, loop)
	}
	return repeat
}
