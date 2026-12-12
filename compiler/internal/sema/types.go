// Package sema implements semantic analysis for Yz: scope resolution,
// type inference, type checking, FQN assignment, and structural compatibility.
package sema

import (
	"fmt"
	"strings"

	"yz/internal/ast"
)

// ---------------------------------------------------------------------------
// Type interface
// ---------------------------------------------------------------------------

// Type represents any Yz type.
type Type interface {
	// typeName returns a human-readable representation for error messages.
	typeName() string
	// IsCompatibleWith reports whether this type is structurally compatible
	// with target (i.e., this type can be used where target is expected).
	// Width subtyping: a wider type (more fields) is compatible with a narrower target.
	IsCompatibleWith(target Type) bool
}

// ---------------------------------------------------------------------------
// Built-in scalar types
// ---------------------------------------------------------------------------

// BuiltinType is one of the five scalar built-in types.
type BuiltinType struct {
	name string
}

func (t *BuiltinType) typeName() string { return t.name }

func (t *BuiltinType) IsCompatibleWith(target Type) bool {
	// Built-ins are compatible only with the same built-in or Unknown (error recovery).
	switch u := target.(type) {
	case *BuiltinType:
		return t.name == u.name
	case *UnknownType:
		return true
	case *GenericType:
		return true // generics are resolved at use-site; always compatible for now
	case *MetaType:
		return true // every type satisfies the metatype
	}
	return false
}

func (t *BuiltinType) String() string { return t.name }

// Singleton built-in types — use these throughout the compiler.
var (
	TypInt     = &BuiltinType{name: "Int"}
	TypDecimal = &BuiltinType{name: "Decimal"}
	TypString  = &BuiltinType{name: "String"}
	TypBool    = &BuiltinType{name: "Bool"}
	TypUnit    = &BuiltinType{name: "Unit"}
)

// displayType returns a user-facing name for t.
// Unit is internal; the user-visible term is "nothing".
func displayType(t Type) string {
	if t == TypUnit {
		return "nothing"
	}
	return t.typeName()
}

// typeHasToStr reports whether t exposes a to_str method.
// Used by sema to enforce YZC-0046: ${} interpolation requires to_str.
func typeHasToStr(t Type) bool {
	switch typ := t.(type) {
	case *BuiltinType:
		methods, ok := builtinMethods[typ.name]
		if !ok {
			return false
		}
		_, has := methods["to_str"]
		return has
	case *StructType:
		for _, f := range typ.Fields {
			if f.Name == "to_str" {
				return true
			}
		}
		return false
	case *OptionType:
		return true // std.Option has String()
	case *UnknownType:
		return true // error already reported; avoid cascading errors
	}
	return false
}

// ---------------------------------------------------------------------------
// Tuple type (multi-return)
// ---------------------------------------------------------------------------

// TupleType is the transient type of a multi-return boc call.
// It can only appear on the RHS of a multi-name declaration or assignment;
// it is never stored as a variable's type. (YZC-0012)
type TupleType struct {
	Types []Type
}

