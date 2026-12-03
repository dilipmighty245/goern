package golang

import (
	"go/ast"
	"go/token"
	"go/types"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func (creator *creator) call(node ast.Node, parent frame, name string) graph.Handle {
	handle := creator.add(schema.Call, node, parent, creator.text(node))
	creator.setString(handle, schema.Name, name)
	if len(name) > len("<operator>.") && name[:len("<operator>.")] == "<operator>." {
		creator.setString(handle, schema.MethodFullName, name)
	}
	return handle
}

func (creator *creator) linkArguments(call graph.Handle, expressions []ast.Expr) {
	for i, expression := range expressions {
		if expression != nil {
			creator.arguments[expression] = argument{call, int32(i + 1)}
		}
	}
}

func (creator *creator) expression(node ast.Node, parent frame) graph.Handle {
	switch typed := node.(type) {
	case *ast.Ident:
		if typed.Name == "true" || typed.Name == "false" || typed.Name == "nil" {
			handle := creator.add(schema.Literal, node, parent, typed.Name)
			kind := types.UntypedBool
			if typed.Name == "nil" {
				kind = types.UntypedNil
			}
			creator.setString(handle, schema.TypeFullName, types.Typ[kind].String())
			return handle
		}
		kind := schema.Identifier
		if selector, ok := parent.node.(*ast.SelectorExpr); ok && selector.Sel == typed {
			kind = schema.FieldIdentifier
		}
		if creator.fieldKeys[typed] {
			kind = schema.FieldIdentifier
		}
		handle := creator.add(kind, node, parent, typed.Name)
		creator.setString(handle, schema.Name, typed.Name)
		if kind == schema.FieldIdentifier {
			creator.setString(handle, schema.CanonicalName, typed.Name)
		}
		return handle
	case *ast.BasicLit:
		handle := creator.add(schema.Literal, node, parent, typed.Value)
		creator.setString(handle, schema.TypeFullName, literalType(typed))
		return handle
	case *ast.CallExpr:
		return creator.callExpression(typed, parent)
	case *ast.BinaryExpr:
		handle := creator.call(node, parent, binaryName(typed.Op))
		creator.linkArguments(handle, []ast.Expr{typed.X, typed.Y})
		return handle
	case *ast.UnaryExpr:
		name := map[token.Token]string{
			token.AND: "addressOf", token.MUL: "indirection", token.NOT: "logicalNot",
			token.SUB: "minus", token.ADD: "plus", token.XOR: "not", token.ARROW: "receive",
		}[typed.Op]
		handle := creator.call(node, parent, "<operator>."+name)
		creator.linkArguments(handle, []ast.Expr{typed.X})
		return handle
	case *ast.StarExpr:
		handle := creator.call(node, parent, "<operator>.indirection")
		creator.linkArguments(handle, []ast.Expr{typed.X})
		return handle
	case *ast.SelectorExpr:
		handle := creator.call(node, parent, "<operator>.fieldAccess")
		creator.linkArguments(handle, []ast.Expr{typed.X, typed.Sel})
		return handle
	case *ast.IndexExpr:
		handle := creator.call(node, parent, "<operator>.indexAccess")
		creator.linkArguments(handle, []ast.Expr{typed.X, typed.Index})
		return handle
	case *ast.IndexListExpr:
		handle := creator.call(node, parent, "<operator>.indexAccess")
		creator.linkArguments(handle, append([]ast.Expr{typed.X}, typed.Indices...))
		return handle
	case *ast.SliceExpr:
		handle := creator.call(node, parent, "<operator>.slice")
		creator.linkArguments(handle, []ast.Expr{typed.X, typed.Low, typed.High, typed.Max})
		return handle
	case *ast.CompositeLit:
		if typed.Type != nil {
			creator.skip[typed.Type] = true
		}
		creator.literalKeys(typed)
		handle := creator.call(node, parent, "<operator>.arrayInitializer")
		creator.setString(handle, schema.TypeFullName, creator.text(typed.Type))
		creator.linkArguments(handle, typed.Elts)
		return handle
	case *ast.KeyValueExpr:
		handle := creator.call(node, parent, "<operator>.keyValue")
		creator.linkArguments(handle, []ast.Expr{typed.Key, typed.Value})
		return handle
	case *ast.TypeAssertExpr:
		if typed.Type != nil {
			creator.skip[typed.Type] = true
		}
		handle := creator.call(node, parent, "<operator>.typeAssertion")
		creator.setString(handle, schema.TypeFullName, creator.text(typed.Type))
		creator.linkArguments(handle, []ast.Expr{typed.X})
		return handle
	case *ast.IncDecStmt:
		name := "<operator>.postIncrement"
		if typed.Tok == token.DEC {
			name = "<operator>.postDecrement"
		}
		handle := creator.call(node, parent, name)
		creator.linkArguments(handle, []ast.Expr{typed.X})
		return handle
	case *ast.SendStmt:
		handle := creator.call(node, parent, "<operator>.send")
		creator.linkArguments(handle, []ast.Expr{typed.Chan, typed.Value})
		return handle
	case *ast.GoStmt:
		// The statement is a call of the call it starts; the callee is placed where
		// the statement is (its arguments are evaluated there).
		handle := creator.call(node, parent, "<operator>.go")
		creator.linkArguments(handle, []ast.Expr{typed.Call})
		return handle
	case *ast.DeferStmt:
		handle := creator.call(node, parent, "<operator>.defer")
		creator.linkArguments(handle, []ast.Expr{typed.Call})
		return handle
	case *ast.ParenExpr:
		if link, exists := creator.arguments[node]; exists {
			creator.arguments[typed.X] = link
		}
		if control, exists := creator.conditions[node]; exists {
			creator.conditions[typed.X] = control
		}
	case *ast.File, *ast.GenDecl, *ast.DeclStmt, *ast.ExprStmt, *ast.EmptyStmt, *ast.FieldList:
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StructType, *ast.InterfaceType:
		// A type used as an expression (an argument of make or new) carries no value.
		handle := creator.add(schema.TypeRef, node, parent, creator.text(node))
		creator.setString(handle, schema.TypeFullName, creator.text(node))
		ast.Inspect(node, func(inner ast.Node) bool {
			if inner != nil && inner != node {
				creator.skip[inner] = true
			}
			return true
		})
		return handle
	default:
		if _, expression := node.(ast.Expr); expression {
			handle := creator.add(schema.Unknown, node, parent, creator.text(node))
			creator.setString(handle, schema.ParserTypeName, "GoExpression")
			return handle
		}
	}
	return parent.owner
}

func literalType(expression ast.Expr) string {
	literal, ok := expression.(*ast.BasicLit)
	if !ok {
		return ""
	}
	var kind types.BasicKind
	switch literal.Kind {
	case token.INT:
		kind = types.UntypedInt
	case token.FLOAT:
		kind = types.UntypedFloat
	case token.IMAG:
		kind = types.UntypedComplex
	case token.CHAR:
		kind = types.UntypedRune
	case token.STRING:
		kind = types.UntypedString
	default:
		return ""
	}
	return types.Typ[kind].String()
}

// predeclaredTypes are the names whose call is a conversion.
var predeclaredTypes = map[string]bool{
	"bool": true, "byte": true, "rune": true, "string": true, "error": true, "any": true, "uintptr": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "complex64": true, "complex128": true,
}

// callExpression lowers a call. A call of a name (f(x)) or of a selector (x.m(y),
// pkg.f(y)) is a call of that name; the object of x.m is the receiver, argument 0
// as in Joern's gosrc2cpg, unless x names an imported package, then the call
// carries the imported path in its method full name. A conversion to a type is a
// cast; a call of anything else (a function literal, a call result, an element)
// is an indirect call with the called expression as argument 0.
func (creator *creator) callExpression(call *ast.CallExpr, parent frame) graph.Handle {
	fun := call.Fun
	for {
		wrapped, ok := fun.(*ast.IndexExpr)
		if !ok {
			if list, listed := fun.(*ast.IndexListExpr); listed {
				fun = list.X
				continue
			}
			break
		}
		// A generic instantiation f[T](x); an index into a slice of functions
		// has a literal index.
		if _, literal := wrapped.Index.(*ast.BasicLit); literal {
			break
		}
		fun = wrapped.X
	}
	conversion := false
	switch typed := fun.(type) {
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.StructType, *ast.InterfaceType, *ast.StarExpr:
		conversion = true
	case *ast.ParenExpr:
		if _, star := typed.X.(*ast.StarExpr); star {
			conversion = true
		}
	case *ast.Ident:
		conversion = predeclaredTypes[typed.Name] && !creator.shadowed(typed.Name)
	}
	if conversion && len(call.Args) == 1 {
		handle := creator.call(call, parent, "<operator>.cast")
		reference := creator.add(schema.TypeRef, fun, within(parent, handle, call), creator.text(fun))
		creator.setString(reference, schema.TypeFullName, creator.text(fun))
		creator.link(handle, reference, 1)
		creator.skip[call.Fun] = true
		creator.arguments[call.Args[0]] = argument{handle, 2}
		return handle
	}
	name := "<operator>.pointerCall"
	var receiver ast.Expr
	importPath := ""
	switch typed := fun.(type) {
	case *ast.Ident:
		name = typed.Name
	case *ast.SelectorExpr:
		name = typed.Sel.Name
		if identifier, ok := typed.X.(*ast.Ident); ok && creator.imports[identifier.Name] != "" && !creator.shadowed(identifier.Name) {
			importPath = creator.imports[identifier.Name]
		} else {
			receiver = typed.X
		}
	}
	handle := creator.call(call, parent, name)
	inner := within(parent, handle, call)
	switch {
	case name == "<operator>.pointerCall":
		creator.arguments[call.Fun] = argument{handle, 0}
		creator.lowerUnder(call.Fun, inner)
	case receiver != nil:
		creator.arguments[receiver] = argument{handle, 0}
		creator.receivers[receiver] = true
		creator.skip[call.Fun] = true
		creator.lowerUnder(receiver, inner)
	default:
		creator.skip[call.Fun] = true
	}
	if importPath != "" {
		creator.setString(handle, schema.MethodFullName, importPath+"."+name)
	}
	creator.linkArguments(handle, call.Args)
	return handle
}

// literalKeys decides which identifier keys of a composite literal name a field
// (a struct literal) rather than a variable (a map literal), by the syntax of the
// literal's type, and passes that on to the literals without a type inside it.
func (creator *creator) literalKeys(literal *ast.CompositeLit) {
	structLike, elements := false, false
	switch typed := literal.Type.(type) {
	case nil:
		structLike = creator.elided[literal]
	case *ast.ArrayType:
		elements = namedType(typed.Elt)
	case *ast.MapType:
		elements = namedType(typed.Value)
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr, *ast.StructType:
		structLike = true
	}
	for _, element := range literal.Elts {
		value := element
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			value = pair.Value
			if key, named := pair.Key.(*ast.Ident); named && structLike {
				creator.fieldKeys[key] = true
			}
		}
		if inner, ok := value.(*ast.CompositeLit); ok && inner.Type == nil {
			creator.elided[inner] = elements
		}
	}
}

