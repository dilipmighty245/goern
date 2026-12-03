// Package schema defines Goern's stable on-disk identifiers for the CPG 1.1 core.
// Numeric identifiers belong to Goern's format, not Joern's generated schema.
package schema

const Version = "1.1"

// NodeID is a dense, one-based graph identifier. Zero is always invalid.
type NodeID uint32

// StringID addresses an interned string. Zero denotes the empty string.
type StringID uint32

type NodeKind uint8

const (
	InvalidNode NodeKind = iota
	MetaData
	File
	Namespace
	NamespaceBlock
	TypeDecl
	Type
	Member
	Method
	MethodParameterIn
	MethodParameterOut
	MethodReturn
	Block
	Call
	Identifier
	Literal
	Local
	ControlStructure
	Return
	FieldIdentifier
	MethodRef
	TypeRef
	Modifier
	JumpTarget
	JumpLabel
	Unknown
	TypeArgument
	TypeParameter
	Binding
	Comment
	ConfigFile
	Finding
	KeyValuePair
	Location
	Tag
	TagNodePair
	Annotation
	AnnotationLiteral
	AnnotationParameter
	AnnotationParameterAssign
	ArrayInitializer
	NodeKindCount
)

var nodeNames = [...]string{
	"", "META_DATA", "FILE", "NAMESPACE", "NAMESPACE_BLOCK", "TYPE_DECL", "TYPE", "MEMBER",
	"METHOD", "METHOD_PARAMETER_IN", "METHOD_PARAMETER_OUT", "METHOD_RETURN", "BLOCK", "CALL",
	"IDENTIFIER", "LITERAL", "LOCAL", "CONTROL_STRUCTURE", "RETURN", "FIELD_IDENTIFIER", "METHOD_REF",
	"TYPE_REF", "MODIFIER", "JUMP_TARGET", "JUMP_LABEL", "UNKNOWN", "TYPE_ARGUMENT", "TYPE_PARAMETER",
	"BINDING", "COMMENT", "CONFIG_FILE", "FINDING", "KEY_VALUE_PAIR", "LOCATION", "TAG", "TAG_NODE_PAIR",
	"ANNOTATION", "ANNOTATION_LITERAL", "ANNOTATION_PARAMETER", "ANNOTATION_PARAMETER_ASSIGN", "ARRAY_INITIALIZER",
}

func (kind NodeKind) Valid() bool { return kind > InvalidNode && kind < NodeKindCount }

func (kind NodeKind) String() string {
	if !kind.Valid() {
		return "INVALID_NODE"
	}
	return nodeNames[kind]
}

func ParseNodeKind(name string) (NodeKind, bool) {
	for kind := NodeKind(1); kind < NodeKindCount; kind++ {
		if nodeNames[kind] == name {
			return kind, true
		}
	}
	return InvalidNode, false
}

type EdgeKind uint8

const (
	InvalidEdge EdgeKind = iota
	AST
	CFG
	ReachingDef
	CDG
	CallEdge
	Ref
	Contains
	Argument
	Receiver
	Condition
	SourceFile
	EvalType
	ParameterLink
	Binds
	BindsTo
	AliasOf
	InheritsFrom
	Dominate
	PostDominate
	TaggedBy
	EdgeKindCount
)

var edgeNames = [...]string{
	"", "AST", "CFG", "REACHING_DEF", "CDG", "CALL", "REF", "CONTAINS", "ARGUMENT", "RECEIVER",
	"CONDITION", "SOURCE_FILE", "EVAL_TYPE", "PARAMETER_LINK", "BINDS", "BINDS_TO", "ALIAS_OF",
	"INHERITS_FROM", "DOMINATE", "POST_DOMINATE", "TAGGED_BY",
}

func (kind EdgeKind) Valid() bool { return kind > InvalidEdge && kind < EdgeKindCount }

func (kind EdgeKind) String() string {
	if !kind.Valid() {
		return "INVALID_EDGE"
	}
	return edgeNames[kind]
}

func ParseEdgeKind(name string) (EdgeKind, bool) {
	for kind := EdgeKind(1); kind < EdgeKindCount; kind++ {
		if edgeNames[kind] == name {
			return kind, true
		}
	}
	return InvalidEdge, false
}

// Properties are separated by physical type so a string can never be placed in
// an integer column. Absent values read as zero; optional-value presence and
// list-valued properties are outside this first storage version.
type StringProperty uint8

const (
	InvalidStringProperty StringProperty = iota
	Code
	Name
	FullName
	Filename
	Signature
	TypeFullName
	MethodFullName
	ArgumentName
	CanonicalName
	ParserTypeName
	ASTParentFullName
	ASTParentType
	TypeDeclFullName
	AliasTypeFullName
	Content
	Hash
	Language
	SchemaVersion
	Root
	ControlStructureType
	ModifierType
	Value
	Key
	StringPropertyCount
)

func (property StringProperty) Valid() bool {
	return property > InvalidStringProperty && property < StringPropertyCount
}

type UintProperty uint8

const (
	InvalidUintProperty UintProperty = iota
	LineNumber
	ColumnNumber
	LineNumberEnd
	ColumnNumberEnd
	Order
	UintPropertyCount
)

func (property UintProperty) Valid() bool {
	return property > InvalidUintProperty && property < UintPropertyCount
}

// Signed columns preserve -1 for named arguments and return flow positions.
type IntProperty uint8

const (
	InvalidIntProperty IntProperty = iota
	ArgumentIndex
	Index
	IntPropertyCount
)

func (property IntProperty) Valid() bool {
	return property > InvalidIntProperty && property < IntPropertyCount
}

type ByteProperty uint8

const (
	InvalidByteProperty ByteProperty = iota
	Flags
	EvaluationStrategy
	DispatchType
	IsExternal
	IsVariadic
	BytePropertyCount
)

func (property ByteProperty) Valid() bool {
	return property > InvalidByteProperty && property < BytePropertyCount
}

// Zero is unspecified for the compact CPG string-enumeration encodings.
const (
	EvaluationUnspecified uint8 = iota
	ByValue
	ByReference
	BySharing
)

const (
	DispatchUnspecified uint8 = iota
	StaticDispatch
	DynamicDispatch
	InlinedDispatch
)