func (t *TupleType) typeName() string {
	parts := make([]string, len(t.Types))
	for i, ty := range t.Types {
		parts[i] = ty.typeName()
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func (t *TupleType) IsCompatibleWith(other Type) bool {
	if _, ok := other.(*UnknownType); ok {
		return true
	}
	tt, ok := other.(*TupleType)
	if !ok || len(t.Types) != len(tt.Types) {
		return false
	}
	for i := range t.Types {
		if !t.Types[i].IsCompatibleWith(tt.Types[i]) {
			return false
		}
	}
	return true
}

func (t *TupleType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// Boc type
// ---------------------------------------------------------------------------

// BocParam describes one parameter in a boc type signature.
type BocParam struct {
	Label      string // empty for anonymous / return-type-only entries
	Type       Type
	HasDefault bool
	IsReturn   bool // true for return-type-position entries
}

// bocParamsToFields converts a BocParam slice to StructFields, mapping Label→Name.
// Used when stamping BocLiteralType on a boc literal node.
func bocParamsToFields(params []BocParam) []StructField {
	fields := make([]StructField, len(params))
	for i, p := range params {
		fields[i] = StructField{Name: p.Label, Type: p.Type, HasDefault: p.HasDefault}
	}
	return fields
}

// BocType is the structural type of a boc (function/block).
// Parameters represent inputs; Returns are the types of the last expression(s).
type BocType struct {
	Params  []BocParam
	Returns []Type
}

func (t *BocType) typeName() string {
	var b strings.Builder
	b.WriteString("#(")
	for i, p := range t.Params {
		if i > 0 {
			b.WriteString(", ")
		}
		if p.Label != "" {
			b.WriteString(p.Label)
			b.WriteString(" ")
		}
		b.WriteString(p.Type.typeName())
		if p.HasDefault {
			b.WriteString(" = ...")
		}
	}
	for _, r := range t.Returns {
		b.WriteString(", ")
		b.WriteString(r.typeName())
	}
	b.WriteString(")")
	return b.String()
}

func (t *BocType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *BocType:
		// Structural boc compatibility: same number of required params and
		// compatible return types.
		if len(t.Params) != len(u.Params) {
			return false
		}
		for i := range t.Params {
			if !t.Params[i].Type.IsCompatibleWith(u.Params[i].Type) {
				return false
			}
		}
		// If the target declares no returns, any return type (including Unit) is OK.
		if len(u.Returns) == 0 {
			return true
		}
		if len(t.Returns) != len(u.Returns) {
			return false
		}
		for i := range t.Returns {
			if !t.Returns[i].IsCompatibleWith(u.Returns[i]) {
				return false
			}
		}
		return true
	case *UnknownType:
		return true
	case *GenericType:
		return true
	default:
		_ = u
		return false
	}
}

func (t *BocType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// Struct type (user-defined uppercase boc or anonymous structural type)
// ---------------------------------------------------------------------------

// StructField is one field in a struct type.
type StructField struct {
	Name        string
	Type        Type
	HasDefault  bool     // true when declared via ShortDecl (has an initializer); false = required param
	DefaultExpr ast.Expr // the default initializer expression; non-nil when HasDefault=true
	IsTypeField bool     // field holds a type value (bare GENERIC_IDENT); compile-time only, no runtime slot
	Bound       Type     // non-nil when IsTypeField=true: interface constraint on the associated type
	// IsNestedType is true when the field is a nested type definition
	// (`Bar: { ... }` inside another boc body). For a struct outer type the
	// nested type is bound to an instance and must be reached through one
	// (`f.Bar()`), never through the outer type name (`Foo.Bar()`). (YZC-0082)
	IsNestedType bool
}

// VariantCase is one constructor in a sum type (variant type).
// For `Pet: { Cat(name String, lives Int), Dog(name String, years Int) }`,
// there are two VariantCases: Cat and Dog.
type VariantCase struct {
	Name   string
	Fields []StructField
}

// StructType is the structural type of a user-defined boc or any named type.
// Two StructTypes are compatible if one has at least all the fields of the other.
// IsInterface is set for type-only declarations (`Name #(methods...)`) where all
// params are BocTypes — these generate Go interfaces, not structs.
// IsVariant is set for sum types: `Pet: { Cat(...), Dog(...) }`.
// IsSingleton is set for lowercase body-form bocs that have inner structure
// (inner bocs or BocDecl methods). These are singletons, not constructor types.
// Returns holds the body's last-expression types for singleton bocs (the call return type).
// TypeParams holds formal type parameter names for generic types (e.g., ["V"] for Option[V]).
// TypeConstraints maps each type param to the methods inferred as required on it.
type StructType struct {
	Name            string                          // may be empty for anonymous structural types
	Fields          []StructField                   // in declaration order (merged across all variants)
	IsInterface     bool                            // true when declared as Name #(boc-params...) with no body
	IsVariant       bool                            // true for sum/variant types
	IsSingleton     bool                            // true for lowercase bocs with inner structure
	Returns         []Type                          // body return types (only when IsSingleton=true)
	Variants        []VariantCase                   // variant constructors (only when IsVariant=true)
	TypeParams          []string                        // formal type parameter names (non-nil for generic types)
	TypeConstraints     map[string][]*GenericConstraint // typeParam → inferred method requirements
	ExplicitConstraints map[string][]string             // typeParam → explicit interface names from source
}

func (t *StructType) typeName() string {
	if t.Name != "" {
		return t.Name
	}
	var parts []string
	for _, f := range t.Fields {
		parts = append(parts, fmt.Sprintf("%s %s", f.Name, f.Type.typeName()))
	}
	return "{ " + strings.Join(parts, "; ") + " }"
}

// fieldMap returns a name→type map for fast lookup.
func (t *StructType) fieldMap() map[string]Type {
	m := make(map[string]Type, len(t.Fields))
	for _, f := range t.Fields {
		m[f.Name] = f.Type
	}
	return m
}

// IsCompatibleWith implements width subtyping:
// t is compatible with target if t has at least all of target's fields
// with compatible types.
func (t *StructType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *StructType:
		if t == u {
			return true // same type is always compatible with itself; also breaks recursive cycles
		}
		srcFields := t.fieldMap()
		for _, tf := range u.Fields {
			srcType, ok := srcFields[tf.Name]
			if !ok {
				return false // target has a field this type doesn't
			}
			if !srcType.IsCompatibleWith(tf.Type) {
				return false
			}
			// YZC-0074: if target has a bound on an abstract type field, verify
			// that the source's concrete binding satisfies the bound structurally.
			if tf.IsTypeField && tf.Bound != nil {
				if _, isMeta := srcType.(*MetaType); !isMeta {
					if !srcType.IsCompatibleWith(tf.Bound) {
						return false
					}
				}
			}
		}
		return true
	case *GenericInstType:
		return t.Name == u.Name // same generic struct, possibly different instantiation
	case *UnknownType:
		return true
	case *GenericType:
		return true
	case *MetaType:
		return true // every type satisfies the metatype
	}
	return false
}

func (t *StructType) String() string { return t.typeName() }

// TypeSignature returns the Yz-syntax declaration string for st, used by the
// backtick homoiconic representation when a type name is interpolated.
// Examples:
//
//	Point    → "Point #(x Int, y Int)"
//	Shape    → "Shape #(Empty #(), Circle #(radius Decimal))"
//	Box[T]   → "Box #(T, value T)"
func TypeSignature(st *StructType) string {
	if st.IsVariant {
		var cases []string
		for _, vc := range st.Variants {
			if len(vc.Fields) == 0 {
				cases = append(cases, vc.Name+"()")
			} else {
				var fields []string
				for _, f := range vc.Fields {
					fields = append(fields, f.Name+" "+typeSignatureFieldType(f.Type))
				}
				cases = append(cases, vc.Name+"("+strings.Join(fields, ", ")+")")
			}
		}
		return st.Name + " #(" + strings.Join(cases, ", ") + ")"
	}
	var parts []string
	for _, tp := range st.TypeParams {
		parts = append(parts, tp)
	}
	for _, f := range st.Fields {
		if f.IsTypeField {
			continue // already represented by TypeParams above
		}
		parts = append(parts, f.Name+" "+typeSignatureFieldType(f.Type))
	}
	return st.Name + " #(" + strings.Join(parts, ", ") + ")"
}

// typeSignatureFieldType returns the Yz-syntax type string for a field in TypeSignature.
// Named struct types are expanded recursively; primitives and BocTypes use their names.
func typeSignatureFieldType(t Type) string {
	switch typ := t.(type) {
	case *StructType:
		if !typ.IsInterface && typ.Name != "" {
			return TypeSignature(typ)
		}
		return typ.typeName()
	default:
		return t.typeName()
	}
}

// ---------------------------------------------------------------------------
// BocLiteralType — the uniform type of every boc literal node (YZC-0080)
// ---------------------------------------------------------------------------

// BocLiteralType is the flat structural type assigned to every *ast.BocLiteral.
// Fields holds every element in declaration order: data fields, method entries,
// and type params. Sub-classification into params / methods / returns is deferred
// to the use site.
//
// Returns captures the body's last-expression types so that closure-use-site
// compatibility can compare against BocType.Returns without re-analysing the body.
type BocLiteralType struct {
	Fields  []StructField
	Returns []Type
}

func (t *BocLiteralType) typeName() string {
	var parts []string
	for _, f := range t.Fields {
		if f.Name != "" {
			parts = append(parts, f.Name+" "+f.Type.typeName())
		} else {
			parts = append(parts, f.Type.typeName())
		}
	}
	return "{ " + strings.Join(parts, "; ") + " }"
}

func (t *BocLiteralType) String() string { return t.typeName() }

// fieldMap returns a name→type map for fast lookup.
func (t *BocLiteralType) fieldMap() map[string]Type {
	m := make(map[string]Type, len(t.Fields))
	for _, f := range t.Fields {
		if f.Name != "" {
			m[f.Name] = f.Type
		}
	}
	return m
}

// DeriveInterface extracts the structural #(...) interface from the flat field
// list. Fields with no default value (TypedDecl with nil Value — declared input
// params) become BocParams; stored/method fields (HasDefault=true) are omitted.
// The result can be used to check closure-use-site compatibility.
func (t *BocLiteralType) DeriveInterface() *BocType {
	var params []BocParam
	for _, f := range t.Fields {
		if !f.HasDefault && !f.IsTypeField {
			params = append(params, BocParam{Label: f.Name, Type: f.Type})
		}
	}
	return &BocType{Params: params, Returns: t.Returns}
}

// IsCompatibleWith reports whether this boc literal type is compatible with
// the target type at a use site.
func (t *BocLiteralType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *BocLiteralType:
		// Width subtyping: source must have every field the target requires.
		srcMap := t.fieldMap()
		for _, tf := range u.Fields {
			if tf.Name == "" {
				continue // unnamed positional entries: skip for now
			}
			srcType, ok := srcMap[tf.Name]
			if !ok {
				return false
			}
			if !srcType.IsCompatibleWith(tf.Type) {
				return false
			}
		}
		return true
	case *StructType:
		// Width subtyping against a named struct or interface.
		srcMap := t.fieldMap()
		for _, sf := range u.Fields {
			if sf.IsTypeField {
				continue
			}
			srcType, ok := srcMap[sf.Name]
			if !ok {
				return false
			}
			if !srcType.IsCompatibleWith(sf.Type) {
				return false
			}
		}
		return true
	case *BocType:
		// Closure-use-site: derive the structural BocType and compare.
		return t.DeriveInterface().IsCompatibleWith(u)
	case *UnknownType:
		return true
	case *GenericType:
		return true
	case *MetaType:
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Array type
// ---------------------------------------------------------------------------

// ArrayType is the type `[Elem]`.
type ArrayType struct {
	Elem Type
}

func (t *ArrayType) typeName() string { return "[" + t.Elem.typeName() + "]" }

func (t *ArrayType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *ArrayType:
		return t.Elem.IsCompatibleWith(u.Elem)
	case *UnknownType:
		return true
	case *GenericType:
		return true
	}
	return false
}

func (t *ArrayType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// Dict type
// ---------------------------------------------------------------------------

// DictType is the type `[Key:Val]`.
type DictType struct {
	Key Type
	Val Type
}

func (t *DictType) typeName() string {
	return "[" + t.Key.typeName() + ":" + t.Val.typeName() + "]"
}

func (t *DictType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *DictType:
		return t.Key.IsCompatibleWith(u.Key) && t.Val.IsCompatibleWith(u.Val)
	case *UnknownType:
		return true
	case *GenericType:
		return true
	}
	return false
}

func (t *DictType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// OptionType — built-in optional (returned by dict access d[k])
// ---------------------------------------------------------------------------

// OptionType is the type of `d[k]` for a dict d: Option(V).
type OptionType struct {
	Inner Type
}

func (t *OptionType) typeName() string { return "Option(" + t.Inner.typeName() + ")" }

func (t *OptionType) IsCompatibleWith(target Type) bool {
	switch u := target.(type) {
	case *OptionType:
		return t.Inner.IsCompatibleWith(u.Inner)
	case *UnknownType:
		return true
	case *GenericType:
		return true
	}
	return false
}

func (t *OptionType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// Generic constraints
// ---------------------------------------------------------------------------

// GenericConstraint records one method required on a generic type parameter.
// These are inferred by analyzing how T-typed values are used inside the bodies
// of methods defined on a generic type.
type GenericConstraint struct {
	TypeParam  string // which type param needs this (e.g. "T")
	MethodName string // required method name (e.g. "to_string", "eqeq")
	ParamTypes []Type // arg types at the call site (for constraint synthesis)
	Line       int    // source line where this call appears in the generic body
	Col        int    // source column
	Context    string // "StructName.methodName" — which method requires this
}

// ---------------------------------------------------------------------------
// Generic type parameter
// ---------------------------------------------------------------------------

// GenericType represents an unresolved single-letter type parameter (T, E, K, V…).
// It is compatible with any type during the early analysis passes; generics are
// fully resolved in a later substitution pass.
type GenericType struct {
	Name string // single uppercase letter
}

func (t *GenericType) typeName() string { return t.Name }

func (t *GenericType) IsCompatibleWith(_ Type) bool { return true }

// ---------------------------------------------------------------------------
// MetaType — the type of types (#())
// ---------------------------------------------------------------------------

// MetaType is the type whose values are types. Every UpperCase boc satisfies it.
// It is written #() in the language; users rarely write it directly.
type MetaType struct{}

func (t *MetaType) typeName() string             { return "#()" }
func (t *MetaType) IsCompatibleWith(_ Type) bool { return true }
func (t *MetaType) String() string               { return "#()" }

// TypMeta is the singleton MetaType instance.
var TypMeta = &MetaType{}

func (t *GenericType) String() string { return t.Name }

// ---------------------------------------------------------------------------
// GenericInstType — a generic struct applied to type arguments
// ---------------------------------------------------------------------------

// GenericInstType represents a generic struct instantiation like Box(A) or Option(Int).
// It preserves the type arguments so that substituteType can replace them.
type GenericInstType struct {
	Name     string
	TypeArgs []Type
}

func (t *GenericInstType) typeName() string {
	args := make([]string, len(t.TypeArgs))
	for i, a := range t.TypeArgs {
		args[i] = a.typeName()
	}
	return t.Name + "(" + strings.Join(args, ", ") + ")"
}

func (t *GenericInstType) IsCompatibleWith(_ Type) bool { return true }
func (t *GenericInstType) String() string               { return t.typeName() }

// ---------------------------------------------------------------------------
// PathDependentType — g.Node where g has an abstract (interface) type
// ---------------------------------------------------------------------------

// PathDependentType represents `g.Node` in a boc signature where g's type is an
// interface and Node is an abstract type field (MetaType). It is resolved to a
// concrete type at each call site by substituting the concrete type of g.
type PathDependentType struct {
	Param  string // parameter name in the enclosing sig (e.g. "g")
	Member string // type field name on Param's type (e.g. "Node")
}

func (t *PathDependentType) typeName() string             { return t.Param + "." + t.Member }
func (t *PathDependentType) IsCompatibleWith(_ Type) bool { return true }
func (t *PathDependentType) String() string               { return t.typeName() }

// ---------------------------------------------------------------------------
// Thunk type (lazy boc invocation result)
// ---------------------------------------------------------------------------

// ThunkType wraps the result type of a boc invocation. Every boc call is
// non-blocking; the result is a lazy thunk that materializes on first use.
type ThunkType struct {
	Inner Type
}

func (t *ThunkType) typeName() string { return "Thunk[" + t.Inner.typeName() + "]" }

func (t *ThunkType) IsCompatibleWith(target Type) bool {
	// A Thunk[T] is compatible with T (it materializes on use) and with
	// Thunk[U] when T is compatible with U.
	switch u := target.(type) {
	case *ThunkType:
		return t.Inner.IsCompatibleWith(u.Inner)
	case *UnknownType:
		return true
	case *GenericType:
		return true
	default:
		// A thunk is implicitly compatible with its inner type because it
		// materializes before use.
		return t.Inner.IsCompatibleWith(target)
	}
}

func (t *ThunkType) String() string { return t.typeName() }

// ---------------------------------------------------------------------------
// Unknown / error type
// ---------------------------------------------------------------------------

// UnknownType is used for error recovery — when a type cannot be determined,
// further type errors are suppressed to avoid cascading failures.
type UnknownType struct{}

func (t *UnknownType) typeName() string { return "<unknown>" }

func (t *UnknownType) IsCompatibleWith(_ Type) bool { return true }

func (t *UnknownType) String() string { return "<unknown>" }

// Unknown is the singleton error-recovery type.
var Unknown = &UnknownType{}

// ---------------------------------------------------------------------------
// Namespace type (directory hierarchy node)
// ---------------------------------------------------------------------------

// NamespaceType represents a directory-level namespace node.
// Children maps the next path segment name to a symbol whose type is either
// another NamespaceType (subdirectory) or a PackageType (leaf package).
type NamespaceType struct {
	Children map[string]*Symbol
}

func (t *NamespaceType) typeName() string             { return "<namespace>" }
func (t *NamespaceType) IsCompatibleWith(_ Type) bool { return false }

// ---------------------------------------------------------------------------
// Package type (leaf of namespace tree — imported Go package)
// ---------------------------------------------------------------------------

// PackageType represents a compiled Yz sub-package that has been imported.
// Exports maps each exported Yz name to its sema Symbol.
type PackageType struct {
	PkgAlias   string            // Go import alias, e.g. "front"
	ImportPath string            // full Go import path, e.g. "yzapp/house/front"
	Exports    map[string]*Symbol
}

func (t *PackageType) typeName() string             { return "<package:" + t.ImportPath + ">" }
func (t *PackageType) IsCompatibleWith(_ Type) bool { return false }