// namedType reports whether a type expression is written as a type name or a
// struct, the element types whose literals take field keys.
func namedType(expression ast.Expr) bool {
	switch typed := expression.(type) {
	case *ast.Ident:
		return !predeclaredTypes[typed.Name]
	case *ast.SelectorExpr, *ast.StructType:
		return true
	case *ast.StarExpr:
		return namedType(typed.X)
	}
	return false
}

// inferType is the type a variable gets from an initializer, where the syntax
// states it: a literal, a composite literal, its address, or new(T).
func (creator *creator) inferType(expression ast.Expr) string {
	switch typed := expression.(type) {
	case *ast.BasicLit:
		return literalType(typed)
	case *ast.CompositeLit:
		return creator.text(typed.Type)
	case *ast.UnaryExpr:
		if literal, ok := typed.X.(*ast.CompositeLit); ok && typed.Op == token.AND && literal.Type != nil {
			return "*" + creator.text(literal.Type)
		}
	case *ast.CallExpr:
		if function, ok := typed.Fun.(*ast.Ident); ok && function.Name == "new" && len(typed.Args) == 1 {
			return "*" + creator.text(typed.Args[0])
		}
	}
	return ""
}

func callName(expression ast.Expr) string {
	switch typed := expression.(type) {
	case *ast.Ident:
		return typed.Name
	case *ast.SelectorExpr:
		return typed.Sel.Name
	case *ast.IndexExpr:
		return callName(typed.X)
	case *ast.IndexListExpr:
		return callName(typed.X)
	case *ast.ParenExpr:
		return callName(typed.X)
	default:
		return "<indirect>"
	}
}

