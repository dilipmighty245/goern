package passes

import "goern/cpg/schema"

// This file builds the control flow of the Go statements that the shared builder
// (cfg.go) does not know: if with an initializer and a plain else, for with
// initializer and update, range, switch, type switch and select, labels with
// break, continue and goto, fallthrough, and parallel assignment.

// goLabels carries a label from its statement to the loop or switch it labels.
type goLabels struct {
	pending string
	targets map[string]loopTargets
}

// goTake returns the label of the statement being built, once.
func (builder *cfgBuilder) goTake() string {
	label := builder.golabels.pending
	builder.golabels.pending = ""
	return label
}

// goRegister makes the targets of a labeled statement known to break and continue.
func (builder *cfgBuilder) goRegister(label string, targets loopTargets) {
	if label == "" {
		return
	}
	if builder.golabels.targets == nil {
		builder.golabels.targets = make(map[string]loopTargets)
	}
	builder.golabels.targets[label] = targets
}

// goLabel builds "L: statement": the label is a node that leads to the statement.
func (builder *cfgBuilder) goLabel(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	builder.golabels.pending = builder.runner.name(node)
	entry := builder.sequence(builder.runner.index.AST(node), follow, loop)
	builder.golabels.pending = ""
	builder.edge(node, entry)
	return node
}

// goMultiAssign builds a parallel assignment x, y = y, x: every right side is
// evaluated first, then the operands of the targets, then the assignments.
func (builder *cfgBuilder) goMultiAssign(node, follow schema.NodeID, loop loopTargets) schema.NodeID {
	runner := builder.runner
	calls := runner.index.AST(node)
	cursor := follow
	for i := len(calls) - 1; i >= 0; i-- {
		builder.edge(calls[i], cursor)
		cursor = calls[i]
	}
	for i := len(calls) - 1; i >= 0; i-- {
		if left := runner.index.Argument(calls[i], 1); left != 0 && runner.kind(left) != schema.Identifier {
			cursor = builder.statement(left, cursor, loop)
		}
	}
	for i := len(calls) - 1; i >= 0; i-- {
		cursor = builder.statement(runner.index.Argument(calls[i], 2), cursor, loop)
	}
	return cursor
}

// goControl builds the Go control structures; it reports false for those the
// shared builder handles as they are.
func (builder *cfgBuilder) goControl(node schema.NodeID, control string, follow schema.NodeID, loop loopTargets) (schema.NodeID, bool) {
	runner, index := builder.runner, builder.runner.index
	switch control {
	case "BREAK", "CONTINUE":
		target := loop.stop
		if control == "CONTINUE" {
			target = loop.next
		}
		if label := runner.name(node); label != "" {
			labeled := builder.golabels.targets[label]
			target = labeled.stop
			if control == "CONTINUE" {
				target = labeled.next
			}
		}
		builder.edge(node, target)
		return node, true
	case "GOTO":
		builder.edge(node, builder.labels[runner.name(node)])
		return node, true
	case "FALLTHROUGH":
		builder.edge(node, loop.fall)
		return node, true
	case "IF":
		label := builder.goTake()
		builder.goRegister(label, loopTargets{stop: follow})
		condition := builder.conditionOf(node)
		var header, blocks []schema.NodeID
		var alternative schema.NodeID
		for _, child := range index.AST(node) {
			switch {
			case runner.kind(child) == schema.Local || child == condition:
			case runner.kind(child) == schema.Block:
				blocks = append(blocks, child)
			case runner.kind(child) == schema.ControlStructure && runner.store.String(child, schema.ParserTypeName) == "IfStmt":
				alternative = child
			default:
				header = append(header, child)
			}
		}
		if len(blocks) == 0 {
			return node, true
		}
		yes := builder.statement(blocks[0], follow, loop)
		no := follow
		switch {
		case alternative != 0:
			no = builder.statement(alternative, follow, loop)
		case len(blocks) > 1:
			no = builder.statement(blocks[1], follow, loop)
		}
		builder.edge(node, yes)
		builder.edge(node, no)
		entry := node
		if condition != 0 {
			entry = builder.statement(condition, node, loop)
		}
		return builder.sequence(header, entry, loop), true
	}
	switch runner.store.String(node, schema.ParserTypeName) {
	case "ForStmt":
		label := builder.goTake()
		condition := builder.conditionOf(node)
		var initializer, update, body schema.NodeID
		for _, child := range index.AST(node) {
			switch {
			case runner.kind(child) == schema.Local || child == condition:
			case runner.kind(child) == schema.Block && runner.store.String(child, schema.CanonicalName) != "multi_assign":
				body = child
			case runner.store.String(child, schema.ParserTypeName) == "for_update":
				update = child
			default:
				initializer = child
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
		builder.goRegister(label, loopTargets{stop: follow, next: next})
		builder.edge(node, builder.statement(body, next, loopTargets{stop: follow, next: next}))
		if condition != 0 {
			builder.edge(node, follow)
		}
		if initializer != 0 {
			return builder.statement(initializer, repeat, loop), true
		}
		return repeat, true
	case "RangeStmt":
		label := builder.goTake()
		var header, body schema.NodeID
		for _, child := range index.AST(node) {
			switch {
			case runner.kind(child) == schema.Local:
			case runner.kind(child) == schema.Block:
				body = child
			default:
				header = child
			}
		}
		repeat := node
		if header != 0 {
			repeat = builder.statement(header, node, loop)
		}
		builder.goRegister(label, loopTargets{stop: follow, next: repeat})
		builder.edge(node, builder.statement(body, repeat, loopTargets{stop: follow, next: repeat}))
		builder.edge(node, follow)
		return repeat, true
	case "SwitchStmt", "TypeSwitchStmt", "SelectStmt":
		label := builder.goTake()
		builder.goRegister(label, loopTargets{stop: follow})
		var header []schema.NodeID
		var body schema.NodeID
		for _, child := range index.AST(node) {
			switch {
			case runner.kind(child) == schema.Local:
			case runner.kind(child) == schema.Block:
				body = child
			default:
				header = append(header, child)
			}
		}
		hasDefault := false
		fall := schema.NodeID(0)
		if body != 0 {
			clauses := index.AST(body)
			for i := len(clauses) - 1; i >= 0; i-- {
				clause := clauses[i]
				if runner.kind(clause) != schema.JumpTarget {
					continue
				}
				var selectors []schema.NodeID
				var statements schema.NodeID
				for _, child := range index.AST(clause) {
					if runner.kind(child) == schema.Block {
						statements = child
					} else {
						selectors = append(selectors, child)
					}
				}
				bodyEntry := follow
				if statements != 0 {
					bodyEntry = builder.statement(statements, follow, loopTargets{stop: follow, next: loop.next, fall: fall})
				}
				fall = bodyEntry
				entry := builder.sequence(selectors, bodyEntry, loopTargets{stop: follow, next: loop.next})
				builder.edge(clause, entry)
				builder.edge(node, clause)
				if runner.store.String(clause, schema.ParserTypeName) == "default" {
					hasDefault = true
				}
			}
		}
		// A switch without a default may match nothing; a select without one waits.
		if !hasDefault && control == "SWITCH" && runner.store.String(node, schema.ParserTypeName) != "SelectStmt" {
			builder.edge(node, follow)
		}
		return builder.sequence(header, node, loop), true
	}
	return 0, false
}
