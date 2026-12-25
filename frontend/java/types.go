//go:build cgo

package java

import (
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// Type names. Joern's javasrc2cpg asks JavaParser's symbol solver for the full
// name of every type. This frontend has no solver, so a name is resolved only
// from what the file says: a type declared in it (nested types as Outer$Inner), a
// single-type import, java.lang, or a qualified name whose first segment is one of
// those. Anything else (a type of the same package in another file, a wildcard
// import, a static import) keeps its declared text, generics removed. Joern marks
// those as <unresolvedNamespace>.Name instead.

var javaLang = map[string]bool{}

func init() {
	for _, name := range strings.Fields(`String Object Integer Long Short Byte Character Boolean Double Float Number Math
		StrictMath System Thread Runnable Exception RuntimeException Error Throwable Class Iterable Comparable CharSequence
		StringBuilder StringBuffer Void Enum Record AutoCloseable Cloneable Process ProcessBuilder Runtime ClassLoader
		IllegalArgumentException IllegalStateException NullPointerException UnsupportedOperationException
		IndexOutOfBoundsException ArrayIndexOutOfBoundsException StringIndexOutOfBoundsException ClassCastException
		ArithmeticException InterruptedException CloneNotSupportedException AssertionError StackOverflowError
		OutOfMemoryError NumberFormatException SecurityException ReflectiveOperationException ClassNotFoundException
		Appendable Readable StackTraceElement ThreadLocal Override Deprecated SuppressWarnings FunctionalInterface
		SafeVarargs Iterable`) {
		javaLang[name] = true
	}
}

type fieldInfo struct {
	typeName string
	static   bool
}

type methodInfo struct {
	fullName, signature, ret string
	params                   int
	static                   bool
	variadic                 bool
}

// typeInfo is what the prepass knows of a type declared in the file.
type typeInfo struct {
	name, fullName string
	node           *ts.Node
	fields         map[string]fieldInfo
	methods        map[string][]methodInfo
	tparams        map[string]string
	super          string
	// inherits is set when the type may have members that are not declared in it: it extends or
	// implements another type, is an enum, a record or an anonymous class.
	inherits bool
	// lombokLogger is the type of the field @Slf4j and its kin add, or "".
	lombokLogger string
	// anonymous numbers the anonymous classes declared in the type.
	anonymous int
}

func isTypeDeclaration(kind string) bool {
	switch kind {
	case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration", "annotation_type_declaration":
		return true
	}
	return false
}

// bodyMembers are the declarations of a type body, with the members of an enum's
// declaration list and its constants flattened in.
func bodyMembers(body *ts.Node) []*ts.Node {
	var members []*ts.Node
	for _, child := range children(body) {
		if child.Kind() == "enum_body_declarations" {
			members = append(members, children(child)...)
		} else {
			members = append(members, child)
		}
	}
	return members
}

func (creator *creator) joinFull(outer, name string) string {
	switch {
	case outer != "":
		return outer + "$" + name
	case creator.pkg != "":
		return creator.pkg + "." + name
	}
	return name
}

// collect registers the type declarations of a file and their members.
func (creator *creator) collect(types []*ts.Node, outer string) {
	for _, node := range types {
		name := creator.text(field(node, "name"))
		full := creator.joinFull(outer, name)
		if _, exists := creator.declared[name]; !exists && name != "" {
			creator.declared[name] = full
		}
		if body := field(node, "body"); body != nil {
			var nested []*ts.Node
			for _, member := range bodyMembers(body) {
				if isTypeDeclaration(member.Kind()) {
					nested = append(nested, member)
				}
			}
			creator.collect(nested, full)
		}
	}
	for _, node := range types {
		creator.buildInfo(node, field(node, "body"), creator.text(field(node, "name")), creator.fullNameOf(node, outer))
	}
}

func (creator *creator) fullNameOf(node *ts.Node, outer string) string {
	return creator.joinFull(outer, creator.text(field(node, "name")))
}

// typeParameters reads "<T extends B>" into name to the bound's type name.
func (creator *creator) typeParameters(node *ts.Node) map[string]string {
	list := childOfKind(node, "type_parameters")
	if list == nil {
		return nil
	}
	result := map[string]string{}
	for _, parameter := range children(list) {
		if parameter.Kind() != "type_parameter" {
			continue
		}
		name, bound := "", "java.lang.Object"
		for _, part := range children(parameter) {
			switch part.Kind() {
			case "type_identifier":
				name = creator.text(part)
			case "type_bound":
				if first := children(part); len(first) > 0 {
					bound = creator.typeText(first[0])
				}
			}
		}
		if name != "" {
			result[name] = bound
		}
	}
	return result
}

func (creator *creator) withTypeParameters(parameters map[string]string, run func()) {
	creator.tparams = append(creator.tparams, parameters)
	run()
	creator.tparams = creator.tparams[:len(creator.tparams)-1]
}

// buildInfo records the fields, methods and type parameters of a type, and
// registers it by its parse node.
func (creator *creator) buildInfo(node, body *ts.Node, name, full string) *typeInfo {
	info := &typeInfo{
		name: name, fullName: full, node: node,
		fields: map[string]fieldInfo{}, methods: map[string][]methodInfo{}, tparams: creator.typeParameters(node),
	}
	creator.byNode[node.Id()] = info
	creator.byName[full] = info
	info.inherits = node.Kind() != "class_declaration" || field(node, "superclass") != nil || field(node, "interfaces") != nil
	creator.withTypeParameters(info.tparams, func() {
		if superclass := field(node, "superclass"); superclass != nil {
			if parts := children(superclass); len(parts) > 0 {
				info.super = creator.typeText(parts[0])
			}
		}
		if parameters := field(node, "parameters"); node.Kind() == "record_declaration" && parameters != nil {
			for _, parameter := range creator.parameters(parameters) {
				info.fields[parameter.name] = fieldInfo{typeName: parameter.typeName}
			}
		}
		if body == nil {
			return
		}
		interfaceLike := node.Kind() == "interface_declaration" || node.Kind() == "annotation_type_declaration"
		for _, member := range bodyMembers(body) {
			switch member.Kind() {
			case "field_declaration", "constant_declaration":
				static := interfaceLike || member.Kind() == "constant_declaration" || hasModifier(creator, member, "static")
				base := creator.typeText(field(member, "type"))
				for _, declarator := range children(member) {
					if declarator.Kind() == "variable_declarator" {
						info.fields[creator.text(field(declarator, "name"))] = fieldInfo{
							typeName: base + strings.Repeat("[]", dimensions(creator, declarator)), static: static}
					}
				}
			case "enum_constant":
				info.fields[creator.text(field(member, "name"))] = fieldInfo{typeName: full, static: true}
			case "method_declaration":
				header := creator.methodHeader(member, full)
				name := creator.text(field(member, "name"))
				static := hasModifier(creator, member, "static")
				info.methods[name] = append(info.methods[name], methodInfo{
					fullName: header.fullName, signature: header.signature, ret: header.ret, params: len(header.params), static: static,
					variadic: len(header.params) > 0 && header.params[len(header.params)-1].varargs})
			case "constructor_declaration":
				header := creator.constructorHeader(member, full)
				info.methods["<init>"] = append(info.methods["<init>"], methodInfo{
					fullName: header.fullName, signature: header.signature, ret: "void", params: len(header.params)})
			}
		}
		if logger := creator.lombokLoggerType(node); logger != "" {
			if _, declared := info.fields["log"]; !declared {
				info.fields["log"] = fieldInfo{typeName: logger, static: true}
				info.lombokLogger = logger
			}
		}
	})
	return info
}

// lombokLoggers maps a Lombok logging annotation to the type of the field it adds.
var lombokLoggers = map[string]string{
	"Slf4j":      "org.slf4j.Logger",
	"XSlf4j":     "org.slf4j.ext.XLogger",
	"Log4j2":     "org.apache.logging.log4j.Logger",
	"Log4j":      "org.apache.log4j.Logger",
	"CommonsLog": "org.apache.commons.logging.Log",
	"Log":        "java.util.logging.Logger",
	"JBossLog":   "org.jboss.logging.Logger",
	"Flogger":    "com.google.common.flogger.FluentLogger",
}

// lombokLoggerType is the logger type of a Lombok annotation on the declaration, or "".
// The simple name must be unqualified or carry the lombok.extern package.
func (creator *creator) lombokLoggerType(node *ts.Node) string {
	list := childOfKind(node, "modifiers")
	if list == nil {
		return ""
	}
	for _, annotation := range children(list) {
		if annotation.Kind() != "annotation" && annotation.Kind() != "marker_annotation" {
			continue
		}
		name := creator.text(field(annotation, "name"))
		simple := name[strings.LastIndex(name, ".")+1:]
		if logger, ok := lombokLoggers[simple]; ok && (simple == name || strings.HasPrefix(name, "lombok.")) {
			return logger
		}
	}
	return ""
}

func hasModifier(creator *creator, node *ts.Node, name string) bool {
	for _, modifier := range modifiers(creator, node) {
		if modifier == name {
			return true
		}
	}
	return false
}

// modifiers lists the keyword modifiers of a declaration, annotations excluded.
func modifiers(creator *creator, node *ts.Node) []string {
	list := childOfKind(node, "modifiers")
	if list == nil {
		return nil
	}
	var result []string
	for i := uint(0); i < list.ChildCount(); i++ {
		if child := list.Child(i); !child.IsNamed() {
			result = append(result, creator.text(child))
		}
	}
	return result
}

func dimensions(creator *creator, node *ts.Node) int {
	return strings.Count(creator.text(field(node, "dimensions")), "[")
}

// stripGenerics removes the type arguments from a type's text.
func stripGenerics(text string) string {
	var out strings.Builder
	depth := 0
	for _, r := range text {
		switch {
		case r == '<':
			depth++
		case r == '>':
			if depth > 0 {
				depth--
			}
		case depth == 0 && r != ' ' && r != '\t' && r != '\n' && r != '\r':
			out.WriteRune(r)
		}
	}
	return out.String()
}

// typeText is the type name of a type node: generics removed, the simple name
// resolved as described above, array dimensions kept.
func (creator *creator) typeText(node *ts.Node) string {
	if node == nil {
		return "ANY"
	}
	switch node.Kind() {
	case "integral_type", "floating_point_type", "boolean_type", "void_type":
		return strings.TrimSpace(creator.text(node))
	case "type_identifier":
		return creator.resolveName(creator.text(node))
	case "generic_type":
		if parts := children(node); len(parts) > 0 {
			return creator.typeText(parts[0])
		}
	case "scoped_type_identifier":
		return creator.resolveQualified(stripGenerics(creator.text(node)))
	case "array_type":
		return creator.typeText(field(node, "element")) + strings.Repeat("[]", strings.Count(creator.text(field(node, "dimensions")), "["))
	case "annotated_type":
		if parts := children(node); len(parts) > 0 {
			for _, part := range parts {
				if part.Kind() != "annotation" && part.Kind() != "marker_annotation" {
					return creator.typeText(part)
				}
			}
		}
	}
	return stripGenerics(creator.text(node))
}

func (creator *creator) resolveQualified(text string) string {
	first, rest, found := strings.Cut(text, ".")
	if !found {
		return creator.resolveName(text)
	}
	if full, ok := creator.declared[first]; ok {
		return full + "$" + strings.ReplaceAll(rest, ".", "$")
	}
	if full, ok := creator.imports[first]; ok {
		return full + "$" + strings.ReplaceAll(rest, ".", "$")
	}
	return text
}

func (creator *creator) resolveName(name string) string {
	for i := len(creator.tparams) - 1; i >= 0; i-- {
		if bound, ok := creator.tparams[i][name]; ok {
			return bound
		}
	}
	switch {
	case name == "var":
		return "ANY"
	case creator.declared[name] != "":
		return creator.declared[name]
	case creator.imports[name] != "":
		return creator.imports[name]
	case javaLang[name]:
		return "java.lang." + name
	}
	if full, ok := creator.wildcardType(name); ok {
		return full
	}
	return name
}

// wildcardType resolves a simple name through the on-demand imports against the JDK's exported
// classes. It gives way, as Java does, to what ranks above an on-demand import: a class of the same
// package (a sibling file of the directory), a single static import of a member class and a static
// on-demand import of a class that is not the JDK's. A name that two on-demand imports both provide is
// ambiguous in Java and stays unresolved here, as does a name only a package outside the JDK could
// provide. The implicit import of java.lang is not searched: the curated list covers it. Not seen: a
// member class inherited from a supertype in another file, and a class of the same package whose file
// is not in the directory.
func (creator *creator) wildcardType(name string) (string, bool) {
	if len(creator.wildcards) == 0 {
		return "", false
	}
	if _, sibling := creator.siblings[name]; sibling {
		return "", false
	}
	if _, imported := creator.staticImports[name]; imported {
		return "", false
	}
	for _, class := range creator.staticWildcards {
		if !strings.HasPrefix(class, "java.") && !strings.HasPrefix(class, "javax.") {
			return "", false
		}
	}
	found := ""
	for _, pkg := range creator.wildcards {
		if !jdkHas(pkg, name) {
			continue
		}
		full := pkg + "." + name
		if found != "" && found != full {
			return "", false
		}
		found = full
	}
	return found, found != ""
}

// isTypeName reports whether a simple name denotes a type rather than a variable.
func (creator *creator) isTypeName(name string) (string, bool) {
	if full, ok := creator.declared[name]; ok {
		return full, true
	}
	if full, ok := creator.imports[name]; ok {
		return full, true
	}
	if javaLang[name] {
		return "java.lang." + name, true
	}
	return creator.wildcardType(name)
}

type param struct {
	name, typeName, code string
	varargs              bool
	node                 *ts.Node
}

// parameters reads a formal_parameters list (also of a record).
func (creator *creator) parameters(list *ts.Node) []param {
	var result []param
	for _, parameter := range children(list) {
		switch parameter.Kind() {
		case "formal_parameter":
			result = append(result, param{
				name:     creator.text(field(parameter, "name")),
				typeName: creator.typeText(field(parameter, "type")) + strings.Repeat("[]", dimensions(creator, parameter)),
				code:     creator.text(parameter), node: parameter,
			})
		case "spread_parameter":
			var typeNode, declarator *ts.Node
			for _, part := range children(parameter) {
				switch part.Kind() {
				case "variable_declarator":
					declarator = part
				case "modifiers", "annotation", "marker_annotation":
				default:
					typeNode = part
				}
			}
			result = append(result, param{
				name:     creator.text(field(declarator, "name")),
				typeName: creator.typeText(typeNode) + "[]" + strings.Repeat("[]", dimensions(creator, declarator)),
				code:     creator.text(parameter), varargs: true, node: parameter,
			})
		}
	}
	return result
}

// header is what names a method: the parameters, return type and full name.
type header struct {
	params              []param
	ret                 string
	signature, fullName string
	typeParams          map[string]string
}

func (creator *creator) methodHeader(node *ts.Node, owner string) header {
	h := header{typeParams: creator.typeParameters(node)}
	creator.withTypeParameters(h.typeParams, func() {
		if parameters := field(node, "parameters"); parameters != nil {
			h.params = creator.parameters(parameters)
		}
		h.ret = creator.typeText(field(node, "type")) + strings.Repeat("[]", dimensions(creator, node))
	})
	h.finish(owner, creator.text(field(node, "name")))
	return h
}

func (creator *creator) constructorHeader(node *ts.Node, owner string) header {
	h := header{typeParams: creator.typeParameters(node), ret: "void"}
	creator.withTypeParameters(h.typeParams, func() {
		if parameters := field(node, "parameters"); parameters != nil {
			h.params = creator.parameters(parameters)
		}
	})
	h.finish(owner, "<init>")
	return h
}

func (h *header) finish(owner, name string) {
	types := make([]string, len(h.params))
	for i, p := range h.params {
		types[i] = p.typeName
	}
	h.signature = h.ret + "(" + strings.Join(types, ",") + ")"
	h.fullName = owner + "." + name + ":" + h.signature
}

func unresolvedSignature(count int) string {
	return "<unresolvedSignature>(" + strconv.Itoa(count) + ")"
}