func binaryName(operator token.Token) string {
	name := map[token.Token]string{
		token.ADD: "addition", token.SUB: "subtraction", token.MUL: "multiplication", token.QUO: "division",
		token.REM: "modulo", token.AND: "and", token.OR: "or", token.XOR: "xor", token.SHL: "shiftLeft",
		token.SHR: "arithmeticShiftRight", token.AND_NOT: "andNot", token.LAND: "logicalAnd", token.LOR: "logicalOr",
		token.EQL: "equals", token.NEQ: "notEquals", token.LSS: "lessThan", token.GTR: "greaterThan",
		token.LEQ: "lessEqualsThan", token.GEQ: "greaterEqualsThan",
	}[operator]
	return "<operator>." + name
}

func assignmentName(operator token.Token) string {
	if operator == token.ASSIGN || operator == token.DEFINE {
		return "<operator>.assignment"
	}
	name := map[token.Token]string{
		token.ADD_ASSIGN: "assignmentPlus", token.SUB_ASSIGN: "assignmentMinus",
		token.MUL_ASSIGN: "assignmentMultiplication", token.QUO_ASSIGN: "assignmentDivision",
		token.REM_ASSIGN: "assignmentModulo", token.AND_ASSIGN: "assignmentAnd", token.OR_ASSIGN: "assignmentOr",
		token.XOR_ASSIGN: "assignmentXor", token.SHL_ASSIGN: "assignmentShiftLeft",
		token.SHR_ASSIGN: "assignmentArithmeticShiftRight", token.AND_NOT_ASSIGN: "assignmentAndNot",
	}[operator]
	return "<operator>." + name
}

func controlName(node ast.Node) string {
	switch node.(type) {
	case *ast.IfStmt:
		return "IF"
	case *ast.ForStmt, *ast.RangeStmt:
		return "FOR"
	default:
		return "SWITCH"
	}
}

func condition(node ast.Node) ast.Node {
	switch typed := node.(type) {
	case *ast.IfStmt:
		return typed.Cond
	case *ast.ForStmt:
		return typed.Cond
	case *ast.SwitchStmt:
		return typed.Tag
	default:
		return nil
	}
}

func (creator *creator) controlCode(node ast.Node) string {
	var body *ast.BlockStmt
	switch typed := node.(type) {
	case *ast.IfStmt:
		body = typed.Body
	case *ast.ForStmt:
		body = typed.Body
	case *ast.RangeStmt:
		body = typed.Body
	case *ast.SwitchStmt:
		body = typed.Body
	case *ast.TypeSwitchStmt:
		body = typed.Body
	case *ast.SelectStmt:
		body = typed.Body
	}
	start := creator.positions.PositionFor(node.Pos(), false).Offset
	end := creator.positions.PositionFor(body.Pos(), false).Offset
	return string(creator.data[start:end])
}
