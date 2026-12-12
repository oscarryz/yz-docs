package ir

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"yz/internal/ast"
	"yz/internal/sema"
	"yz/internal/token"
)

// ---------------------------------------------------------------------------
// Public entry point
// ---------------------------------------------------------------------------

// Lower converts an analyzed source file into an IR File.
// pkgName is the Go package name to emit (usually "main" for the entry file).
func Lower(sf *ast.SourceFile, a *sema.Analyzer, pkgName string) *File {
	l := &lowerer{
		analyzer:          a,
		localBocVars:      make(map[string]bool),
		localBodyBocVars:  make(map[string]string),
		nestedTypeGoName:  make(map[*sema.StructType]string),
		tupleResultGoType: make(map[*sema.BocType]string),
	}
	return l.lowerFile(sf, pkgName)
}

// ---------------------------------------------------------------------------
// Lowerer state
// ---------------------------------------------------------------------------

type lowerer struct {
	analyzer *sema.Analyzer
	irFile   *File // current output file — used to accumulate extra imports

	// When lowering a method body, these describe the receiver.
	recvName       string
	recvFields     map[string]bool     // fields accessible via receiver
	recvStructType *sema.StructType    // sema type of the receiver struct (for path-dep resolution)

	// localBocVars tracks local function-literal variables declared via
	// BocDecl inside a boc body (e.g. `foo #(String) { "hello" }`).
	// Their generated function literal already returns *Thunk[T], so calling
	// foo() must NOT be wrapped in an extra ThunkExpr — just emit foo()
	// directly and let the caller force it.
	localBocVars map[string]bool

	// localBodyBocVars maps a local body-form boc Yz name (e.g. "f") to the
	// Go variable name holding its instance (e.g. "_f"). These bocs are
	// lifted to package-level structs; calls go through their Call() method.
	localBodyBocVars map[string]string

	// selfBocName is the Yz name of the local body boc whose Call() body is
	// currently being lowered. Recursive calls to this name inside the body
	// are emitted as self.Call(args) rather than _f.Call(args).
	selfBocName string

	// selfBocDeclName is the Yz name of the top-level BocDecl currently being
	// lowered. Recursive calls to this name inside the body are emitted as
	// self.Call(args) with IsRecursive=true, triggering tail-queue scheduling
	// instead of ScheduleAsSuccessor. (YZC-0036)
	selfBocDeclName string

	// recvMethods tracks method names on the current receiver singleton that
	// can be called unqualified from inside a Call() body (e.g. foo() → self.Foo()).
	// Unlike recvFields (data fields accessed as self.field), these are boc methods
	// that return *Thunk[T] and need special handling in lowerCall / isBocMethodCall.
	recvMethods map[string]bool

	// currentMethodName is the Yz name of the sibling method (lowerMethod /
	// lowerBocDeclAsMethod) currently being lowered. A bare call inside that
	// method's own body whose name matches this is a genuine self-recursive
	// call — it must stay on the async tail-queue path (IsRecursive) rather
	// than being rewritten to a sync call by the YZC-0008 held-cown fix, or a
	// recursive `while`-style call could never let an external caller
	// interleave between iterations.
	currentMethodName string

	// syncEligibleMethods tracks, for the current receiver singleton, which
	// sibling method names are "leaf" methods — their own body makes no boc
	// calls of any kind. Only leaf methods are guaranteed a sync body
	// counterpart in codegen (extractSingleCownThunk bails out on any method
	// whose body needs its own BocGroup Wait, e.g. a self-recursive method).
	// A non-leaf method's cown may not actually be free to reacquire until its
	// own pending sub-work completes, so YZC-0008's Part B sync-rewrite is
	// restricted to calls whose target is in this set — everything else keeps
	// the existing async (capitalize) path, which already handles those
	// shapes correctly via the split-BocGroup pattern.
	syncEligibleMethods map[string]bool

	// syncParams tracks parameter names that are sync callback functions (e.g. from
	// a param declared as `cond #(Bool)` → Go type `func() std.Bool`). These must
	// be called directly — never wrapped in std.Go — because they are already sync.
	syncParams map[string]bool

	// contextName is the name of the enclosing function/boc (e.g. "main").
	// Used to generate unique FQN-based struct names for lifted local bocs.
	contextName string

	// bocGroupCtx holds the name of the BocGroup variable currently in scope
	// for the enclosing lowerBocBody call. When set, statement-position boc
	// calls inside conditional branches register with this group (SpawnExpr)
	// instead of being forced inline (ForceExpr).
	bocGroupCtx string

	// closureHeldCowns is set by lowerCall when processing a BocDecl call
	// that holds cown-bearing struct params via ScheduleMulti. Keys are cown
	// addresses ("&varName.Cown"). Closure arguments lowered while this is set
	// emit sync-body calls (lowercase method, no Force) for those cowns so the
	// closure can be called safely while the cown is held.
	closureHeldCowns map[string]bool

	// anonDecls collects anonymous struct/singleton types generated for anonymous
	// boc literals with inner methods (YZC-0070) and nested sub-singletons
	// (YZC-0091). Prepended to f.Decls after lowering.
	anonDecls    []Decl
	anonBocCount int
	// nestedTypeGoName maps a sema StructType (for a nested type defined inside a
	// singleton, e.g. Window: { size Int } inside room) to its namespaced Go type
	// name (e.g. "_roomWindow"). Populated during lowerStructuredSingleton. (YZC-0081)
	nestedTypeGoName map[*sema.StructType]string

	// tupleResultGoType maps a BocType to the Go result struct name generated
	// for its multi-return values (e.g. "_swapBocResult"). (YZC-0012)
	tupleResultGoType map[*sema.BocType]string

	// outerFields holds the field names of the enclosing struct when lowering
	// methods of a struct-outer nested type (YZC-0082). References to these names
	// inside the inner type's methods are emitted as self._outer.fieldName.
	outerFields map[string]bool

	// methodBody is the body of the method currently being lowered (set by
	// lowerMethod and lowerBocDeclAsMethod, cleared by setReceiver). A name
	// that sema resolved to a declaration inside it is a Go parameter or
	// local, and shadows a receiver or outer field of the same name. (YZC-0082)
	methodBody *ast.BocLiteral

	// hoistCounter names synthetic bindings created by hoistHeldCownCalls
	// (YZC-0107). Monotonic across the whole lowering pass — uniqueness is all
	// that matters, not per-body numbering.
	hoistCounter int
}

// ---------------------------------------------------------------------------
// Scalar type helpers
// ---------------------------------------------------------------------------

// isScalarGoType reports whether t is one of the five built-in scalar Go types
// that support intrinsic lazy state (std.String, std.Int, std.Bool, std.Decimal,
// std.Unit). These return their scalar type directly from public boc methods
// (wrapped in LazyX) rather than *Thunk[T].
func isScalarGoType(t string) bool {
	switch t {
	case "std.String", "std.Int", "std.Bool", "std.Decimal", "std.Unit":
		return true
	}
	return false
}

// thunkOrScalar returns t for scalar types, or "*std.Thunk[t]" for non-scalar.
// Used to determine the return type of a public boc method.
func thunkOrScalar(t string) string {
	if isScalarGoType(t) {
		return t
	}
	return "*std.Thunk[" + t + "]"
}

// ---------------------------------------------------------------------------
// File
// ---------------------------------------------------------------------------

func (l *lowerer) lowerFile(sf *ast.SourceFile, pkgName string) *File {
	f := &File{PkgName: pkgName}
	l.irFile = f

	// Activate the file wrapper's inner scope for LookupInFile (per-file, so
	// multi-file packages each resolve their own inner symbols correctly).
	stmts := sf.Stmts
	if len(sf.Stmts) == 1 {
		if sd, ok := sf.Stmts[0].(*ast.ShortDecl); ok && sd.IsFileWrapper && len(sd.Values) == 1 {
			l.analyzer.UseFileWrapper(sd)
			// Unwrap only when the inner content already contains a same-named boc
			// (e.g., main.yz with `main: {}` inside). Body-only and purely-structured
			// files use the wrapper itself as their singleton — don't unwrap those.
			if bl, ok := sd.Values[0].(*ast.BocLiteral); ok {
				if fileWrapperHasInnerBoc(bl, sd.Names[0].Name) {
					stmts = bl.Elements
				}
			}
		} else {
			l.analyzer.UseFileWrapper(nil)
		}
	} else {
		l.analyzer.UseFileWrapper(nil)
	}

	hasMain := false
	for _, node := range stmts {
		if d := l.lowerTopLevel(node); d != nil {
			f.Decls = append(f.Decls, d)
		}
		if sd, ok := node.(*ast.ShortDecl); ok && len(sd.Names) == 1 && sd.Names[0].Name == "main" {
			if len(sd.Values) == 1 {
				if _, isBoc := sd.Values[0].(*ast.BocLiteral); isBoc {
					hasMain = true
				}
			}
		}
	}
	if hasMain {
		// Emit the entry-point shim: func main() { Main.Call().Force() }
		f.Decls = append(f.Decls, &FuncDecl{
			Name: "main",
			Body: []Stmt{
				&ExprStmt{
					Expr: &ForceExpr{
						Thunk: &FuncCall{
							Func: &FieldAccess{Object: &Ident{Name: "Main"}, Field: "Call"},
							Args: nil,
						},
					},
				},
			},
		})
	}
	// Prepend anonymous struct decls generated for anonymous boc literals.
	if len(l.anonDecls) > 0 {
		prepend := make([]Decl, len(l.anonDecls))
		for i, sd := range l.anonDecls {
			prepend[i] = sd
		}
		f.Decls = append(prepend, f.Decls...)
	}
	return f
}

// addImport adds importPath to the ir.File's import list, deduplicating.
func (l *lowerer) addImport(importPath string) {
	if l.irFile == nil {
		return
	}
	for _, imp := range l.irFile.Imports {
		if imp == importPath {
			return
		}
	}
	l.irFile.Imports = append(l.irFile.Imports, importPath)
}

// fileWrapperHasInnerBoc reports whether the BocLiteral (body of the file
// wrapper) contains a same-named boc — meaning the user wrote an explicit
// same-named boc inside the file, either as a ShortDecl (main: {} inside
// main.yz) or as a BocDecl signature form (while #(cond #(Bool), body #()) {}
// inside while.yz, YZC-0122). When true, the outer wrapper is a no-op
// container and the inner items should be processed as package-level
// declarations. This must stay in sync with the equivalent same-name check
// in sema (analyzer.go's innerScope.LookupLocal in the file-wrapper handling),
// which already recognizes both forms.
func fileWrapperHasInnerBoc(bl *ast.BocLiteral, name string) bool {
	for _, elem := range bl.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 && e.Names[0].Name == name {
				if _, isBoc := e.Values[0].(*ast.BocLiteral); isBoc {
					return true
				}
			}
		case *ast.BocDecl:
			if e.Name.Name == name {
				return true
			}
		}
	}
	return false
}

func (l *lowerer) lowerTopLevel(node ast.Node) Decl {
	switch n := node.(type) {
	case *ast.ShortDecl:
		return l.lowerTopShortDecl(n)
	case *ast.BocDecl:
		// Uppercase name + no body → type-only declaration: emit struct without constructor.
		if n.Body == nil && isUppercase(n.Name.Name) {
			return l.lowerTypeOnlyDecl(n)
		}
		return l.lowerBocDecl(n)
	case *ast.Assignment:
		return l.lowerTopAssignment(n)
	default:
		return nil
	}
}

// lowerTopAssignment handles the declare-then-assign pattern at top level:
//
//	greet #(name String)       ← declares greet as a BocType (no body)
//	greet = { name String; … } ← assigns the body, emitted as a FuncDecl
//
// Only Assignment nodes whose target is a known BocType symbol and whose
// value is a BocLiteral are lowered; all others are silently ignored.
func (l *lowerer) lowerTopAssignment(asgn *ast.Assignment) Decl {
	if asgn.Target == nil || len(asgn.Values) != 1 {
		return nil
	}
	id, ok := asgn.Target.(*ast.Ident)
	if !ok {
		return nil
	}
	bocLit, ok := asgn.Values[0].(*ast.BocLiteral)
	if !ok {
		return nil
	}
	sym := l.analyzer.LookupInFile(id.Name)
	if sym == nil {
		return nil
	}
	bt, ok := sym.Type.(*sema.BocType)
	if !ok {
		return nil
	}

	// Use AST sig for return type to preserve generic TypeArgs; also collect type params.
	var typeParams []string
	resultType := "std.Unit"
	if bws, ok := sym.Node.(*ast.BocDecl); ok {
		resultType = l.getResultTypeFromSig(bws.Sig, bt, bws.BodyOnly)
		typeParams = collectSigTypeParams(bws.Sig)
	} else if len(bt.Returns) > 0 {
		resultType = l.goType(bt.Returns[0])
	}
	// Collect params from the body's leading TypedDecls or signature-only BocDecls.
	// Boc-typed params are registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls (see lowerBodyOnlySingleton).
	var params []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	for _, elem := range bocLit.Elements {
		if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
			params = append(params, &ParamSpec{Name: td.Name.Name, Type: l.goTypeFromTypeExpr(td.Type)})
		} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
			params = append(params, &ParamSpec{Name: bd.Name.Name, Type: l.goTypeFromTypeExpr(bd.Sig)})
			if l.syncParams == nil {
				l.syncParams = map[string]bool{}
			}
			l.syncParams[bd.Name.Name] = true
		} else {
			break
		}
	}

	// Generic: keep as FuncDecl.
	if len(typeParams) > 0 {
		prev := l.setReceiver("", nil)
		bocBodyStmts := l.lowerBocBody(bocLit, resultType, "")
		l.restoreReceiver(prev)
		var funcBody []Stmt
		if len(bocBodyStmts) == 1 {
			if es, ok := bocBodyStmts[0].(*ExprStmt); ok {
				funcBody = []Stmt{&ReturnStmt{Value: es.Expr}}
			}
		}
		if funcBody == nil {
			funcBody = bocBodyStmts
		}
		return &FuncDecl{
			Name:       id.Name,
			TypeParams: typeParams,
			Params:     params,
			Results:    []string{thunkOrScalar(resultType)},
			Body:       funcBody,
		}
	}

	// Non-generic: lower as singleton struct (same model as lowerBocDecl).
	var sig *ast.BocTypeExpr
	if bws, ok := sym.Node.(*ast.BocDecl); ok {
		sig = bws.Sig
	}
	return l.lowerBocDeclAsSingleton(id.Name, sig, bocLit, params, resultType)
}

// buildInterfaceDecl builds an InterfaceDecl from a StructType whose fields
// are BocType methods and/or abstract type fields (MetaType). Used by both
// lowerTypeOnlyDecl (sig form) and lowerStructBoc (body form).
func (l *lowerer) buildInterfaceDecl(name string, st *sema.StructType) *InterfaceDecl {
	id := &InterfaceDecl{Name: name}
	for _, f := range st.Fields {
		if f.IsTypeField {
			continue
		}
		bt, _ := f.Type.(*sema.BocType)
		var resultType string
		if bt != nil && len(bt.Returns) == 1 {
			resultType = l.goType(bt.Returns[0])
		} else if bt != nil {
			resultType = "std.Unit"
		} else {
			// Data field: accessor returns the field's own type.
			resultType = l.goType(f.Type)
		}
		var params []*ParamSpec
		if bt != nil {
			for _, p := range bt.Params {
				if !p.IsReturn && p.Label != "" {
					params = append(params, &ParamSpec{
						Name: p.Label,
						Type: l.goType(p.Type),
					})
				}
			}
		}
		id.Methods = append(id.Methods, &InterfaceMethod{
			Name:       goMethodNameStr(f.Name),
			Params:     params,
			ResultType: resultType,
		})
	}
	return id
}

// emitSyntheticInterface looks up a sema-synthesised interface by name (these
// start with "_") and appends its InterfaceDecl to the current IR file so it
// appears in the Go output before the struct that references it.
func (l *lowerer) emitSyntheticInterface(name string) {
	sym := l.analyzer.LookupInFile(name)
	if sym == nil {
		return
	}
	st, ok := sym.Type.(*sema.StructType)
	if !ok || !st.IsInterface {
		return
	}
	l.irFile.Decls = append(l.irFile.Decls, l.buildInterfaceDecl(name, st))
}

// lowerTypeOnlyDecl lowers `Name #(params)` (no body) into a Go struct
// declaration without a constructor. The struct type exists so it can be used
// as a parameter/variable type; instances cannot be created until a body is
// attached (structural typing is enforced by sema).
func (l *lowerer) lowerTypeOnlyDecl(bws *ast.BocDecl) Decl {
	semType := l.analyzer.ExprType(bws)
	st, ok := semType.(*sema.StructType)
	if !ok {
		return nil
	}
	if st.IsInterface {
		return l.buildInterfaceDecl(bws.Name.Name, st)
	}
	// Mixed or data-only: separate data fields from BocType fields.
	var dataFields, bocFields []sema.StructField
	for _, f := range st.Fields {
		if f.IsTypeField {
			continue // compile-time only; no runtime slot
		}
		if _, isBoc := f.Type.(*sema.BocType); isBoc {
			bocFields = append(bocFields, f)
		} else {
			dataFields = append(dataFields, f)
		}
	}

	// Data fields only (no BocType params) → plain struct, no constructor.
	if len(bocFields) == 0 {
		sd := &StructDecl{Name: bws.Name.Name, NoConstructor: true}
		for _, f := range dataFields {
			sd.Fields = append(sd.Fields, &FieldSpec{Name: f.Name, Type: l.goType(f.Type)})
		}
		return sd
	}

	// Mixed: data fields + BocType fields → struct with constructor + method wrappers.
	sd := &StructDecl{Name: bws.Name.Name}
	for _, f := range dataFields {
		sd.Fields = append(sd.Fields, &FieldSpec{Name: f.Name, Type: l.goType(f.Type)})
	}
	for _, f := range bocFields {
		bt := f.Type.(*sema.BocType)
		sd.Fields = append(sd.Fields, &FieldSpec{Name: f.Name, Type: l.bocFuncType(bt)})
		sd.Methods = append(sd.Methods, l.bocFieldMethod(bws.Name.Name, f.Name, bt))
	}
	return sd
}

// bocFuncType returns the Go function type string for a BocType field.
// e.g. BocType{Params:[], Returns:[Unit]} → "func() *std.Thunk[std.Unit]"
func (l *lowerer) bocFuncType(bt *sema.BocType) string {
	var paramTypes []string
	for _, p := range bt.Params {
		if !p.IsReturn {
			paramTypes = append(paramTypes, l.goType(p.Type))
		}
	}
	resultType := "std.Unit"
	if len(bt.Returns) > 0 {
		resultType = l.goType(bt.Returns[0])
	}
	return fmt.Sprintf("func(%s) *std.Thunk[%s]", strings.Join(paramTypes, ", "), resultType)
}

// bocFieldMethod generates a method wrapper that delegates to a function field.
// e.g. field "greet" → func (self *Name) Greet() *std.Thunk[std.Unit] { return self.greet() }
func (l *lowerer) bocFieldMethod(typeName, fieldName string, bt *sema.BocType) *MethodDecl {
	var params []*ParamSpec
	var args []Expr
	for _, p := range bt.Params {
		if !p.IsReturn && p.Label != "" {
			params = append(params, &ParamSpec{Name: p.Label, Type: l.goType(p.Type)})
			args = append(args, &Ident{Name: p.Label})
		}
	}
	resultType := "std.Unit"
	if len(bt.Returns) > 0 {
		resultType = l.goType(bt.Returns[0])
	}
	return &MethodDecl{
		RecvType: "*" + typeName,
		RecvName: "self",
		Name:     capitalize(fieldName),
		Params:   params,
		Results:  []string{thunkOrScalar(resultType)},
		Body: []Stmt{
			&ReturnStmt{Value: &FuncCall{
				Func: &FieldAccess{Object: &Ident{Name: "self"}, Field: fieldName},
				Args: args,
			}},
		},
	}
}

// fillDefaults fills in lowered default expressions for omitted optional params
// in a BocDecl call. sigParams is the raw AST param list from the signature.
// loweredArgs is the already-lowered positional args from the call site.
// Any trailing params that have a Default expression are filled in automatically.
func (l *lowerer) fillDefaults(loweredArgs []Expr, sigParams []*ast.BocParam) []Expr {
	// Collect named input params (same filter as lowerBocDecl).
	var inputs []*ast.BocParam
	for _, p := range sigParams {
		if p.Variant == nil && p.Label != "" {
			inputs = append(inputs, p)
		}
	}
	if len(loweredArgs) >= len(inputs) {
		return loweredArgs // all args already provided
	}
	result := make([]Expr, len(inputs))
	copy(result, loweredArgs)
	for i := len(loweredArgs); i < len(inputs); i++ {
		if inputs[i].Default != nil {
			result[i] = l.lowerExpr(inputs[i].Default)
		}
	}
	return result
}

// hasNamedArgs reports whether any argument in the list carries a label.
func hasNamedArgs(args []*ast.Argument) bool {
	for _, a := range args {
		if a.Label != "" {
			return true
		}
	}
	return false
}

// lowerArgsByLabel dispatches labeled/positional call arguments into a result
// slice of len(names). defaults[i] is the default expression for position i, or
// nil when there is no default. Pass a nil defaults slice when defaults are not
// supported (e.g. struct constructors).
func (l *lowerer) lowerArgsByLabel(callArgs []*ast.Argument, names []string, defaults []*ast.BocParam) []Expr {
	byLabel := map[string]ast.Expr{}
	var positional []ast.Expr
	for _, a := range callArgs {
		if a.Label != "" {
			byLabel[a.Label] = a.Value
		} else {
			positional = append(positional, a.Value)
		}
	}

	result := make([]Expr, len(names))
	posIdx := 0
	for i, name := range names {
		if val, ok := byLabel[name]; ok {
			result[i] = l.lowerExpr(val)
		} else if posIdx < len(positional) {
			result[i] = l.lowerExpr(positional[posIdx])
			posIdx++
		} else if defaults != nil && defaults[i] != nil && defaults[i].Default != nil {
			result[i] = l.lowerExpr(defaults[i].Default)
		}
	}
	return result
}

// lowerNamedArgs lowers call arguments in canonical param order, supporting
// named (label:) arguments, order independence, and any-position defaults.
//
// sigParams must be the filtered list of input params in declaration order
// (same filter as fillDefaults: Label != "" && Variant == nil).
func (l *lowerer) lowerNamedArgs(callArgs []*ast.Argument, sigParams []*ast.BocParam) []Expr {
	if len(sigParams) == 0 {
		var result []Expr
		for _, a := range callArgs {
			result = append(result, l.lowerExpr(a.Value))
		}
		return result
	}

	if !hasNamedArgs(callArgs) {
		// Fast path: positional + trailing defaults.
		var result []Expr
		for _, a := range callArgs {
			result = append(result, l.lowerExpr(a.Value))
		}
		for i := len(result); i < len(sigParams); i++ {
			if sigParams[i].Default != nil {
				result = append(result, l.lowerExpr(sigParams[i].Default))
			}
		}
		return result
	}

	names := make([]string, len(sigParams))
	for i, p := range sigParams {
		names[i] = p.Label
	}
	return l.lowerArgsByLabel(callArgs, names, sigParams)
}

// lowerStructArgs lowers call arguments for a struct constructor in canonical
// field order, supporting named (label:) arguments and field default values.
// Only non-BocType, non-type fields are constructor params.
func (l *lowerer) lowerStructArgs(callArgs []*ast.Argument, st *sema.StructType) []Expr {
	if !hasNamedArgs(callArgs) {
		var result []Expr
		for _, a := range callArgs {
			result = append(result, l.lowerExpr(a.Value))
		}
		return result
	}

	// Build label→value map for named args.
	byLabel := map[string]ast.Expr{}
	for _, a := range callArgs {
		if a.Label != "" {
			byLabel[a.Label] = a.Value
		}
	}

	// Emit args in field order; use DefaultExpr for omitted optional fields.
	var result []Expr
	for _, f := range st.Fields {
		if _, isBoc := f.Type.(*sema.BocType); isBoc {
			continue
		}
		if f.IsTypeField {
			continue
		}
		if val, ok := byLabel[f.Name]; ok {
			result = append(result, l.lowerExpr(val))
		} else if f.DefaultExpr != nil {
			result = append(result, l.lowerExpr(f.DefaultExpr))
		} else {
			result = append(result, nil) // missing required field — sema already reported an error
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// Top-level ShortDecl dispatch
// ---------------------------------------------------------------------------

func (l *lowerer) lowerTopShortDecl(d *ast.ShortDecl) Decl {
	if len(d.Names) != 1 || len(d.Values) != 1 {
		return nil // multi-assign at top level — not yet supported
	}
	name := d.Names[0]
	bocLit, isBoc := d.Values[0].(*ast.BocLiteral)
	if !isBoc {
		// Type alias: uppercase name + bare-ident RHS that resolves to a struct type.
		// e.g. `Bar : Foo` → `type Bar = Foo`
		if isUppercase(name.Name) {
			if ident, ok := d.Values[0].(*ast.Ident); ok {
				if st, ok := l.analyzer.ExprType(d.Values[0]).(*sema.StructType); ok && st.Name == ident.Name {
					return &TypeAliasDecl{Name: name.Name, Target: ident.Name}
				}
			}
			// Generic instantiation alias: uppercase + CallExpr RHS with GenericInstType result.
			// e.g. `StringBox : Box(String)` → `type StringBox = Box[std.String]`
			if _, ok := d.Values[0].(*ast.CallExpr); ok {
				if git, ok := l.analyzer.ExprType(d.Values[0]).(*sema.GenericInstType); ok {
					target := strings.TrimPrefix(l.goType(git), "*")
					return &TypeAliasDecl{Name: name.Name, Target: target}
				}
			}
		}
		// A simple `x: expr` at top level — treat as a singleton with one field.
		return l.lowerSimpleTopDecl(name.Name, d.Values[0])
	}

	// name #(params) { body } is BocDecl; plain name: { body } lands here.
	if isUppercase(name.Name) {
		return l.lowerStructBoc(name.Name, bocLit)
	}
	return l.lowerSingletonBoc(name.Name, bocLit)
}

// lowerSimpleTopDecl wraps a scalar top-level assignment in a singleton with
// a single field (e.g. `x: 42` → var x = &_xBoc{x: NewInt(42)}).
func (l *lowerer) lowerSimpleTopDecl(name string, val ast.Expr) Decl {
	expr := l.lowerExpr(val)
	typ := l.goType(l.analyzer.ExprType(val))
	return &SingletonDecl{
		TypeName: "_" + name + "Boc",
		VarName:  name,
		Fields:   []*FieldSpec{{Name: name, Type: typ, Init: expr}},
	}
}

// ---------------------------------------------------------------------------
// Singleton boc
// ---------------------------------------------------------------------------

// lowerSingletonBoc dispatches to either lowerBodyOnlySingleton (for pure
// body-form bocs like main: { ... } whose sema type is BocType) or
// lowerStructuredSingleton (for bocs that also have fields and inner methods,
// whose sema type is StructType{IsSingleton:true}).
func (l *lowerer) lowerSingletonBoc(name string, b *ast.BocLiteral) *SingletonDecl {
	sym := l.analyzer.LookupInFile(name)
	if sym != nil {
		if _, isBoc := sym.Type.(*sema.BocType); isBoc {
			return l.lowerBodyOnlySingleton(name, b)
		}
	}
	return l.lowerStructuredSingleton(name, b)
}

// lowerBodyOnlySingleton lowers a pure body-form singleton boc (one whose
// body is all statements with no fields or inner methods) into a struct with
// a single Call() method.  Example: main: { print("hello") } becomes
// type _mainBoc struct{} + func (self *_mainBoc) Call() *Thunk[Unit] + var Main.
func (l *lowerer) lowerBodyOnlySingleton(name string, b *ast.BocLiteral) *SingletonDecl {
	typeName := "_" + name + "Boc"
	sd := &SingletonDecl{TypeName: typeName, VarName: capitalize(name)}

	// Determine the actual return type from sema (YZC-0004).
	resultType := "std.Unit"
	nReturns := 0
	var bocTypeRef *sema.BocType
	if sym := l.analyzer.LookupInFile(name); sym != nil {
		if bt, ok := sym.Type.(*sema.BocType); ok {
			bocTypeRef = bt
			nReturns = len(bt.Returns)
		}
	}

	if nReturns == 1 {
		if rt := l.goType(bocTypeRef.Returns[0]); rt != "std.Unit" {
			resultType = rt
		}
	} else if nReturns > 1 {
		// Generate a plain result struct for multi-return (YZC-0012).
		resultStructName := "_" + name + "BocResult"
		var fields []*FieldSpec
		for i, ret := range bocTypeRef.Returns {
			fields = append(fields, &FieldSpec{Name: fmt.Sprintf("_r%d", i), Type: l.goType(ret)})
		}
		l.anonDecls = append(l.anonDecls, &StructDecl{
			Name:         resultStructName,
			Fields:       fields,
			IsResultType: true,
		})
		l.tupleResultGoType[bocTypeRef] = resultStructName
		resultType = resultStructName
	}

	// Collect leading declarations as Call() params: TypedDecl-no-value or signature-only BocDecl.
	// e.g. `foo: { n Int; b #(String); print(n) }` → Call(a std.String, b func() std.String)
	// Boc-typed params are also registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls — mirroring the syncParams
	// registration lowerBocDeclAsSingleton does for the explicit-signature form of the
	// same shorthand (`bar #(a String, b #(String)) { ... }`).
	var params []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	for _, elem := range b.Elements {
		if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
			params = append(params, &ParamSpec{
				Name: td.Name.Name,
				Type: l.goTypeFromTypeExpr(td.Type),
			})
		} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
			// signature-only function declaration used as a param e.g. `b #(String)`
			params = append(params, &ParamSpec{
				Name: bd.Name.Name,
				Type: l.goTypeFromTypeExpr(bd.Sig),
			})
			if l.syncParams == nil {
				l.syncParams = map[string]bool{}
			}
			l.syncParams[bd.Name.Name] = true
		} else {
			break
		}
	}

	prevCtx := l.contextName
	l.contextName = name
	defer func() { l.contextName = prevCtx }()

	innerStmts := l.lowerSingletonBodyStmts(b.Elements)

	if nReturns > 1 {
		// Multi-return: pop N trailing ExprStmts and combine into StructLitExpr return.
		// lowerSingletonBodyStmts appends ReturnStmt(UnitLit) — strip it first.
		if n := len(innerStmts); n > 0 {
			if rs, ok := innerStmts[n-1].(*ReturnStmt); ok {
				if _, isUnit := rs.Value.(*UnitLit); isUnit {
					innerStmts = innerStmts[:n-1]
				}
			}
		}
		var retExprs []Expr
		for len(retExprs) < nReturns && len(innerStmts) > 0 {
			last := innerStmts[len(innerStmts)-1]
			if es, ok := last.(*ExprStmt); ok {
				retExprs = append([]Expr{es.Expr}, retExprs...) // prepend to preserve order
				innerStmts = innerStmts[:len(innerStmts)-1]
			} else {
				break
			}
		}
		if len(retExprs) == nReturns {
			structName := l.tupleResultGoType[bocTypeRef]
			var fieldInits []*FieldInit
			for i, e := range retExprs {
				fieldInits = append(fieldInits, &FieldInit{Name: fmt.Sprintf("_r%d", i), Value: e})
			}
			innerStmts = append(innerStmts, &ReturnStmt{Value: &StructLitExpr{TypeName: structName, Fields: fieldInits}})
		} else {
			innerStmts = append(innerStmts, &ReturnStmt{Value: &UnitLit{}})
		}
	} else if resultType != "std.Unit" {
		// For non-Unit returns: lowerSingletonBodyStmts appends ReturnStmt(unit) after
		// the last value expression. Fix up the return in two cases:
		//
		// Case 1: [..., ExprStmt(val), ReturnStmt(unit)]
		//   → [..., ReturnStmt(val)]   (plain expression return)
		//
		// Case 2: [..., DeclStmt(bgN), SpawnExpr(void), ..., WaitStmt, ReturnStmt(unit)]
		//   The last void SpawnExpr is the return value — assign it a StoreVar and
		//   pre-declare the variable so it is visible after the Schedule closure.
		n := len(innerStmts)
		if n >= 2 {
			if ru, ok := innerStmts[n-1].(*ReturnStmt); ok {
				if _, isUnit := ru.Value.(*UnitLit); isUnit {
					if es, ok := innerStmts[n-2].(*ExprStmt); ok {
						// Case 1.
						innerStmts = append(innerStmts[:n-2], &ReturnStmt{Value: es.Expr})
					} else if _, isWait := innerStmts[n-2].(*WaitStmt); isWait {
						// Case 2: scan backwards for the last void SpawnExpr.
						for i := n - 3; i >= 0; i-- {
							es2, ok2 := innerStmts[i].(*ExprStmt)
							if !ok2 {
								continue
							}
							sp, ok3 := es2.Expr.(*SpawnExpr)
							if !ok3 || sp.StoreVar != "" {
								continue
							}
							retVar := "_bocret"
							sp.StoreVar = retVar
							// Find the BocGroup DeclStmt to insert the pre-declaration before it.
							insertAt := i
							for j := i - 1; j >= 0; j-- {
								if ds, ok4 := innerStmts[j].(*DeclStmt); ok4 {
									if _, isNew := ds.Init.(*NewGroupExpr); isNew {
										insertAt = j
										break
									}
								}
							}
							retDecl := &DeclStmt{Name: retVar, Type: resultType}
							newStmts := make([]Stmt, 0, len(innerStmts)+1)
							newStmts = append(newStmts, innerStmts[:insertAt]...)
							newStmts = append(newStmts, retDecl)
							newStmts = append(newStmts, innerStmts[insertAt:n-1]...)
							newStmts = append(newStmts, &ReturnStmt{Value: &Ident{Name: retVar}})
							innerStmts = newStmts
							break
						}
					}
				}
			}
		}
	}

	thunk := &ThunkExpr{ResultType: resultType, Body: innerStmts, Spawn: true, RecvCown: "&self.Cown"}
	callMethod := &MethodDecl{
		RecvType: "*" + typeName,
		RecvName: "self",
		Name:     "Call",
		Params:   params,
		Results:  []string{thunkOrScalar(resultType)},
		Body:     []Stmt{&ExprStmt{Expr: thunk}},
	}
	sd.Methods = append(sd.Methods, callMethod)
	return sd
}

// lowerSingletonBodyStmts produces the inner statements for a body-only
// singleton's Call() method body.  Consecutive boc method calls are batched
// into BocGroups so they run concurrently and are joined before the next
// statement (same semantics as the old lowerMainBoc).
// pendingBocDecl holds one entry in a concurrent-dispatch batch.
// name and typ are non-empty for named declarations (ShortDecl/TypedDecl result);
// empty for void boc calls (statement-position expressions).
type pendingBocDecl struct {
	name string
	typ  string
	expr ast.Expr
}

func (l *lowerer) lowerSingletonBodyStmts(elems []ast.Node) []Stmt {
	var stmts []Stmt
	var pending []pendingBocDecl
	bgIdx := 0

	flushGroup := func() {
		if len(pending) == 0 {
			return
		}
		bgVar := fmt.Sprintf("_bg%d", bgIdx)
		bgIdx++
		stmts = append(stmts, &DeclStmt{Name: bgVar, Init: &NewGroupExpr{}})
		for _, pc := range pending {
			callExpr := l.lowerExpr(pc.expr)
			isScalar := l.isScalarBocCallExpr(pc.expr)
			if pc.name != "" {
				storeAnyType := l.pathDepStoreType(pc.expr, pc.typ)
				// Always emit pre-declaration so the var is accessible after BocGroup.Wait().
				stmts = append(stmts, &DeclStmt{Name: pc.name, Type: pc.typ})
				stmts = append(stmts, &ExprStmt{Expr: &SpawnExpr{
					GroupVar:     bgVar,
					StoreVar:     pc.name,
					StoreAnyType: storeAnyType,
					IsScalar:     isScalar,
					Thunk:        callExpr,
				}})
			} else {
				stmts = append(stmts, &ExprStmt{Expr: &SpawnExpr{GroupVar: bgVar, IsScalar: isScalar, Thunk: callExpr}})
			}
		}
		stmts = append(stmts, &WaitStmt{GroupVar: bgVar})
		pending = nil
	}

	// pendingNames tracks names declared by pending boc calls for dependency detection.
	pendingNames := map[string]bool{}

	addPending := func(pc pendingBocDecl) {
		pending = append(pending, pc)
		if pc.name != "" {
			pendingNames[pc.name] = true
		}
	}

	origFlush := flushGroup
	flushGroup = func() {
		origFlush()
		pendingNames = map[string]bool{}
	}

	for _, elem := range elems {
		// Void boc call at statement position.
		if expr, ok := elem.(ast.Expr); ok && l.isBocMethodCall(expr) {
			if exprRefsAny(expr, pendingNames) {
				flushGroup()
			}
			addPending(pendingBocDecl{expr: expr})
			continue
		}
		// Named boc call: short declaration or typed declaration.
		if sd, ok := elem.(*ast.ShortDecl); ok && len(sd.Names) == 1 && len(sd.Values) == 1 {
			if _, isBocLit := sd.Values[0].(*ast.BocLiteral); !isBocLit && l.isBocMethodCall(sd.Values[0]) {
				if synced := l.trySyncExpr(sd.Values[0]); synced != nil {
					flushGroup()
					stmts = append(stmts, &DeclStmt{Name: sd.Names[0].Name, Init: synced})
					continue
				}
				if exprRefsAny(sd.Values[0], pendingNames) {
					flushGroup()
				}
				goType := l.goTypeForVar(l.analyzer.ExprType(sd.Values[0]))
				if goType == "" {
					goType = "any"
				}
				addPending(pendingBocDecl{name: sd.Names[0].Name, typ: goType, expr: sd.Values[0]})
				continue
			}
		}
		if td, ok := elem.(*ast.TypedDecl); ok && td.Value != nil && l.isBocMethodCall(td.Value) {
			if synced := l.trySyncExpr(td.Value); synced != nil {
				flushGroup()
				stmts = append(stmts, &DeclStmt{Name: td.Name.Name, Init: synced})
				continue
			}
			if exprRefsAny(td.Value, pendingNames) {
				flushGroup()
			}
			goType := l.goTypeForVar(l.analyzer.ExprType(td.Value))
			if goType == "" {
				goType = "any"
			}
			addPending(pendingBocDecl{name: td.Name.Name, typ: goType, expr: td.Value})
			continue
		}
		// Non-boc statement: flush pending group, then emit normally.
		flushGroup()
		stmts = append(stmts, l.lowerMainStmt(elem)...)
	}
	flushGroup()

	if len(stmts) == 0 || !isReturnStmt(stmts[len(stmts)-1]) {
		stmts = append(stmts, &ReturnStmt{Value: &UnitLit{}})
	}
	return stmts
}

func (l *lowerer) lowerStructuredSingleton(name string, b *ast.BocLiteral) *SingletonDecl {
	typeName := "_" + name + "Boc"
	sd := &SingletonDecl{TypeName: typeName, VarName: capitalize(name)}

	// Collect field names so methods can detect field access.
	fieldNames := l.collectFieldNames(b)

	// Pre-scan: collect all method names before lowering any method body, so that
	// recursive and cross-method calls can be resolved as self.Method() inside bodies.
	methodNames := l.collectMethodNames(b)
	methodEligible := l.collectMethodEligibility(b, methodNames)

	// Collect statement elements (expressions, assignments) for the optional Call() method.
	var stmtElems []ast.Node

	// Pre-compute extra cowns from struct-typed fields so every method in this
	// singleton acquires all field cowns atomically via ScheduleMulti.
	extraCowns := l.structFieldCowns(b)

	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				inner, isInnerBoc := e.Values[0].(*ast.BocLiteral)
				if isInnerBoc && !isUppercase(e.Names[0].Name) {
					bocSemType := l.analyzer.ExprType(e)
					// Sub-singleton: lowercase boc with inner structure (IsSingleton) → nested
					// struct field rather than a method (YZC-0091).
					if st, ok := bocSemType.(*sema.StructType); ok && st.IsSingleton {
						childName := e.Names[0].Name
						subSD := l.lowerStructuredSingleton(name+capitalize(childName), inner)
						subSD.VarName = "" // embedded, not a package-level var
						l.anonDecls = append(l.anonDecls, subSD)
						sd.Fields = append(sd.Fields, &FieldSpec{
							Name: childName,
							Type: "*" + subSD.TypeName,
							Init: &NewStructExpr{TypeName: subSD.TypeName},
						})
						continue
					}
					// Inner boc → method. The BocType is on the ShortDecl, not the BocLiteral.
					prevMethods := l.recvMethods
					prevEligible := l.syncEligibleMethods
					l.recvMethods = methodNames
					l.syncEligibleMethods = methodEligible
					m := l.lowerMethod(e.Names[0].Name, "*"+typeName, inner, fieldNames, bocSemType)
					l.recvMethods = prevMethods
					l.syncEligibleMethods = prevEligible
					applyExtraCowns(m, extraCowns)
					sd.Methods = append(sd.Methods, m)
					continue
				}
				// Nested type definition: uppercase BocLiteral → package-level namespaced struct.
				// e.g. `Window: { size Int }` inside `room` → type _roomWindow struct {...} (YZC-0081)
				if isInnerBoc && isUppercase(e.Names[0].Name) {
					fieldName := e.Names[0].Name
					goTypeName := "_" + name + strings.ToLower(fieldName[:1]) + fieldName[1:]
					if st, ok := l.analyzer.ExprType(e).(*sema.StructType); ok {
						nested := l.lowerNestedStructType(goTypeName, st)
						l.anonDecls = append(l.anonDecls, nested)
						l.nestedTypeGoName[st] = goTypeName
					}
					continue
				}
			}
			// Otherwise it's a field.
			for i, n := range e.Names {
				var initExpr Expr
				if i < len(e.Values) {
					initExpr = l.lowerExpr(e.Values[i])
				}
				typ := l.goType(l.analyzer.ExprType(l.valueAt(e.Values, i)))
				sd.Fields = append(sd.Fields, &FieldSpec{Name: n.Name, Type: typ, Init: initExpr})
			}

		case *ast.TypedDecl:
			// Typed field without value (parameter-style).
			typ := l.goTypeFromTypeExpr(e.Type)
			var initExpr Expr
			if e.Value != nil {
				initExpr = l.lowerExpr(e.Value)
			}
			sd.Fields = append(sd.Fields, &FieldSpec{Name: e.Name.Name, Type: typ, Init: initExpr})

		case *ast.BocDecl:
			if e.Body != nil {
				prevMethods := l.recvMethods
				prevEligible := l.syncEligibleMethods
				l.recvMethods = methodNames
				l.syncEligibleMethods = methodEligible
				m := l.lowerBocDeclAsMethod(e, "*"+typeName, fieldNames)
				l.recvMethods = prevMethods
				l.syncEligibleMethods = prevEligible
				applyExtraCowns(m, extraCowns)
				sd.Methods = append(sd.Methods, m)
			}

		default:
			// Statement element (expression, assignment, return) → goes into Call() body.
			stmtElems = append(stmtElems, elem)
		}
	}

	// If there are statement elements, generate a Call() method.
	if len(stmtElems) > 0 {
		prevCtx := l.contextName
		l.contextName = name

		prevMethods := l.recvMethods
		prevEligible := l.syncEligibleMethods
		l.recvMethods = methodNames
		l.syncEligibleMethods = methodEligible

		prev := l.setReceiver("self", fieldNames)
		innerStmts := l.lowerSingletonBodyStmts(stmtElems)
		l.restoreReceiver(prev)

		l.recvMethods = prevMethods
		l.syncEligibleMethods = prevEligible
		l.contextName = prevCtx

		thunk := &ThunkExpr{ResultType: "std.Unit", Body: innerStmts, Spawn: true, RecvCown: "&self.Cown"}
		callMethod := &MethodDecl{
			RecvType: "*" + typeName,
			RecvName: "self",
			Name:     "Call",
			Params:   nil,
			Results:  []string{"std.Unit"},
			Body:     []Stmt{&ExprStmt{Expr: thunk}},
		}
		sd.Methods = append(sd.Methods, callMethod)
	}

	return sd
}

// lowerNestedStructType lowers a StructType (defined as an uppercase BocLiteral
// inside a singleton) into a package-level StructDecl with a namespaced Go name.
// e.g. Window: { size Int } inside room → type _roomWindow struct { std.Cown; size std.Int }
func (l *lowerer) lowerNestedStructType(goName string, st *sema.StructType) *StructDecl {
	sd := &StructDecl{Name: goName}
	for _, f := range st.Fields {
		if f.IsTypeField {
			continue
		}
		if _, isBoc := f.Type.(*sema.BocType); isBoc {
			continue
		}
		sd.Fields = append(sd.Fields, &FieldSpec{Name: f.Name, Type: l.goType(f.Type)})
	}
	return sd
}

// lowerStructOuterNestedType lowers an uppercase BocLiteral defined inside a struct
// boc into a package-level Go struct that captures the outer instance by reference.
// e.g. `Bar: { describe: { name } }` inside `Foo` → `_fooBar` with `_outer *Foo`.
// Inner methods access outer fields via self._outer.fieldName. (YZC-0082)
func (l *lowerer) lowerStructOuterNestedType(goName, outerGoType string, st *sema.StructType, b *ast.BocLiteral, outerFieldNames map[string]bool) *StructDecl {
	sd := &StructDecl{Name: goName}
	// First field: back-pointer to the outer instance.
	sd.Fields = append(sd.Fields, &FieldSpec{Name: "_outer", Type: "*" + outerGoType})
	// Own fields of the inner type.
	for _, f := range st.Fields {
		if f.IsTypeField {
			continue
		}
		if _, isBoc := f.Type.(*sema.BocType); isBoc {
			continue
		}
		sd.Fields = append(sd.Fields, &FieldSpec{Name: f.Name, Type: l.goType(f.Type)})
	}

	recvType := "*" + goName
	innerFieldNames := l.collectFieldNames(b)
	innerMethodNames := l.collectMethodNames(b)
	innerMethodEligible := l.collectMethodEligibility(b, innerMethodNames)
	prevRecvMethods := l.recvMethods
	prevEligible := l.syncEligibleMethods
	prevOuterFields := l.outerFields
	// A name the inner type declares itself (field or method) shadows the outer
	// field of the same name: it must resolve to self.name, never to
	// self._outer.name, or a write would land on the outer instance. (YZC-0082)
	visibleOuter := make(map[string]bool, len(outerFieldNames))
	for n := range outerFieldNames {
		if !innerFieldNames[n] && !innerMethodNames[n] {
			visibleOuter[n] = true
		}
	}
	l.outerFields = visibleOuter
	l.recvMethods = innerMethodNames
	l.syncEligibleMethods = innerMethodEligible

	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				if inner, ok := e.Values[0].(*ast.BocLiteral); ok && !isUppercase(e.Names[0].Name) {
					bocSemType := l.analyzer.ExprType(e)
					m := l.lowerMethod(e.Names[0].Name, recvType, inner, innerFieldNames, bocSemType)
					sd.Methods = append(sd.Methods, m)
				}
			}
		case *ast.BocDecl:
			if e.Body != nil {
				m := l.lowerBocDeclAsMethod(e, recvType, innerFieldNames)
				sd.Methods = append(sd.Methods, m)
			}
		}
	}

	l.outerFields = prevOuterFields
	l.recvMethods = prevRecvMethods
	l.syncEligibleMethods = prevEligible
	return sd
}

// collectMethodEligibility returns, for each sibling method in the boc literal
// (same element shapes as collectMethodNames), whether that method's own body
// is a "leaf" — makes no boc calls of its own. See syncEligibleMethods' doc.
//
// methodNames must be the result of collectMethodNames(b) for the same boc
// literal — it is temporarily installed as l.recvMethods (with a placeholder
// l.recvName) so that isBocMethodCall correctly recognizes bare sibling/
// self-recursive calls found while walking each candidate method's body.
func (l *lowerer) collectMethodEligibility(b *ast.BocLiteral, methodNames map[string]bool) map[string]bool {
	prevRecvMethods := l.recvMethods
	prevRecvName := l.recvName
	l.recvMethods = methodNames
	l.recvName = "self"
	defer func() {
		l.recvMethods = prevRecvMethods
		l.recvName = prevRecvName
	}()

	eligible := map[string]bool{}
	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				if inner, isBoc := e.Values[0].(*ast.BocLiteral); isBoc && !isUppercase(e.Names[0].Name) {
					eligible[e.Names[0].Name] = !l.nodeHasBocCall(inner)
				}
			}
		case *ast.BocDecl:
			if e.Body != nil {
				eligible[e.Name.Name] = !l.nodeHasBocCall(e.Body)
			}
		}
	}
	return eligible
}

// nodeHasBocCall reports whether n (recursively, including nested boc-literal
// bodies such as conditional/match branches) contains any expression that
// isBocMethodCall recognizes as a boc/thunk-returning call. See
// syncEligibleMethods' doc for why this determines sync-rewrite eligibility.
func (l *lowerer) nodeHasBocCall(n ast.Node) bool {
	if n == nil {
		return false
	}
	if e, ok := n.(ast.Expr); ok && l.isBocMethodCall(e) {
		return true
	}
	switch v := n.(type) {
	case *ast.ShortDecl:
		for _, val := range v.Values {
			if l.nodeHasBocCall(val) {
				return true
			}
		}
	case *ast.TypedDecl:
		return l.nodeHasBocCall(v.Value)
	case *ast.Assignment:
		for _, val := range v.Values {
			if l.nodeHasBocCall(val) {
				return true
			}
		}
	case *ast.ReturnStmt:
		return l.nodeHasBocCall(v.Value)
	case *ast.BocDecl:
		if v.Body != nil {
			return l.nodeHasBocCall(v.Body)
		}
	case *ast.BocLiteral:
		for _, elem := range v.Elements {
			if l.nodeHasBocCall(elem) {
				return true
			}
		}
	case *ast.ConditionalExpr:
		return l.nodeHasBocCall(v.Cond) || l.nodeHasBocCall(v.TrueCase) || l.nodeHasBocCall(v.FalseCase)
	case *ast.MatchExpr:
		if l.nodeHasBocCall(v.Subject) {
			return true
		}
		for _, arm := range v.Arms {
			if l.nodeHasBocCall(arm.Condition) {
				return true
			}
			for _, bn := range arm.Body {
				if l.nodeHasBocCall(bn) {
					return true
				}
			}
		}
	case *ast.CallExpr:
		if l.nodeHasBocCall(v.Callee) {
			return true
		}
		for _, arg := range v.Args {
			if l.nodeHasBocCall(arg.Value) {
				return true
			}
		}
	case *ast.MemberExpr:
		return l.nodeHasBocCall(v.Object)
	case *ast.BinaryExpr:
		return l.nodeHasBocCall(v.Left) || l.nodeHasBocCall(v.Right)
	case *ast.UnaryExpr:
		return l.nodeHasBocCall(v.Operand)
	case *ast.IndexExpr:
		return l.nodeHasBocCall(v.Object) || l.nodeHasBocCall(v.Index)
	case *ast.InterpolatedStringExpr:
		for _, part := range v.Parts {
			if part.IsExpr && l.nodeHasBocCall(part.Expr) {
				return true
			}
		}
	case *ast.ArrayLiteral:
		for _, el := range v.Elements {
			if l.nodeHasBocCall(el) {
				return true
			}
		}
	case *ast.DictLiteral:
		for _, entry := range v.Entries {
			if l.nodeHasBocCall(entry.Key) || l.nodeHasBocCall(entry.Value) {
				return true
			}
		}
	}
	return false
}

// collectMethodNames returns the set of method names (ShortDecl+BocLiteral and BocDecl
// with body) in the boc literal. Used to resolve unqualified method calls inside
// method bodies as self.Method().
func (l *lowerer) collectMethodNames(b *ast.BocLiteral) map[string]bool {
	methods := map[string]bool{}
	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				if _, isBoc := e.Values[0].(*ast.BocLiteral); isBoc && !isUppercase(e.Names[0].Name) {
					methods[e.Names[0].Name] = true
				}
			}
		case *ast.BocDecl:
			if e.Body != nil {
				methods[e.Name.Name] = true
			}
		}
	}
	return methods
}

// collectFieldNames returns the set of field names (non-boc ShortDecls and TypedDecls
// without values) in the boc literal, for use in method body lowering.
// Fields are collected so methods can reference them as self.field.
func (l *lowerer) collectFieldNames(b *ast.BocLiteral) map[string]bool {
	fields := map[string]bool{}
	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				if _, isBoc := e.Values[0].(*ast.BocLiteral); isBoc {
					// Sub-singletons (IsSingleton) are fields; plain methods are not.
					if st, ok := l.analyzer.ExprType(e).(*sema.StructType); ok && st.IsSingleton {
						for _, n := range e.Names {
							fields[n.Name] = true
						}
					}
					continue
				}
			}
			for _, n := range e.Names {
				fields[n.Name] = true
			}
		case *ast.TypedDecl:
			fields[e.Name.Name] = true
		}
	}
	return fields
}

// ---------------------------------------------------------------------------
// Method lowering
// ---------------------------------------------------------------------------

// structFieldCowns returns "&self.fieldName.Cown" for every TypedDecl field in
// the struct boc whose type resolves to a non-interface StructType (i.e., has
// a std.Cown embedded). These are added to ThunkExpr.ExtraCowns so that method
// bodies acquire all struct-typed fields' cowns atomically via ScheduleMulti.
func (l *lowerer) structFieldCowns(b *ast.BocLiteral) []string {
	var extra []string
	for _, elem := range b.Elements {
		td, ok := elem.(*ast.TypedDecl)
		if !ok {
			continue
		}
		ste, ok := td.Type.(*ast.SimpleTypeExpr)
		if !ok {
			continue
		}
		sym := l.analyzer.LookupInFile(ste.Name)
		if sym == nil {
			continue
		}
		if st, ok := sym.Type.(*sema.StructType); ok && !st.IsInterface {
			extra = append(extra, "&self."+td.Name.Name+".Cown")
		}
	}
	return extra
}

// applyExtraCowns sets ExtraCowns on the ThunkExpr inside a method body
// returned by lowerBocBody (always [ExprStmt{ThunkExpr}]).
func applyExtraCowns(md *MethodDecl, extraCowns []string) {
	if len(extraCowns) == 0 || len(md.Body) != 1 {
		return
	}
	es, ok := md.Body[0].(*ExprStmt)
	if !ok {
		return
	}
	th, ok := es.Expr.(*ThunkExpr)
	if !ok {
		return
	}
	th.ExtraCowns = extraCowns
}

// All three Yz forms for declaring a method on a struct/singleton are equivalent.
// The AST node differs, but the IR produced by these lowerers is identical:
//
//   f: { name String; String; "${name}" }          → ShortDecl(BocLiteral) → lowerMethod
//   f #(name String, String) = { "${name}" }       → BocDecl(BodyOnly=true)  → lowerBocDeclAsMethod
//   f #(name String, String) { "${name}" }         → BocDecl(BodyOnly=false) → lowerBocDeclAsMethod
//
// If you change how one form lowers (params, receiver, return type, thunk wrapping),
// apply the same change to the others. There is no `self` or `this` in Yz — the
// receiver name used in Go output is an implementation detail of the lowerer.
func (l *lowerer) lowerMethod(name, recvType string, b *ast.BocLiteral, parentFields map[string]bool, semType sema.Type) *MethodDecl {
	// Collect params (TypedDecl-no-value or signature-only BocDecls in the body).
	// Boc-typed params are registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls (see lowerBodyOnlySingleton).
	var params []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	for _, elem := range b.Elements {
		if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
			params = append(params, &ParamSpec{Name: td.Name.Name, Type: l.goTypeFromTypeExpr(td.Type)})
		} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
			params = append(params, &ParamSpec{Name: bd.Name.Name, Type: l.goTypeFromTypeExpr(bd.Sig)})
			if l.syncParams == nil {
				l.syncParams = map[string]bool{}
			}
			l.syncParams[bd.Name.Name] = true
		} else {
			break
		}
	}

	// Infer return type from the provided sema type (set on the ShortDecl node).
	// May be BocType (simple inner boc) or StructType{IsSingleton:true} (inner boc with structure).
	resultType := "std.Unit"
	var multiReturnBt *sema.BocType
	switch st := semType.(type) {
	case *sema.BocType:
		switch len(st.Returns) {
		case 0:
			// Unit
		case 1:
			resultType = l.goType(st.Returns[0])
		default:
			// Multi-return (YZC-0090): generate a result struct.
			structName := strings.TrimPrefix(recvType, "*") + capitalize(name) + "Result"
			var fields []*FieldSpec
			for i, ret := range st.Returns {
				fields = append(fields, &FieldSpec{Name: fmt.Sprintf("_r%d", i), Type: l.goType(ret)})
			}
			l.anonDecls = append(l.anonDecls, &StructDecl{
				Name:         structName,
				Fields:       fields,
				IsResultType: true,
			})
			l.tupleResultGoType[st] = structName
			resultType = structName
			multiReturnBt = st
		}
	case *sema.StructType:
		if len(st.Returns) > 0 {
			resultType = l.goType(st.Returns[0])
		}
	}
	// Lower method body with receiver context.
	prev := l.setReceiver("self", parentFields)
	l.methodBody = b
	prevMethodName := l.currentMethodName
	l.currentMethodName = name
	body := l.lowerBocBody(b, resultType, "&self.Cown")
	l.currentMethodName = prevMethodName
	l.restoreReceiver(prev)

	if multiReturnBt != nil {
		body = l.fixMethodMultiReturnBody(body, len(multiReturnBt.Returns), l.tupleResultGoType[multiReturnBt])
	}

	return &MethodDecl{
		RecvType: recvType,
		RecvName: "self",
		Name:     goMethodNameStr(name),
		Params:   params,
		Results:  []string{thunkOrScalar(resultType)},
		Body:     body,
	}
}

// fixMethodMultiReturnBody rewrites the ThunkExpr body produced by lowerBocBody
// for a multi-return method: pops the trailing N return-value statements and
// replaces them with a single ReturnStmt wrapping a result struct literal.
func (l *lowerer) fixMethodMultiReturnBody(body []Stmt, nReturns int, structName string) []Stmt {
	if len(body) != 1 {
		return body
	}
	es, ok := body[0].(*ExprStmt)
	if !ok {
		return body
	}
	thunk, ok := es.Expr.(*ThunkExpr)
	if !ok {
		return body
	}
	inner := thunk.Body

	// Collect nReturns trailing expressions in order.
	// lowerBocBody emits the last element as ReturnStmt and preceding ones as ExprStmts.
	var retExprs []Expr
	// 1. Pop the final ReturnStmt (last element).
	if n := len(inner); n > 0 {
		if rs, ok := inner[n-1].(*ReturnStmt); ok {
			if _, isUnit := rs.Value.(*UnitLit); !isUnit && rs.Value != nil {
				retExprs = append([]Expr{rs.Value}, retExprs...)
				inner = inner[:n-1]
			} else {
				inner = inner[:n-1] // trailing ReturnStmt(unit) — strip only
			}
		}
	}
	// 2. Pop nReturns-1 more ExprStmts from the end.
	for len(retExprs) < nReturns && len(inner) > 0 {
		last := inner[len(inner)-1]
		if stmt, ok := last.(*ExprStmt); ok {
			retExprs = append([]Expr{stmt.Expr}, retExprs...)
			inner = inner[:len(inner)-1]
		} else {
			break
		}
	}
	// 3. Build the struct literal return if we collected all N values.
	if len(retExprs) == nReturns {
		var fieldInits []*FieldInit
		for i, e := range retExprs {
			fieldInits = append(fieldInits, &FieldInit{Name: fmt.Sprintf("_r%d", i), Value: e})
		}
		inner = append(inner, &ReturnStmt{Value: &StructLitExpr{TypeName: structName, Fields: fieldInits}})
		thunk.Body = inner
	}
	return body
}

// lowerBocBody lowers the contents of a boc into a single ThunkExpr statement.
// All boc method bodies become `return std.Go(func() ResultType { ... })`.
// When recvCown is non-empty the ThunkExpr carries it so codegen can emit
// std.Schedule(recvCown, ...) instead of std.Go, serializing the body through
// the singleton's cown.
//
// If any statement-position boc call exists in the body (including inside
// conditional branches), an implicit BocGroup is created. All such calls are
// registered as SpawnExprs on that group. A WaitStmt is appended before the
// final return. For recvCown bodies this triggers the split-BocGroup pattern in
// emitThunk (cown released before Wait), fixing cown-recursive deadlocks.
func (l *lowerer) lowerBocBody(b *ast.BocLiteral, resultType, recvCown string) []Stmt {
	var inner []Stmt
	// YZC-0107: hoist any non-leaf held-cown call buried inside a larger
	// expression (e.g. `countdown(3) == 0`) into its own `name : call(...)`
	// element first, so the rest of this function treats it exactly like a
	// user-written binding — which it already knows how to run safely. Must
	// run before bodyHasBocCallsInStmtPos below so the hoisted decl is
	// counted correctly. See hoistHeldCownCalls' doc for scope/limits.
	elems := l.hoistHeldCownCalls(b.Elements)

	bgVar := ""
	if l.bodyHasBocCallsInStmtPos(elems, resultType) {
		bgVar = "_bg0"
		inner = append(inner, &DeclStmt{Name: bgVar, Init: &NewGroupExpr{}})
	}

	prevBocGroupCtx := l.bocGroupCtx
	l.bocGroupCtx = bgVar
	defer func() { l.bocGroupCtx = prevBocGroupCtx }()

	// hasPendingSpawns tracks whether SpawnExprs have been registered on bgVar but
	// not yet waited on. emitPendingWait flushes a WaitStmt before any statement
	// that may consume the spawned values, so the Wait lands in the right position
	// for the split-BocGroup pattern (postWait, after Schedule.Force()).
	hasPendingSpawns := false
	didEmitWait := false
	emitPendingWait := func() {
		if hasPendingSpawns {
			inner = append(inner, &WaitStmt{GroupVar: bgVar})
			hasPendingSpawns = false
			didEmitWait = true
		}
	}

	for i, elem := range elems {
		isLast := i == len(elems)-1
		switch e := elem.(type) {
		case *ast.BocDecl:
			inner = append(inner, l.lowerBocDeclAsLocal(e)...)
		case *ast.TypedDecl:
			if e.Value == nil {
				continue // param — already collected
			}
			expr := l.lowerExpr(e.Value)
			if synced := l.trySyncExpr(e.Value); synced != nil {
				// Held-cown reentrant call: emit directly, no goroutine.
				emitPendingWait()
				inner = append(inner, &DeclStmt{Name: e.Name.Name, Init: synced})
			} else if l.isBocMethodCall(e.Value) {
				goType := l.goType(l.analyzer.ExprType(e.Value))
				isScalar := l.isScalarBocCallExpr(e.Value)
				if bgVar != "" {
					// Shared BocGroup: pre-declare var so it's accessible after Wait.
					inner = append(inner, &DeclStmt{Name: e.Name.Name, Type: goType})
					inner = append(inner, &ExprStmt{Expr: &SpawnExpr{GroupVar: bgVar, StoreVar: e.Name.Name, IsScalar: isScalar, Thunk: expr}})
					hasPendingSpawns = true
				} else {
					// No shared BocGroup: per-variable group with immediate Wait so
					// the value is ready before any subsequent statement references it.
					perBg := "_bgs_" + e.Name.Name
					inner = append(inner,
						&DeclStmt{Name: e.Name.Name, Type: goType},
						&DeclStmt{Name: perBg, Init: &NewGroupExpr{}},
						&ExprStmt{Expr: &SpawnExpr{GroupVar: perBg, StoreVar: e.Name.Name, IsScalar: isScalar, Thunk: expr}},
						&WaitStmt{GroupVar: perBg},
					)
				}
			} else {
				emitPendingWait()
				inner = append(inner, &DeclStmt{Name: e.Name.Name, Init: expr})
			}
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 && l.isBocMethodCall(e.Values[0]) {
				callExpr := l.lowerExpr(e.Values[0])
				goType := l.goType(l.analyzer.ExprType(e.Values[0]))
				isScalar := l.isScalarBocCallExpr(e.Values[0])
				storeAnyType := l.pathDepStoreType(e.Values[0], goType)
				if synced := l.trySyncExpr(e.Values[0]); synced != nil {
					emitPendingWait()
					inner = append(inner, &DeclStmt{Name: e.Names[0].Name, Init: synced})
				} else if bgVar != "" {
					// Pre-declare var so it's accessible after Wait.
					inner = append(inner, &DeclStmt{Name: e.Names[0].Name, Type: goType})
					inner = append(inner, &ExprStmt{Expr: &SpawnExpr{
						GroupVar:     bgVar,
						StoreVar:     e.Names[0].Name,
						StoreAnyType: storeAnyType,
						IsScalar:     isScalar,
						Thunk:        callExpr,
					}})
					hasPendingSpawns = true
				} else {
					// No shared BocGroup: per-variable group with immediate Wait.
					perBg := "_bgs_" + e.Names[0].Name
					inner = append(inner,
						&DeclStmt{Name: e.Names[0].Name, Type: goType},
						&DeclStmt{Name: perBg, Init: &NewGroupExpr{}},
						&ExprStmt{Expr: &SpawnExpr{GroupVar: perBg, StoreVar: e.Names[0].Name, StoreAnyType: storeAnyType, IsScalar: isScalar, Thunk: callExpr}},
						&WaitStmt{GroupVar: perBg},
					)
				}
			} else if isLast && len(e.Names) == 1 && len(e.Values) == 1 {
				// Last short decl in body — could be an expression-result.
				emitPendingWait()
				inner = append(inner, l.lowerBodyShortDecl(e, true, resultType)...)
			} else {
				emitPendingWait()
				inner = append(inner, l.lowerBodyShortDecl(e, false, resultType)...)
			}
		case *ast.Assignment:
			emitPendingWait()
			inner = append(inner, l.lowerAssignment(e))
		case *ast.ReturnStmt:
			emitPendingWait()
			var val Expr
			if e.Value != nil {
				val = l.lowerExpr(e.Value)
			}
			inner = append(inner, &ReturnStmt{Value: val})
		case ast.Expr:
			// YZC-0105: a `?:` used as a boc's final return value must be
			// lowered as an expression (IIFE via lowerConditionalExpr), not
			// unconditionally intercepted here as a statement-position IfStmt
			// that discards its computed value and falls through to an
			// unconditional `return Unit`. But a Unit-returning tail
			// conditional (e.g. a `while`-shaped recursive boc's final
			// `cond() ? { body(); self(...) }, {}`) must keep going through
			// the plain IfStmt path even when it IS the last element — routing
			// it through the value-returning IIFE path instead breaks the
			// BocGroup/spawn scheduling a recursive self-call inside it needs.
			// isConditional is checked without calling tryLowerConditional so
			// it (which lowers sub-expressions and so may have side effects)
			// is invoked at most once, whichever branch below needs it.
			isConditional := false
			switch c := e.(type) {
			case *ast.ConditionalExpr:
				isConditional = true
			case *ast.BinaryExpr:
				isConditional = c.Op == "?"
			}
			if isConditional && (!isLast || resultType == "std.Unit") {
				is, _ := l.tryLowerConditional(e)
				emitPendingWait()
				inner = append(inner, is)
			} else if !isLast {
				if ms, ok := l.tryLowerMatch(e); ok {
					emitPendingWait()
					inner = append(inner, ms)
				} else if synced := l.trySyncExpr(e); synced != nil {
					emitPendingWait()
					inner = append(inner, &ExprStmt{Expr: synced})
				} else if l.isBocMethodCall(e) && bgVar != "" {
					callExpr := l.lowerExpr(e)
					inner = append(inner, &ExprStmt{Expr: &SpawnExpr{
						GroupVar: bgVar,
						Thunk:    callExpr,
						IsScalar: l.isScalarBocCallExpr(e),
					}})
					hasPendingSpawns = true
				} else {
					emitPendingWait()
					inner = append(inner, &ExprStmt{Expr: l.lowerExprForced(e)})
				}
			} else {
				// Last element: if a BocGroup is active and the call is on a cown-bearing
				// struct instance, spawn it asynchronously so it goes through
				// ScheduleAsSuccessor in codegen.
				//
				// For non-Unit return types the spawned call IS the return value.
				// In that case give it a StoreVar so the split-BocGroup pattern can
				// pre-declare it in the outer scope and return it after Wait.
				if bgVar != "" && l.isStructInstanceMethodCall(e) {
					callExpr := l.lowerExpr(e)
					isScalar := l.isScalarBocCallExpr(e)
					sp := &SpawnExpr{
						GroupVar: bgVar,
						Thunk:    callExpr,
						IsScalar: isScalar,
					}
					if resultType != "std.Unit" && isScalar {
						// Capture the return value in a named variable so it can be
						// returned after BocGroup.Wait().
						retVar := "_bocret"
						sp.StoreVar = retVar
						// Pre-declare retVar in the outer (pre-Schedule) scope so the
						// split-BocGroup pattern can assign inside Schedule and return after.
						inner = append([]Stmt{&DeclStmt{Name: retVar, Type: resultType}}, inner...)
						inner = append(inner, &ExprStmt{Expr: sp})
						inner = append(inner, &WaitStmt{GroupVar: bgVar})
						inner = append(inner, &ReturnStmt{Value: &Ident{Name: retVar}})
						// Mark as done so emitPendingWait() and the trailing Wait/Return
						// guards don't append duplicate statements.
						hasPendingSpawns = false
						didEmitWait = true
					} else {
						inner = append(inner, &ExprStmt{Expr: sp})
						hasPendingSpawns = true
					}
				} else {
					emitPendingWait()
					inner = append(inner, &ReturnStmt{Value: l.lowerExprForced(e)})
				}
			}
		default:
			// Other statements — skip for now.
		}
	}

	emitPendingWait() // flush remaining pending spawns (body ends with boc calls)

	// Append end-of-loop Wait for branch spawns (inside conditionals/matches).
	// Skip when emitPendingWait already fired: direct spawns were already flushed
	// at the right position and an extra Wait here would produce dead code.
	// Also skip when the body already ended in a ReturnStmt (a value-returning
	// last conditional/expression, YZC-0106): a Wait after a return is dead code
	// and, worse, shifts codegen into the split-BocGroup pattern with its
	// hardcoded func() std.Unit Schedule closure.
	if bgVar != "" && !didEmitWait && (len(inner) == 0 || !isReturnStmt(inner[len(inner)-1])) {
		inner = append(inner, &WaitStmt{GroupVar: bgVar})
	}

	// Ensure there's always a return.
	if len(inner) == 0 || !isReturnStmt(inner[len(inner)-1]) {
		inner = append(inner, &ReturnStmt{Value: &UnitLit{}})
	}

	thunk := &ThunkExpr{
		ResultType: resultType,
		Body:       inner,
		Spawn:      true,
		RecvCown:   recvCown,
	}
	return []Stmt{&ExprStmt{Expr: thunk}}
}

func isReturnStmt(s Stmt) bool {
	_, ok := s.(*ReturnStmt)
	return ok
}

func (l *lowerer) lowerBodyShortDecl(d *ast.ShortDecl, isLast bool, resultType string) []Stmt {
	if len(d.Names) == 1 && len(d.Values) == 1 {
		name := d.Names[0]
		val := d.Values[0]
		expr := l.lowerExpr(val)
		if l.isBocMethodCall(val) {
			goType := l.goTypeForVar(l.analyzer.ExprType(val))
			if goType == "" {
				goType = "any"
			}
			return []Stmt{&DeclStmt{Name: name.Name, Type: goType}}
		}
		typ := l.goTypeForVar(l.analyzer.ExprType(val))
		if isLast {
			// Last expr in body: declare AND return if it's an expression.
			// But if it's a boc, make it a method.
			if _, isBoc := val.(*ast.BocLiteral); !isBoc {
				return []Stmt{&DeclStmt{Name: name.Name, Type: typ, Init: expr}}
			}
		}
		return []Stmt{&DeclStmt{Name: name.Name, Type: typ, Init: expr}}
	}
	// Multi-name: just declare each.
	// (simplified — multi-assign in method body not fully supported yet)
	if len(d.Names) > 0 && len(d.Values) > 0 {
		return []Stmt{&DeclStmt{
			Name: d.Names[0].Name,
			Init: l.lowerExpr(d.Values[0]),
		}}
	}
	return []Stmt{&ExprStmt{Expr: &UnitLit{}}}
}

func (l *lowerer) lowerAssignment(asgn *ast.Assignment) Stmt {
	// Dict index assignment: d["key"] = value → d = d.Set("key", value)
	if asgn.Target != nil {
		if idx, ok := asgn.Target.(*ast.IndexExpr); ok {
			if _, ok := l.analyzer.ExprType(idx.Object).(*sema.DictType); ok {
				obj := l.lowerExpr(idx.Object)
				key := l.lowerExpr(idx.Index)
				val := l.lowerExpr(asgn.Values[0])
				return &AssignStmt{
					Target: l.lowerExpr(idx.Object),
					Value:  &MethodCall{Recv: obj, Method: "Set", Args: []Expr{key, val}},
				}
			}
		}
	}
	// Cross-cown write: target is a field on a top-level singleton other than self.
	// Wrap in std.Schedule(&CapName.Cown, ...).Force() to serialize the write.
	if asgn.Target != nil {
		if mem, ok := asgn.Target.(*ast.MemberExpr); ok {
			if id, ok := mem.Object.(*ast.Ident); ok {
				if sym := l.analyzer.LookupInFile(id.Name); sym != nil && l.isSingletonSym(sym) {
					return l.lowerCrossCownWrite(id.Name, mem.Member.Name, asgn.Values)
				}
			}
		}
	}
	var target Expr
	if asgn.Target != nil {
		target = l.lowerExpr(asgn.Target)
	} else if len(asgn.Names) > 0 {
		target = l.lowerIdentRef(asgn.Names[0])
	}
	var val Expr
	if len(asgn.Values) > 0 {
		val = l.lowerExpr(asgn.Values[0])
	}
	return &AssignStmt{Target: target, Value: val}
}

// isSingletonSym reports whether sym is a top-level singleton boc.
func (l *lowerer) isSingletonSym(sym *sema.Symbol) bool {
	if _, isBoc := sym.Type.(*sema.BocType); isBoc {
		return true
	}
	if st, isStruct := sym.Type.(*sema.StructType); isStruct && st.IsSingleton {
		return true
	}
	return false
}

// lowerCrossCownWrite generates a Schedule-wrapped field write:
// std.Schedule(&CapName.Cown, func() std.Unit { CapName.field = val; return std.TheUnit }).Force()
func (l *lowerer) lowerCrossCownWrite(singletonYzName, fieldName string, values []ast.Expr) Stmt {
	goName := capitalize(singletonYzName)
	var val Expr
	if len(values) > 0 {
		val = l.lowerExpr(values[0])
	} else {
		val = &UnitLit{}
	}
	body := []Stmt{
		&AssignStmt{
			Target: &FieldAccess{Object: &Ident{Name: goName}, Field: fieldName},
			Value:  val,
		},
		&ReturnStmt{Value: &UnitLit{}},
	}
	thunk := &ThunkExpr{
		ResultType: "std.Unit",
		Body:       body,
		Spawn:      true,
		RecvCown:   "&" + goName + ".Cown",
	}
	return &ExprStmt{Expr: &ForceExpr{Thunk: thunk}}
}

// ---------------------------------------------------------------------------
// Struct type boc (uppercase)
// ---------------------------------------------------------------------------

func (l *lowerer) lowerStructBoc(name string, b *ast.BocLiteral) Decl {
	// Detect variant (sum) type: body consists entirely of VariantDef elements.
	if l.isVariantBoc(b) {
		return l.lowerVariantBoc(name, b)
	}

	// YZC-0067: struct-body interfaces (only abstract type fields + BocType methods)
	// emit as Go interface declarations.
	if sym := l.analyzer.LookupInFile(name); sym != nil {
		if st, ok := sym.Type.(*sema.StructType); ok && st.IsInterface {
			// YZC-0074: emit bound interfaces for constrained associated type fields
			// before the interface that references them.
			for _, f := range st.Fields {
				if f.IsTypeField && f.Bound != nil {
					if bst, ok := f.Bound.(*sema.StructType); ok && strings.HasPrefix(bst.Name, "_") {
						l.emitSyntheticInterface(bst.Name)
					}
				}
			}
			return l.buildInterfaceDecl(name, st)
		}
	}

	sd := &StructDecl{Name: name}

	// Build a map of IsTypeField entries from the sema StructType so we can
	// skip them when emitting runtime fields below (Step 6/7, YZC-0066).
	typeFieldNames := make(map[string]bool)
	if sym := l.analyzer.LookupInFile(name); sym != nil {
		if st, ok := sym.Type.(*sema.StructType); ok {
			for _, f := range st.Fields {
				if f.IsTypeField {
					typeFieldNames[f.Name] = true
				}
			}
		}
	}

	// Pre-scan for generic type params (explicit and implicit via Step 5) so we
	// can build the correct receiver type before processing method bodies.
	// Use the sema TypeParams list (populated by analyzeStructBoc incl. Step 5)
	// rather than re-scanning AST GENERIC_IDENTs, which misses implicit params.
	if sym := l.analyzer.LookupInFile(name); sym != nil {
		if st, ok := sym.Type.(*sema.StructType); ok {
			sd.TypeParams = append(sd.TypeParams, st.TypeParams...)
		}
	}
	// Fallback: if no sema type found (shouldn't happen), scan AST directly.
	if len(sd.TypeParams) == 0 {
		for _, elem := range b.Elements {
			if id, ok := elem.(*ast.Ident); ok && id.TokType == token.GENERIC_IDENT {
				sd.TypeParams = append(sd.TypeParams, id.Name)
			}
		}
	}

	// Receiver type: "*Name" for plain structs, "*Name[T, V, ...]" for generics.
	recvType := "*" + name
	if len(sd.TypeParams) > 0 {
		recvType = "*" + name + "[" + strings.Join(sd.TypeParams, ", ") + "]"
	}

	// Populate Go interface constraints from sema TypeConstraints (inferred) and
	// ExplicitConstraints (declared in source). Explicit constraints take priority:
	// when a type param has explicit constraints, inferred method sigs are skipped.
	if len(sd.TypeParams) > 0 {
		if sym := l.analyzer.LookupInFile(name); sym != nil {
			if st, ok := sym.Type.(*sema.StructType); ok {
				for _, tp := range sd.TypeParams {
					if explicit, hasExplicit := st.ExplicitConstraints[tp]; hasExplicit && len(explicit) > 0 {
						if sd.ExplicitConstraints == nil {
							sd.ExplicitConstraints = make(map[string][]string)
						}
						sd.ExplicitConstraints[tp] = explicit
						// Inline constraints (synthetic names starting with "_") need a
						// Go interface declaration emitted before this struct.
						for _, cName := range explicit {
							if strings.HasPrefix(cName, "_") {
								l.emitSyntheticInterface(cName)
							}
						}
					} else if constraints, has := st.TypeConstraints[tp]; has {
						sigs := constraintGoSigs(constraints, tp)
						if len(sigs) > 0 {
							if sd.TypeConstraints == nil {
								sd.TypeConstraints = make(map[string][]string)
							}
							sd.TypeConstraints[tp] = sigs
						}
						// For user-defined method constraints, find the matching named
						// interface in the file scope and add it as an explicit constraint
						// (YZC-0071: implicit constraint synthesis from method-param usage).
						for _, c := range constraints {
							if _, isBuiltin := builtinConstraintSig[c.MethodName]; isBuiltin {
								continue
							}
							ifaceName := l.analyzer.FindInterfaceWithMethod(c.MethodName)
							if ifaceName == "" {
								continue
							}
							// Update sema ExplicitConstraints so isBocMethodCall sees
							// the constraint when lowering this struct's methods.
							if st.ExplicitConstraints == nil {
								st.ExplicitConstraints = make(map[string][]string)
							}
							inSema := false
							for _, n := range st.ExplicitConstraints[tp] {
								if n == ifaceName {
									inSema = true
									break
								}
							}
							if !inSema {
								st.ExplicitConstraints[tp] = append(st.ExplicitConstraints[tp], ifaceName)
							}
							// Also add to IR ExplicitConstraints for codegen emission.
							if sd.ExplicitConstraints == nil {
								sd.ExplicitConstraints = make(map[string][]string)
							}
							inIR := false
							for _, n := range sd.ExplicitConstraints[tp] {
								if n == ifaceName {
									inIR = true
									break
								}
							}
							if !inIR {
								sd.ExplicitConstraints[tp] = append(sd.ExplicitConstraints[tp], ifaceName)
							}
						}
					}
				}
			}
		}
	}

	fieldNames := l.collectFieldNames(b)
	// Pre-scan method names so struct methods can call themselves (and each other) recursively.
	methodNames := l.collectMethodNames(b)
	methodEligible := l.collectMethodEligibility(b, methodNames)
	prevRecvMethods := l.recvMethods
	prevEligible := l.syncEligibleMethods

	// Pre-compute extra cowns from struct-typed fields so every method acquires
	// all field cowns atomically via ScheduleMulti.
	extraCowns := l.structFieldCowns(b)

	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.TypedDecl:
			typ := l.goTypeFromTypeExpr(e.Type)
			var init Expr
			if e.Value != nil {
				init = l.lowerExpr(e.Value)
			}
			sd.Fields = append(sd.Fields, &FieldSpec{Name: e.Name.Name, Type: typ, Init: init})
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				inner, isInnerBoc := e.Values[0].(*ast.BocLiteral)
				if isInnerBoc && !isUppercase(e.Names[0].Name) {
					bocSemType := l.analyzer.ExprType(e)
					l.recvMethods = methodNames
					l.syncEligibleMethods = methodEligible
					m := l.lowerMethod(e.Names[0].Name, recvType, inner, fieldNames, bocSemType)
					l.recvMethods = prevRecvMethods
					l.syncEligibleMethods = prevEligible
					applyExtraCowns(m, extraCowns)
					sd.Methods = append(sd.Methods, m)
					continue
				}
				// Struct-outer nested type: uppercase BocLiteral inside a struct boc (YZC-0082).
				// e.g. `Bar: { describe: { name } }` inside `Foo` → _fooBar struct capturing *Foo.
				if isInnerBoc && isUppercase(e.Names[0].Name) {
					fieldName := e.Names[0].Name
					goTypeName := "_" + strings.ToLower(name[:1]) + name[1:] + fieldName
					if st, ok := l.analyzer.ExprType(e).(*sema.StructType); ok {
						nested := l.lowerStructOuterNestedType(goTypeName, name, st, inner, fieldNames)
						l.anonDecls = append(l.anonDecls, nested)
						l.nestedTypeGoName[st] = goTypeName
					}
					continue
				}
			}
			for i, n := range e.Names {
				if typeFieldNames[n.Name] {
					continue // compile-time type alias; no runtime slot
				}
				var initExpr Expr
				if i < len(e.Values) {
					initExpr = l.lowerExpr(e.Values[i])
				}
				typ := l.goType(l.analyzer.ExprType(l.valueAt(e.Values, i)))
				sd.Fields = append(sd.Fields, &FieldSpec{Name: n.Name, Type: typ, Init: initExpr})
			}
		case *ast.Ident:
			// TypeParams already pre-populated above; nothing else to do here.

		case *ast.BocDecl:
			if e.Body != nil {
				l.recvMethods = methodNames
				l.syncEligibleMethods = methodEligible
				m := l.lowerBocDeclAsMethod(e, recvType, fieldNames)
				l.recvMethods = prevRecvMethods
				l.syncEligibleMethods = prevEligible
				applyExtraCowns(m, extraCowns)
				sd.Methods = append(sd.Methods, m)
			}
		}
	}

	// YZC-0098: generate synchronous accessor methods for data fields so that
	// struct types can satisfy bound interfaces that expose those fields as methods.
	existingMethods := make(map[string]bool)
	for _, m := range sd.Methods {
		existingMethods[m.Name] = true
	}
	for _, f := range sd.Fields {
		accName := capitalize(f.Name)
		if accName == "String" || existingMethods[accName] {
			continue
		}
		sd.Methods = append(sd.Methods, &MethodDecl{
			RecvType: recvType,
			RecvName: "self",
			Name:     accName,
			Results:  []string{f.Type},
			Body: []Stmt{
				&ReturnStmt{Value: &FieldAccess{Object: &Ident{Name: "self"}, Field: f.Name}},
			},
		})
	}

	return sd
}

// ---------------------------------------------------------------------------
// Variant (sum) type boc
// ---------------------------------------------------------------------------

// isVariantBoc returns true when all non-empty elements in a boc body are
// VariantDefs or generic type param idents — indicating a sum type declaration.
func (l *lowerer) isVariantBoc(b *ast.BocLiteral) bool {
	hasVariant := false
	for _, elem := range b.Elements {
		if _, ok := elem.(*ast.VariantDef); ok {
			hasVariant = true
		} else if id, ok := elem.(*ast.Ident); ok && id.TokType == token.GENERIC_IDENT {
			// Bare generic type parameter (e.g., V in Option: { V; Some(value V); None() })
			continue
		} else if _, ok := elem.(*ast.TypeParamDecl); ok {
			// Constrained type parameter (e.g., V Talker in Result: { V Talker; Ok(V); Err(String) })
			continue
		} else {
			return false // mixed with non-variant content
		}
	}
	return hasVariant
}

// lowerVariantBoc lowers `Pet: { Cat(name String), Dog(name String) }` into a
// StructDecl with IsVariant=true, a merged flat field list, and one
// IRVariantCase per constructor.
func (l *lowerer) lowerVariantBoc(name string, b *ast.BocLiteral) *StructDecl {
	sd := &StructDecl{Name: name, IsVariant: true}
	fieldSet := map[string]bool{}

	for _, elem := range b.Elements {
		// Collect generic type params — bare (e.g., V) or constrained (e.g., V Talker).
		if id, ok := elem.(*ast.Ident); ok && id.TokType == token.GENERIC_IDENT {
			sd.TypeParams = append(sd.TypeParams, id.Name)
			continue
		}
		if tpd, ok := elem.(*ast.TypeParamDecl); ok {
			sd.TypeParams = append(sd.TypeParams, tpd.Name.Name)
			// Propagate named explicit constraints from AST.
			for _, c := range tpd.Constraints {
				if ste, ok2 := c.(*ast.SimpleTypeExpr); ok2 {
					if sd.ExplicitConstraints == nil {
						sd.ExplicitConstraints = make(map[string][]string)
					}
					sd.ExplicitConstraints[tpd.Name.Name] = append(sd.ExplicitConstraints[tpd.Name.Name], ste.Name)
				}
			}
			// Propagate inline anonymous constraints from sema ExplicitConstraints.
			if tpd.InlineConstraint != nil {
				if vSym := l.analyzer.LookupInFile(name); vSym != nil {
					if vSt, ok2 := vSym.Type.(*sema.StructType); ok2 {
						for _, cName := range vSt.ExplicitConstraints[tpd.Name.Name] {
							if strings.HasPrefix(cName, "_") {
								l.emitSyntheticInterface(cName)
								if sd.ExplicitConstraints == nil {
									sd.ExplicitConstraints = make(map[string][]string)
								}
								sd.ExplicitConstraints[tpd.Name.Name] = append(sd.ExplicitConstraints[tpd.Name.Name], cName)
							}
						}
					}
				}
			}
			continue
		}
		vd, ok := elem.(*ast.VariantDef)
		if !ok {
			continue
		}
		vc := &IRVariantCase{Name: vd.Name}
		for _, p := range vd.Params {
			if p.Label == "" || p.Type == nil {
				continue
			}
			typ := l.goTypeFromTypeExpr(p.Type)
			vc.Fields = append(vc.Fields, &FieldSpec{Name: p.Label, Type: typ})
			if !fieldSet[p.Label] {
				fieldSet[p.Label] = true
				sd.Fields = append(sd.Fields, &FieldSpec{Name: p.Label, Type: typ})
			}
		}
		sd.Variants = append(sd.Variants, vc)
	}
	return sd
}


func (l *lowerer) lowerMainStmt(node ast.Node) []Stmt {
	switch e := node.(type) {
	case *ast.BocDecl:
		// Local boc variable: `foo #(String) { "hello" }` or `foo #(String) = { "hello" }`.
		// Lift to a package-level struct with a Call() method.
		if e.Body != nil && !isUppercase(e.Name.Name) {
			return l.lowerLocalBocDecl(e)
		}
		return l.lowerBocDeclAsLocal(e)
	case *ast.TypedDecl:
		if e.Value == nil {
			return nil // parameter-style declaration without init — skip
		}
		expr := l.lowerExpr(e.Value)
		if l.isBocMethodCall(e.Value) {
			goType := l.goType(l.analyzer.ExprType(e.Value))
			bgVar := "_bgs_" + e.Name.Name
			isScalar := l.isScalarBocCallExpr(e.Value)
			return []Stmt{
				&DeclStmt{Name: e.Name.Name, Type: goType},
				&DeclStmt{Name: bgVar, Init: &NewGroupExpr{}},
				&ExprStmt{Expr: &SpawnExpr{GroupVar: bgVar, StoreVar: e.Name.Name, IsScalar: isScalar, Thunk: expr}},
				&WaitStmt{GroupVar: bgVar},
			}
		}
		typ := l.goTypeFromTypeExpr(e.Type)
		return []Stmt{&DeclStmt{Name: e.Name.Name, Type: typ, Init: expr}}
	case *ast.ShortDecl:
		// Check for local body-form boc: `f: { n Int; body }` — lift to struct.
		if len(e.Names) == 1 && len(e.Values) == 1 {
			if bocLit, ok := e.Values[0].(*ast.BocLiteral); ok && !isUppercase(e.Names[0].Name) {
				return l.lowerLocalBodyBoc(e.Names[0].Name, bocLit, e)
			}
		}
		// Multi-name with single multi-return call: `x, y : swap(...)` (YZC-0012).
		if len(e.Names) > 1 && len(e.Values) == 1 {
			if tt, ok := l.analyzer.ExprType(e.Values[0]).(*sema.TupleType); ok && len(tt.Types) > 1 {
				callExpr := l.lowerExpr(e.Values[0])
				mrtVar := "_mrt_" + e.Names[0].Name
				var stmts []Stmt
				stmts = append(stmts, &DeclStmt{Name: mrtVar, Init: &ForceExpr{Thunk: callExpr}})
				for i, n := range e.Names {
					fieldName := fmt.Sprintf("_r%d", i)
					stmts = append(stmts, &DeclStmt{Name: n.Name, Init: &FieldAccess{Object: &Ident{Name: mrtVar}, Field: fieldName}})
				}
				return stmts
			}
		}
		var stmts []Stmt
		for i, n := range e.Names {
			var initExpr Expr
			if i < len(e.Values) {
				initExpr = l.lowerExpr(e.Values[i])
			}
			typ := ""
			if i < len(e.Values) {
				val := e.Values[i]
				if l.isBocMethodCall(val) {
					goType := l.goType(l.analyzer.ExprType(val))
					bgVar := "_bgs_" + n.Name
					isScalar := l.isScalarBocCallExpr(val)
					stmts = append(stmts,
						&DeclStmt{Name: n.Name, Type: goType},
						&DeclStmt{Name: bgVar, Init: &NewGroupExpr{}},
						&ExprStmt{Expr: &SpawnExpr{GroupVar: bgVar, StoreVar: n.Name, IsScalar: isScalar, Thunk: initExpr}},
						&WaitStmt{GroupVar: bgVar},
					)
					continue
				} else {
					typ = l.goTypeForVar(l.analyzer.ExprType(val))
				}
			}
			stmts = append(stmts, &DeclStmt{Name: n.Name, Type: typ, Init: initExpr})
		}
		return stmts
	case *ast.Assignment:
		// Multi-name with single multi-return call: `x, y = swap(...)` (YZC-0012).
		if asgn := e; asgn.Target == nil && len(asgn.Names) > 1 && len(asgn.Values) == 1 {
			if tt, ok := l.analyzer.ExprType(asgn.Values[0]).(*sema.TupleType); ok && len(tt.Types) > 1 {
				callExpr := l.lowerExpr(asgn.Values[0])
				mrtVar := "_mrt_" + asgn.Names[0].Name
				var stmts []Stmt
				stmts = append(stmts, &DeclStmt{Name: mrtVar, Init: &ForceExpr{Thunk: callExpr}})
				for i, n := range asgn.Names {
					fieldName := fmt.Sprintf("_r%d", i)
					stmts = append(stmts, &AssignStmt{
						Target: l.lowerIdentRef(n),
						Value:  &FieldAccess{Object: &Ident{Name: mrtVar}, Field: fieldName},
					})
				}
				return stmts
			}
		}
		return []Stmt{l.lowerAssignment(e)}
	case *ast.ReturnStmt:
		var val Expr
		if e.Value != nil {
			val = l.lowerExpr(e.Value)
		}
		return []Stmt{&ReturnStmt{Value: val}}
	case ast.Expr:
		if is, ok := l.tryLowerConditional(e); ok {
			return []Stmt{is}
		}
		if ms, ok := l.tryLowerMatch(e); ok {
			return []Stmt{ms}
		}
		return []Stmt{&ExprStmt{Expr: l.lowerExpr(e)}}
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// BocDecl
// ---------------------------------------------------------------------------

// lowerBocDeclAsMethod lowers a BocDecl that appears inside a singleton
// or struct boc body as a receiver method. Params come from the signature;
// the body is lowered with receiver context so field names resolve to self.xxx.
func (l *lowerer) lowerBocDeclAsMethod(bws *ast.BocDecl, recvType string, parentFields map[string]bool) *MethodDecl {
	bocSemType := l.analyzer.ExprType(bws)
	bt, _ := bocSemType.(*sema.BocType)

	// Set recvStructType so path-dependent return types (sg.Node) can be resolved.
	prevRecvST := l.recvStructType
	structName := strings.TrimPrefix(recvType, "*")
	// Strip generic suffix e.g. "Foo[T]" → "Foo"
	if idx := strings.Index(structName, "["); idx >= 0 {
		structName = structName[:idx]
	}
	if sym := l.analyzer.LookupInFile(structName); sym != nil {
		if st, ok := sym.Type.(*sema.StructType); ok {
			l.recvStructType = st
		}
	}
	defer func() { l.recvStructType = prevRecvST }()

	// Use AST sig for return type to preserve generic TypeArgs.
	// Methods are always in shorthand form (BodyOnly=false).
	resultType := l.getResultTypeFromSig(bws.Sig, bt, false)

	// Build params using sema for ordering/filtering, AST types for generic TypeArgs.
	params := l.sigParams(bws.Sig, bt)

	// Register any boc-typed params as syncParams so calls to them are direct (not std.Go).
	prevSyncParams := l.syncParams
	if bws.Sig != nil {
		for _, p := range bws.Sig.Params {
			if _, isBocType := p.Type.(*ast.BocTypeExpr); isBocType && p.Label != "" {
				if l.syncParams == nil {
					l.syncParams = map[string]bool{}
				}
				l.syncParams[p.Label] = true
			}
		}
	}

	prev := l.setReceiver("self", parentFields)
	l.methodBody = bws.Body
	prevMethodName := l.currentMethodName
	l.currentMethodName = bws.Name.Name
	body := l.lowerBocBody(bws.Body, resultType, "&self.Cown")
	l.currentMethodName = prevMethodName
	l.restoreReceiver(prev)
	l.syncParams = prevSyncParams

	return &MethodDecl{
		RecvType: recvType,
		RecvName: "self",
		Name:     goMethodName(bws.Name),
		Params:   params,
		Results:  []string{thunkOrScalar(resultType)},
		Body:     body,
	}
}

func (l *lowerer) lowerBocDecl(bws *ast.BocDecl) Decl {
	if bws.Body == nil {
		return nil
	}
	bocSemType := l.analyzer.ExprType(bws)
	bt, _ := bocSemType.(*sema.BocType)
	resultType := l.getResultTypeFromSig(bws.Sig, bt, bws.BodyOnly)
	typeParams := collectSigTypeParams(bws.Sig)

	// Build input params from sig or body leading TypedDecls.
	var params []*ParamSpec
	if bws.BodyOnly && bws.Body != nil {
		for _, elem := range bws.Body.Elements {
			td, ok := elem.(*ast.TypedDecl)
			if !ok || td.Value != nil {
				break
			}
			params = append(params, &ParamSpec{
				Name: td.Name.Name,
				Type: l.goTypeFromTypeExpr(td.Type),
			})
		}
	} else {
		params = l.sigParams(bws.Sig, bt)
	}

	// Generic BocDecl: Go methods can't have free type params not on the receiver.
	// Keep as FuncDecl until generic singletons are supported.
	if len(typeParams) > 0 {
		// Register BocType params as syncParams so fn(item) is called directly, not wrapped in std.Go.
		prevSyncParams := l.syncParams
		if bws.Sig != nil {
			for _, p := range bws.Sig.Params {
				if _, isBocType := p.Type.(*ast.BocTypeExpr); isBocType && p.Label != "" {
					if l.syncParams == nil {
						l.syncParams = map[string]bool{}
					}
					l.syncParams[p.Label] = true
				}
			}
		}
		prev := l.setReceiver("", nil)
		bocBodyStmts := l.lowerBocBody(bws.Body, resultType, "")
		l.restoreReceiver(prev)
		l.syncParams = prevSyncParams
		var funcBody []Stmt
		if len(bocBodyStmts) == 1 {
			if es, ok := bocBodyStmts[0].(*ExprStmt); ok {
				funcBody = []Stmt{&ReturnStmt{Value: es.Expr}}
			}
		}
		if funcBody == nil {
			funcBody = bocBodyStmts
		}
		return &FuncDecl{
			Name:       bws.Name.Name,
			TypeParams: typeParams,
			Params:     params,
			Results:    []string{thunkOrScalar(resultType)},
			Body:       funcBody,
		}
	}

	return l.lowerBocDeclAsSingleton(bws.Name.Name, bws.Sig, bws.Body, params, resultType)
}

// lowerBocDeclAsSingleton lowers a non-generic BocDecl into a singleton
// struct + package-level var + Call(params...) method. The Call() body uses
// std.Go (not std.Schedule) to avoid re-entrancy deadlocks for recursive singletons.
func (l *lowerer) lowerBocDeclAsSingleton(name string, sig *ast.BocTypeExpr, body *ast.BocLiteral, params []*ParamSpec, resultType string) *SingletonDecl {
	// Struct fields from params (no Init — set inside Call() at invocation time).
	var fields []*FieldSpec
	for _, p := range params {
		fields = append(fields, &FieldSpec{Name: p.Name, Type: p.Type})
	}

	// Receiver fields map: param names resolve to self.param inside the body.
	paramNames := map[string]bool{}
	for _, p := range params {
		paramNames[p.Name] = true
	}

	// Register BocType params as syncParams (direct calls, not std.Go-wrapped).
	prevSyncParams := l.syncParams
	if sig != nil {
		for _, p := range sig.Params {
			if _, isBocType := p.Type.(*ast.BocTypeExpr); isBocType && p.Label != "" {
				if l.syncParams == nil {
					l.syncParams = map[string]bool{}
				}
				l.syncParams[p.Label] = true
			}
		}
	}

	// Detect singleton boc params: they require ScheduleMulti for atomic acquisition.
	// Each such param contributes its cown (&paramName.Cown) to the cowns list.
	var extraCowns []string
	if sig != nil {
		for _, sp := range sig.Params {
			if sp.Label == "" || sp.Type == nil {
				continue
			}
			if ste, ok := sp.Type.(*ast.SimpleTypeExpr); ok {
				sym := l.analyzer.LookupInFile(ste.Name)
				if sym != nil {
					if st, ok2 := sym.Type.(*sema.StructType); ok2 && !st.IsInterface && !st.IsVariant {
						extraCowns = append(extraCowns, "&"+sp.Label+".Cown")
					}
				}
			}
		}
	}

	// Lower body with receiver context so param references → self.param.
	// Use &self.Cown so each BocDecl call is serialized through its own cown;
	// recursive self-calls go to the tail queue (IsRecursive flag, YZC-0036).
	// When cown-typed params are present, ScheduleMulti is used instead.
	//
	// Set closureHeldCowns so that method calls on held cown params inside the body
	// are lowered as reentrant (sync) calls — not GoWait goroutines that run after
	// the cowns are released. Without this, T2 can acquire the cowns before T1's
	// inner balance-updates complete.
	prevHeld := l.closureHeldCowns
	if len(extraCowns) > 0 {
		held := map[string]bool{}
		for _, c := range extraCowns {
			held[c] = true
		}
		l.closureHeldCowns = held
	}
	prevSelfBocDecl := l.selfBocDeclName
	l.selfBocDeclName = name
	prev := l.setReceiver("self", paramNames)
	bocBodyStmts := l.lowerBocBody(body, resultType, "&self.Cown")
	l.restoreReceiver(prev)
	l.selfBocDeclName = prevSelfBocDecl
	l.closureHeldCowns = prevHeld
	l.syncParams = prevSyncParams

	// Unwrap [ExprStmt{ThunkExpr}] and prepend self.param = param assignments.
	var callBody []Stmt
	if len(bocBodyStmts) == 1 {
		if es, ok := bocBodyStmts[0].(*ExprStmt); ok {
			if th, ok := es.Expr.(*ThunkExpr); ok {
				// Multi-cown: acquire self + all singleton boc params atomically.
				if len(extraCowns) > 0 {
					th.RecvCown = "&self.Cown"
					th.ExtraCowns = extraCowns
				}
				var preamble []Stmt
				for _, p := range params {
					preamble = append(preamble, &AssignStmt{
						Target: &FieldAccess{Object: &Ident{Name: "self"}, Field: p.Name},
						Value:  &Ident{Name: p.Name},
					})
				}
				th.Body = append(preamble, th.Body...)
				callBody = []Stmt{&ReturnStmt{Value: th}}
			}
		}
	}
	if callBody == nil {
		callBody = bocBodyStmts
	}

	typeName := "_" + name + "Boc"
	callMethod := &MethodDecl{
		RecvType: "*" + typeName,
		RecvName: "self",
		Name:     "Call",
		Params:   params,
		Results:  []string{thunkOrScalar(resultType)},
		Body:     callBody,
	}
	return &SingletonDecl{
		TypeName: typeName,
		VarName:  capitalize(name),
		Fields:   fields,
		Methods:  []*MethodDecl{callMethod},
	}
}

// lowerBocDeclAsLocal lowers a BocDecl that appears inside a boc body
// (main or a method) as a local function variable. The variable holds a
// function literal that returns *Thunk[T], so calling foo() is async just
// like calling a top-level BocDecl.
func (l *lowerer) lowerBocDeclAsLocal(bws *ast.BocDecl) []Stmt {
	if bws.Body == nil {
		return nil
	}
	bocSemType := l.analyzer.ExprType(bws)
	bt, _ := bocSemType.(*sema.BocType)
	resultType := l.getResultTypeFromSig(bws.Sig, bt, bws.BodyOnly)
	// Collect input params from sig (shorthand) or body leading TypedDecls/BocDecls (body-only).
	// Boc-typed params are registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls (see lowerBodyOnlySingleton).
	var params []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	if bws.BodyOnly && bws.Body != nil {
		for _, elem := range bws.Body.Elements {
			if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
				params = append(params, &ParamSpec{Name: td.Name.Name, Type: l.goTypeFromTypeExpr(td.Type)})
			} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
				params = append(params, &ParamSpec{Name: bd.Name.Name, Type: l.goTypeFromTypeExpr(bd.Sig)})
				if l.syncParams == nil {
					l.syncParams = map[string]bool{}
				}
				l.syncParams[bd.Name.Name] = true
			} else {
				break
			}
		}
	} else {
		params = l.sigParams(bws.Sig, bt)
	}

	// Lower body as a boc body — produces [ExprStmt{ThunkExpr}].
	prev := l.setReceiver("", nil)
	bocBodyStmts := l.lowerBocBody(bws.Body, resultType, "")
	l.restoreReceiver(prev)

	// Promote ExprStmt{ThunkExpr} → ReturnStmt{ThunkExpr}.
	var closureBody []Stmt
	if len(bocBodyStmts) == 1 {
		if es, ok := bocBodyStmts[0].(*ExprStmt); ok {
			closureBody = []Stmt{&ReturnStmt{Value: es.Expr}}
		}
	}
	if closureBody == nil {
		closureBody = bocBodyStmts
	}

	l.localBocVars[bws.Name.Name] = true
	init := &ClosureExpr{Params: params, ResultType: thunkOrScalar(resultType), Body: closureBody}
	return []Stmt{&DeclStmt{Name: bws.Name.Name, Type: "", Init: init}}
}

// lowerLocalBocDecl lifts a BocDecl that appears inside a boc body (main or
// a method) as a package-level struct with a Call() method.  This replaces
// the old closure-literal approach and gives every local boc a proper struct,
// matching the "everything is a boc" design.
func (l *lowerer) lowerLocalBocDecl(bws *ast.BocDecl) []Stmt {
	if bws.Body == nil {
		return nil
	}
	bocSemType := l.analyzer.ExprType(bws)
	bt, _ := bocSemType.(*sema.BocType)
	resultType := l.getResultTypeFromSig(bws.Sig, bt, bws.BodyOnly)

	// Collect method params from TypedDecl-no-value or signature-only BocDecl (body-only form).
	// Boc-typed params are registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls (see lowerBodyOnlySingleton).
	var methodParams []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	if bws.BodyOnly && bws.Body != nil {
		for _, elem := range bws.Body.Elements {
			if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
				methodParams = append(methodParams, &ParamSpec{Name: td.Name.Name, Type: l.goTypeFromTypeExpr(td.Type)})
			} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
				methodParams = append(methodParams, &ParamSpec{Name: bd.Name.Name, Type: l.goTypeFromTypeExpr(bd.Sig)})
				if l.syncParams == nil {
					l.syncParams = map[string]bool{}
				}
				l.syncParams[bd.Name.Name] = true
			} else {
				break
			}
		}
	} else {
		methodParams = l.sigParams(bws.Sig, bt)
	}

	return l.liftLocalBoc(bws.Name.Name, methodParams, resultType, bws.Body)
}

// lowerLocalBodyBoc lifts a body-form boc (`f: { n Int; body }`) that appears
// inside main or a method body as a package-level struct with a Call() method.
func (l *lowerer) lowerLocalBodyBoc(name string, bocLit *ast.BocLiteral, decl ast.Node) []Stmt {
	// Determine return type from the sema type on the declaration node.
	// The type may be BocType (simple boc) or StructType{IsSingleton:true} (boc with inner structure).
	var resultType string
	semType := l.analyzer.ExprType(decl)
	switch st := semType.(type) {
	case *sema.BocType:
		if len(st.Returns) > 0 {
			resultType = l.goType(st.Returns[0])
		}
	case *sema.StructType:
		if len(st.Returns) > 0 {
			resultType = l.goType(st.Returns[0])
		}
	}
	if resultType == "" {
		resultType = "std.Unit"
	}

	// Collect method params from TypedDecl-no-value or signature-only BocDecl.
	// Boc-typed params are registered as syncParams so calls to them inside the body
	// are direct function calls, not std.Go-wrapped boc calls (see lowerBodyOnlySingleton).
	var methodParams []*ParamSpec
	prevSyncParams := l.syncParams
	defer func() { l.syncParams = prevSyncParams }()
	for _, elem := range bocLit.Elements {
		if td, ok := elem.(*ast.TypedDecl); ok && td.Value == nil {
			methodParams = append(methodParams, &ParamSpec{Name: td.Name.Name, Type: l.goTypeFromTypeExpr(td.Type)})
		} else if bd, ok := elem.(*ast.BocDecl); ok && bd.Sig != nil && bd.Body == nil {
			methodParams = append(methodParams, &ParamSpec{Name: bd.Name.Name, Type: l.goTypeFromTypeExpr(bd.Sig)})
			if l.syncParams == nil {
				l.syncParams = map[string]bool{}
			}
			l.syncParams[bd.Name.Name] = true
		} else {
			break
		}
	}

	return l.liftLocalBoc(name, methodParams, resultType, bocLit)
}

// liftLocalBoc is the shared implementation: given a name, method params,
// return type, and body literal, it lifts the boc to a package-level struct
// with a Call(params) method and returns the local instance declaration.
func (l *lowerer) liftLocalBoc(name string, methodParams []*ParamSpec, resultType string, body *ast.BocLiteral) []Stmt {
	ctx := l.contextName
	if ctx == "" {
		ctx = "local"
	}
	structName := "_" + ctx + "_" + name + "Boc"
	varName := "_" + name

	// Register the boc BEFORE lowering the body so recursive self-calls inside
	// the body can resolve the name via localBodyBocVars.
	l.localBodyBocVars[name] = varName

	// Lower the body with receiver context so self.Call(args) is emitted for
	// recursive calls inside the body.
	prevSelf := l.selfBocName
	l.selfBocName = name
	prev := l.setReceiver("self", map[string]bool{})
	bodyStmts := l.lowerBocBody(body, resultType, "&self.Cown")
	l.restoreReceiver(prev)
	l.selfBocName = prevSelf

	// Build the Call() method.
	callMethod := &MethodDecl{
		RecvType: "*" + structName,
		RecvName: "self",
		Name:     "Call",
		Params:   methodParams,
		Results:  []string{thunkOrScalar(resultType)},
		Body:     bodyStmts,
	}

	// Emit the struct + method at package level (no package-level singleton var).
	sd := &SingletonDecl{
		TypeName: structName,
		VarName:  "", // local instance only — no package-level var
		Methods:  []*MethodDecl{callMethod},
	}
	l.irFile.Decls = append(l.irFile.Decls, sd)

	// Return the local instance declaration: _f := &_main_fBoc{}
	return []Stmt{&DeclStmt{
		Name: varName,
		Type: "",
		Init: &NewStructExpr{TypeName: structName},
	}}
}

// ---------------------------------------------------------------------------
// Expression lowering
// ---------------------------------------------------------------------------

func (l *lowerer) lowerExpr(e ast.Expr) Expr {
	if e == nil {
		return &UnitLit{}
	}
	switch expr := e.(type) {
	case *ast.IntLit:
		v, _ := strconv.ParseInt(expr.Value, 0, 64)
		return &IntLit{Val: v}
	case *ast.DecimalLit:
		v, _ := strconv.ParseFloat(expr.Value, 64)
		return &DecimalLit{Val: v}
	case *ast.StringLit:
		// Strip surrounding quotes and unescape.
		return &StringLit{Val: unquoteString(expr.Value)}
	case *ast.InterpolatedStringExpr:
		return l.lowerInterpString(expr)
	case *ast.Ident:
		if expr.Name == "true" {
			return &BoolLit{Val: true}
		}
		if expr.Name == "false" {
			return &BoolLit{Val: false}
		}
		return l.lowerIdentRef(expr)
	case *ast.UnaryExpr:
		operand := l.lowerExpr(expr.Operand)
		return &MethodCall{Recv: operand, Method: "Neg", Args: nil}
	case *ast.BinaryExpr:
		left := l.lowerExpr(expr.Left)
		right := l.lowerExpr(expr.Right)
		method := capitalize(sema.NonWordMethodName(expr.Op))
		// For non-scalar *Thunk[T] boc calls, force eagerly.
		if l.isBocMethodCall(expr.Left) && !l.isScalarBocCallExpr(expr.Left) {
			left = &ForceExpr{Thunk: left}
		}
		if l.isBocMethodCall(expr.Right) && !l.isScalarBocCallExpr(expr.Right) {
			right = &ForceExpr{Thunk: right}
		}
		return &MethodCall{Recv: left, Method: method, Args: []Expr{right}}
	case *ast.CallExpr:
		return l.lowerCall(expr)
	case *ast.MemberExpr:
		obj := l.lowerExpr(expr.Object)
		field := expr.Member.Name
		// Built-in std.Option has exported fields: value→Value, to_str→String()
		if _, ok := l.analyzer.ExprType(expr.Object).(*sema.OptionType); ok {
			switch field {
			case "value":
				field = "Value"
			}
		}
		// YZC-0098: PDT receiver (e.g. q.Schema) is a Go interface — data field
		// access must go through the accessor method (s.bar → s.Bar()). BocType
		// members are left as FieldAccess so lowerCall emits the MethodCall.
		if _, ok := l.analyzer.ExprType(expr.Object).(*sema.PathDependentType); ok {
			if _, isBoc := l.analyzer.ExprType(expr).(*sema.BocType); !isBoc {
				return &MethodCall{Recv: obj, Method: capitalize(field), Args: nil}
			}
		}
		return &FieldAccess{Object: obj, Field: field}
	case *ast.IndexExpr:
		obj := l.lowerExpr(expr.Object)
		idx := l.lowerExpr(expr.Index)
		// Dict read: d[k] → d.AtOpt(k) returning *std.Option[V]
		if _, ok := l.analyzer.ExprType(expr.Object).(*sema.DictType); ok {
			return &MethodCall{Recv: obj, Method: "AtOpt", Args: []Expr{idx}}
		}
		return &IndexExpr{Object: obj, Index: idx}
	case *ast.GroupExpr:
		return l.lowerExpr(expr.Expr)
	case *ast.BocLiteral:
		return l.lowerBocLitExpr(expr)
	case *ast.ConditionalExpr:
		return l.lowerConditionalExpr(expr)
	case *ast.MatchExpr:
		return l.lowerMatchExpr(expr)
	case *ast.InfixMatchExpr:
		return l.lowerInfixMatchExpr(expr)
	case *ast.ArrayLiteral:
		return l.lowerArrayLit(expr)
	case *ast.DictLiteral:
		return l.lowerDictLit(expr)
	default:
		return &UnitLit{}
	}
}

// lowerIdentRef lowers an identifier reference. When sema resolved it to a
// parameter or local declared inside the method being lowered, it shadows any
// receiver or outer field with the same name, so it is emitted as-is. Otherwise lowerName
// applies. Without this check, `set: { name : "x"; name = "q" }` inside a
// nested type wrote self._outer.name. (YZC-0082)
func (l *lowerer) lowerIdentRef(id *ast.Ident) Expr {
	if l.methodBody != nil && l.recvName != "" && (l.outerFields[id.Name] || l.recvFields[id.Name]) &&
		l.analyzer.DeclaredWithin(id, l.methodBody) {
		return &Ident{Name: id.Name}
	}
	return l.lowerName(id.Name)
}

// lowerName resolves an identifier: if it's a receiver field, emit self.field.
// Singleton boc vars are capitalized so they are exported for cross-package access.
// BocDecl functions remain lowercase (they become Go functions, not vars).
func (l *lowerer) lowerName(name string) Expr {
	// Outer struct field access inside an inner type's method (YZC-0082).
	if l.recvName != "" && l.outerFields[name] {
		return &FieldAccess{
			Object: &FieldAccess{Object: &Ident{Name: l.recvName}, Field: "_outer"},
			Field:  name,
		}
	}
	if l.recvName != "" && l.recvFields[name] {
		return &FieldAccess{Object: &Ident{Name: l.recvName}, Field: name}
	}
	// Capitalize singleton boc var references.
	// Singletons may be BocType (body boc or BocDecl) or StructType{IsSingleton:true}.
	// Generic BocDecl (typeParams>0) stays as a FuncDecl — don't capitalize.
	sym := l.analyzer.LookupInFile(name)
	if sym != nil {
		isSingleton := false
		if _, isBoc := sym.Type.(*sema.BocType); isBoc {
			isSingleton = true
		} else if st, isStruct := sym.Type.(*sema.StructType); isStruct && st.IsSingleton {
			isSingleton = true
		}
		if isSingleton {
			// Generic BocDecl is kept as FuncDecl — don't capitalize.
			if bws, isBD := sym.Node.(*ast.BocDecl); isBD && len(collectSigTypeParams(bws.Sig)) > 0 {
				return &Ident{Name: name}
			}
			return &Ident{Name: capitalize(name)}
		}
	}
	return &Ident{Name: name}
}

// builtinGoName maps a Yz builtin name to its Go runtime equivalent.
// Builtins are emitted as direct calls (not goroutine-wrapped).
var builtinGoName = map[string]string{
	"print": "std.Print",
	"read" : "std.Read",
	"info":  "std.Info",
}

// yzMethodToGoName maps Yz method names that differ from a simple capitalize to
// their actual yzrt Go method names. Only methods whose Go name is NOT just
// capitalize(yzName) need an entry here.
var yzMethodToGoName = map[string]string{
	"to_string": "ToStr",
	"to_str":    "ToStr",
}

// lowerMethodName converts a Yz method name to the exported Go method name that
// the yzrt package uses. Entries in yzMethodToGoName take priority (e.g.
// to_string → ToStr); everything else goes through goIdentGoName.
func lowerMethodName(yzName string) string {
	if goName, ok := yzMethodToGoName[yzName]; ok {
		return goName
	}
	return goIdentGoName(yzName)
}

// builtinConstraintSig maps Yz method names to Go interface method signature
// templates. "$T" is replaced with the actual type param name at emission time.
// Signatures match the raw yzrt method signatures (yzrt uses plain values, not
// *Thunk wrappers, since Thunk wrapping is added by the lowerer at call sites).
var builtinConstraintSig = map[string]string{
	"to_string": "ToStr() std.String",
	"to_str":    "ToStr() std.String",
	"length":    "Length() std.Int",
	"plus":      "Plus($T) $T",
	"minus":     "Minus($T) $T",
	"star":      "Star($T) $T",
	"slash":     "Slash($T) $T",
	"percent":   "Percent($T) $T",
	"lt":        "Lt($T) std.Bool",
	"gt":        "Gt($T) std.Bool",
	"lteq":      "Lteq($T) std.Bool",
	"gteq":      "Gteq($T) std.Bool",
	"eqeq":      "Eqeq($T) std.Bool",
	"neq":       "Neq($T) std.Bool",
	"ampamp":    "Ampamp($T) std.Bool",
	"pipepipe":  "Pipepipe($T) std.Bool",
}

// constraintGoSigs converts a slice of GenericConstraints for one type param into
// Go interface method signature strings. Only builtin methods with known signatures
// are emitted; user-defined method constraints are skipped (left as "any").
// Duplicates are suppressed; order follows declaration order in constraints.
func constraintGoSigs(constraints []*sema.GenericConstraint, typeParam string) []string {
	seen := map[string]bool{}
	var result []string
	for _, c := range constraints {
		sig, ok := builtinConstraintSig[c.MethodName]
		if !ok {
			continue // user-defined or unknown method — skip
		}
		sig = strings.ReplaceAll(sig, "$T", typeParam)
		if seen[sig] {
			continue
		}
		seen[sig] = true
		result = append(result, sig)
	}
	return result
}

// builtinSingleton maps a Yz built-in singleton name to its Go runtime
// receiver expression (e.g. "http" → "std.Http"). Method calls on these
// singletons are emitted as MethodCall with the runtime receiver and a
// Go-exported method name (first letter uppercased).
var builtinSingleton = map[string]string{
	"http": "std.Http",
	"time": "std.Time",
}

// ---------------------------------------------------------------------------
// FQN (cross-package) call resolution
// ---------------------------------------------------------------------------

// tryLowerFQNCall detects and lowers cross-package FQN calls such as
// house.front.Host("Alice") → front.NewHost(std.NewString("Alice")).
// Returns (expr, true) if the callee is a known package FQN.
func (l *lowerer) tryLowerFQNCall(c *ast.CallExpr) (Expr, bool) {
	pkg, symName, ok := l.fqnCalleePackage(c.Callee)
	if !ok {
		return nil, false
	}
	exportedSym, ok := pkg.Exports[symName]
	if !ok {
		return nil, false
	}
	var args []Expr
	for _, arg := range c.Args {
		args = append(args, l.lowerExpr(arg.Value))
	}
	l.addImport(pkg.ImportPath)
	// Struct constructor: Host → pkg.NewHost(args)
	if _, isStruct := exportedSym.Type.(*sema.StructType); isStruct {
		return &FuncCall{Func: &Ident{Name: pkg.PkgAlias + ".New" + symName}, Args: args}, true
	}
	// Singleton boc or BocDecl: pkg.func(args)
	return &FuncCall{Func: &Ident{Name: pkg.PkgAlias + "." + symName}, Args: args}, true
}

// fqnCalleePackage resolves a callee expression to (PackageType, symbolName).
// The callee must be a MemberExpr whose object chain resolves to a PackageType.
func (l *lowerer) fqnCalleePackage(callee ast.Expr) (*sema.PackageType, string, bool) {
	mem, ok := callee.(*ast.MemberExpr)
	if !ok {
		return nil, "", false
	}
	pkg := l.resolveExprToPackage(mem.Object)
	if pkg == nil {
		return nil, "", false
	}
	return pkg, mem.Member.Name, true
}

// resolveExprToPackage walks an AST expression and returns the PackageType it
// resolves to, if any.
func (l *lowerer) resolveExprToPackage(expr ast.Expr) *sema.PackageType {
	switch e := expr.(type) {
	case *ast.Ident:
		sym := l.analyzer.LookupInFile(e.Name)
		if sym == nil {
			return nil
		}
		if pt, ok := sym.Type.(*sema.PackageType); ok {
			return pt
		}
		return nil
	case *ast.MemberExpr:
		ns := l.resolveExprToNamespace(e.Object)
		if ns == nil {
			return nil
		}
		child, ok := ns.Children[e.Member.Name]
		if !ok {
			return nil
		}
		if pt, ok := child.Type.(*sema.PackageType); ok {
			return pt
		}
		return nil
	}
	return nil
}

// resolveExprToNamespace walks an AST expression and returns the NamespaceType
// it resolves to, if any.
func (l *lowerer) resolveExprToNamespace(expr ast.Expr) *sema.NamespaceType {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	sym := l.analyzer.LookupInFile(id.Name)
	if sym == nil {
		return nil
	}
	if ns, ok := sym.Type.(*sema.NamespaceType); ok {
		return ns
	}
	return nil
}

// isSingletonExport reports whether t is a singleton boc type exported from a
// package — either a BocType (body boc) or a StructType with IsSingleton (boc
// with fields/methods). Both are lowered to a package-level var in the Go output.
func isSingletonExport(t sema.Type) bool {
	if _, ok := t.(*sema.BocType); ok {
		return true
	}
	if st, ok := t.(*sema.StructType); ok && st.IsSingleton {
		return true
	}
	return false
}

// tryLowerCrossPackageSingletonMethod detects and lowers calls of the form
// pkg.singleton.method(args) → pkg.Singleton.Method(args).
// The singleton must be exported from the package as a BocType or singleton StructType.
func (l *lowerer) tryLowerCrossPackageSingletonMethod(c *ast.CallExpr) (Expr, bool) {
	outer, ok := c.Callee.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	inner, ok := outer.Object.(*ast.MemberExpr)
	if !ok {
		return nil, false
	}
	pkg := l.resolveExprToPackage(inner.Object)
	if pkg == nil {
		return nil, false
	}
	singletonName := inner.Member.Name
	exportedSym, ok := pkg.Exports[singletonName]
	if !ok {
		return nil, false
	}
	if !isSingletonExport(exportedSym.Type) {
		return nil, false
	}
	var args []Expr
	for _, arg := range c.Args {
		args = append(args, l.lowerExpr(arg.Value))
	}
	l.addImport(pkg.ImportPath)
	recv := &FieldAccess{Object: &Ident{Name: pkg.PkgAlias}, Field: capitalize(singletonName)}
	return &MethodCall{Recv: recv, Method: capitalize(outer.Member.Name), Args: args}, true
}

func (l *lowerer) lowerCall(c *ast.CallExpr) Expr {
	// Pre-scan: if this is a BocDecl call with cown-bearing struct params,
	// set closureHeldCowns so that closure arguments lowered below can emit
	// sync-body calls (no cown acquisition) instead of .Force() calls that
	// would deadlock when called while the cown is held.
	if heldCowns := l.bocDeclHeldCowns(c); len(heldCowns) > 0 {
		prev := l.closureHeldCowns
		l.closureHeldCowns = heldCowns
		defer func() { l.closureHeldCowns = prev }()
	}

	// Check for known builtins first — they emit as direct std.Xxx calls.
	if id, ok := c.Callee.(*ast.Ident); ok {
		if goName, isBuiltin := builtinGoName[id.Name]; isBuiltin {
			return l.lowerBuiltinCall(goName, c)
		}
	}

	// Cross-package singleton method call: pkg.counter.increment() → pkg.Counter.Increment()
	if result, ok := l.tryLowerCrossPackageSingletonMethod(c); ok {
		return result
	}

	// Cross-package FQN call: house.front.Host("Alice") → front.NewHost(...)
	if result, ok := l.tryLowerFQNCall(c); ok {
		return result
	}

	// array.map(boc) → std.ArrayMap(array, closure).
	// Go methods cannot introduce new type params, so Map must be a package-level function.
	if mem, ok := c.Callee.(*ast.MemberExpr); ok && mem.Member.Name == "map" {
		if _, isArray := l.analyzer.ExprType(mem.Object).(*sema.ArrayType); isArray {
			recv := l.lowerExpr(mem.Object)
			mapArgs := []Expr{recv}
			for _, arg := range c.Args {
				mapArgs = append(mapArgs, l.lowerExpr(arg.Value))
			}
			return &FuncCall{Func: &Ident{Name: "std.ArrayMap"}, Args: mapArgs}
		}
	}

	// Qualified variant constructor: Shape.Circle(5) → NewShapeCircle(args). (YZC-0065)
	if mem, ok := c.Callee.(*ast.MemberExpr); ok {
		if baseIdent, ok := mem.Object.(*ast.Ident); ok {
			baseSym := l.analyzer.LookupInFile(baseIdent.Name)
			if baseSym != nil {
				if st, ok := baseSym.Type.(*sema.StructType); ok && st.IsVariant {
					var qargs []Expr
					for _, arg := range c.Args {
						qargs = append(qargs, l.lowerExpr(arg.Value))
					}
					// Look up the specific variant constructor's BocType to determine
					// which type params it constrains (needed for explicit type arg emission).
					var ctorBocType *sema.BocType
					if ctorSym := l.analyzer.LookupInFile(mem.Member.Name); ctorSym != nil {
						ctorBocType, _ = ctorSym.Type.(*sema.BocType)
					}
					return &FuncCall{Func: &Ident{Name: "New" + st.Name + mem.Member.Name}, Args: qargs, TypeArgs: l.variantTypeArgs(l.analyzer.ExprType(c), ctorBocType)}
				}
			}
		}
	}

	// Nested type constructor: room.Window(size: 3) → New_roomWindow(args). (YZC-0081)
	// Struct-outer: f.Bar() → New_fooBar(f). (YZC-0082)
	// Must be checked before callee is lowered to FieldAccess (which would emit a method call).
	if mem, ok := c.Callee.(*ast.MemberExpr); ok {
		outerExpr := mem.Object
		var baseSt *sema.StructType
		// Resolve the base type — works for both Ident and arbitrary expressions.
		if baseIdent, ok2 := outerExpr.(*ast.Ident); ok2 {
			if sym := l.analyzer.LookupInFile(baseIdent.Name); sym != nil {
				baseSt, _ = sym.Type.(*sema.StructType)
			}
		}
		if baseSt == nil {
			baseSt, _ = l.analyzer.ExprType(outerExpr).(*sema.StructType)
		}
		if baseSt != nil {
			for _, f := range baseSt.Fields {
				if f.Name == mem.Member.Name && f.IsTypeField {
					if nestedSt, ok4 := f.Type.(*sema.StructType); ok4 {
						if goName, ok5 := l.nestedTypeGoName[nestedSt]; ok5 {
							var ctorArgs []Expr
							if baseSt.IsSingleton {
								// Singleton-outer: no outer ref, just pass inner args.
								if hasNamedArgs(c.Args) {
									ctorArgs = l.lowerStructArgs(c.Args, nestedSt)
								} else {
									for _, arg := range c.Args {
										ctorArgs = append(ctorArgs, l.lowerExpr(arg.Value))
									}
								}
							} else {
								// Struct-outer: pass outer instance as first arg (YZC-0082).
								ctorArgs = append(ctorArgs, l.lowerExpr(outerExpr))
								if hasNamedArgs(c.Args) {
									ctorArgs = append(ctorArgs, l.lowerStructArgs(c.Args, nestedSt)...)
								} else {
									for _, arg := range c.Args {
										ctorArgs = append(ctorArgs, l.lowerExpr(arg.Value))
									}
								}
							}
							return &FuncCall{Func: &Ident{Name: "New" + goName}, Args: ctorArgs}
						}
					}
				}
			}
		}
	}

	// For struct-type and generic-alias constructors with named args, lower args
	// exactly once via lowerStructArgs (field-order pass). Without this early exit,
	// the eager loop below and lowerStructArgs would both visit the same boc-literal
	// args, creating duplicate anonymous struct declarations.
	if id, ok := c.Callee.(*ast.Ident); ok && len(c.Args) > 0 && hasNamedArgs(c.Args) {
		if sym := l.analyzer.LookupInFile(id.Name); sym != nil {
			if st, isStruct := sym.Type.(*sema.StructType); isStruct && !st.IsSingleton {
				return &FuncCall{Func: &Ident{Name: "New" + st.Name}, Args: l.lowerStructArgs(c.Args, st)}
			}
			if git, isGI := sym.Type.(*sema.GenericInstType); isGI {
				if baseSym := l.analyzer.LookupInFile(git.Name); baseSym != nil {
					if baseSt, ok := baseSym.Type.(*sema.StructType); ok {
						typeArgs := make([]string, len(git.TypeArgs))
						for i, ta := range git.TypeArgs {
							typeArgs[i] = l.goType(ta)
						}
						return &FuncCall{Func: &Ident{Name: "New" + git.Name}, Args: l.lowerStructArgs(c.Args, baseSt), TypeArgs: typeArgs}
					}
				}
			}
		}
	}

	callee := l.lowerExpr(c.Callee)
	var args []Expr
	for _, arg := range c.Args {
		args = append(args, l.lowerExpr(arg.Value))
	}

	// Held-cown reentrant call (YZC-0008): mirrors the isBocMethodCall check
	// above — the receiver's cown is already held, so emit a direct sync call
	// instead of the normal async MethodCall path.
	if synced := l.trySyncExpr(c); synced != nil {
		return synced
	}

	// Sync callback params (BocType fields stored as func() values): call directly as
	// function field values — e.g. self.cond() not self.Cond(). Must be checked before
	// the FieldAccess path which would incorrectly emit a method call.
	if id, ok := c.Callee.(*ast.Ident); ok && l.syncParams[id.Name] {
		return &FuncCall{Func: callee, Args: args}
	}

	// Check for built-in singleton method calls: http.get("url") → std.Http.Get(url).
	// The runtime method already returns *Thunk[T], so no extra wrapping is needed.
	if fa, ok := callee.(*FieldAccess); ok {
		if recv, isIdent := fa.Object.(*Ident); isIdent {
			if goRef, isSingleton := builtinSingleton[recv.Name]; isSingleton {
				method := fa.Field
				if len(method) > 0 {
					method = strings.ToUpper(method[:1]) + method[1:]
				}
				return &MethodCall{Recv: &Ident{Name: goRef}, Method: method, Args: args}
			}
		}
	}

	// For a field-access callee like counter.increment or counter.value():
	// the method itself already wraps its body in std.Go and returns *Thunk[T].
	// We just emit the direct MethodCall — no extra wrapping needed.
	// Method names are translated via lowerMethodName (handles to_string → ToStr etc.).
	if fa, ok := callee.(*FieldAccess); ok {
		return &MethodCall{Recv: fa.Object, Method: lowerMethodName(fa.Field), Args: args}
	}

	// YZC-0102: a bare call matching a sibling method of the current receiver
	// must always resolve as self.method(), never as a top-level/global lookup.
	// Without this guard, a root file's own auto-wrap (YZC-0092) registers its
	// direct sibling methods at file scope, so LookupInFile below finds them and
	// the "plain body singleton" branch wins, emitting Capitalize(name).Call()
	// for a var that is never generated. A method nested inside an explicitly
	// written singleton doesn't hit this because its symbol lives in that
	// singleton's own child scope, invisible to LookupInFile.
	isSiblingSelfCall := false
	if id, ok := c.Callee.(*ast.Ident); ok {
		isSiblingSelfCall = l.recvMethods[id.Name] && l.recvName != ""
	}

	if id, ok := c.Callee.(*ast.Ident); ok && !isSiblingSelfCall {
		sym := l.analyzer.LookupInFile(id.Name)
		if sym != nil {
			// Variant constructor call: Cat("Whiskers", 9) → NewPetCat(...)
			if sym.ParentTypeName != "" {
				ctorBocType, _ := sym.Type.(*sema.BocType)
				return &FuncCall{Func: &Ident{Name: "New" + sym.ParentTypeName + id.Name}, Args: args, TypeArgs: l.variantTypeArgs(l.analyzer.ExprType(c), ctorBocType)}
			}
			// Ambiguous variant constructor resolved by type context (YZC-0065).
			if len(sym.Alternatives) > 0 {
				if callType, ok := l.analyzer.ExprType(c).(*sema.StructType); ok {
					ctorBocType, _ := sym.Type.(*sema.BocType)
					return &FuncCall{Func: &Ident{Name: "New" + callType.Name + id.Name}, Args: args, TypeArgs: l.variantTypeArgs(l.analyzer.ExprType(c), ctorBocType)}
				}
			}
			// Struct type constructor call: Named("Alice") → NewNamed(args).
			// Named args (label: value) are reordered to match field declaration order.
			// Lowercase singletons with inner structure (IsSingleton) are called
			// via their package-level singleton var's Call() method (YZC-0004).
			if st, isStruct := sym.Type.(*sema.StructType); isStruct {
				if st.IsSingleton {
					return &MethodCall{Recv: &Ident{Name: capitalize(id.Name)}, Method: "Call", Args: args}
				}
				// Zero-arg constructor: emit &Bar{} directly (fill-in-later pattern, YZC-0052).
				if len(c.Args) == 0 {
					return &NewStructExpr{TypeName: id.Name}
				}
				if hasNamedArgs(c.Args) {
					args = l.lowerStructArgs(c.Args, st)
				}
				return &FuncCall{Func: &Ident{Name: "New" + st.Name}, Args: args}
			}
			// Generic instantiation alias constructor: StringBox(value:"hello") → NewBox[std.String](args).
			if git, isGI := sym.Type.(*sema.GenericInstType); isGI {
				typeArgs := make([]string, len(git.TypeArgs))
				for i, ta := range git.TypeArgs {
					typeArgs[i] = l.goType(ta)
				}
				if baseSym := l.analyzer.LookupInFile(git.Name); baseSym != nil {
					if baseSt, ok := baseSym.Type.(*sema.StructType); ok && hasNamedArgs(c.Args) {
						args = l.lowerStructArgs(c.Args, baseSt)
					}
				}
				return &FuncCall{Func: &Ident{Name: "New" + git.Name}, Args: args, TypeArgs: typeArgs}
			}
			// BocDecl singletons: all calls (external and recursive) go through
			// the package-level singleton so that foo.param persists and is
			// accessible after the call (spec §4.3 / §6). Recursive self-calls
			// are marked IsRecursive so codegen uses tail-queue scheduling
			// instead of ScheduleAsSuccessor. Generic BocDecl kept as FuncDecl.
			if bws, isBD := sym.Node.(*ast.BocDecl); isBD {
				if bws.Sig != nil {
					// Collect input params (same filter as fillDefaults/lowerBocDecl).
					var inputs []*ast.BocParam
					for _, p := range bws.Sig.Params {
						if p.Variant == nil && p.Label != "" {
							inputs = append(inputs, p)
						}
					}
					args = l.lowerNamedArgs(c.Args, inputs)
				}
				if len(collectSigTypeParams(bws.Sig)) > 0 {
					return &FuncCall{Func: callee, Args: args}
				}
				// Recursive self-call inside the same BocDecl body.
				if id.Name == l.selfBocDeclName && l.recvName != "" {
					return &MethodCall{
						Recv:        &Ident{Name: l.recvName},
						Method:      "Call",
						Args:        args,
						IsRecursive: true,
					}
				}
				return &MethodCall{
					Recv:   &Ident{Name: capitalize(id.Name)},
					Method: "Call",
					Args:   args,
				}
			}
			// Plain body singleton (BocType, file-level, not a BocDecl):
			// foo() → Foo.Call(args). Node != nil excludes builtins;
			// ParentTypeName == "" excludes variant constructors. (YZC-0004)
			if _, isBoc := sym.Type.(*sema.BocType); isBoc && sym.Node != nil && sym.ParentTypeName == "" {
				return &MethodCall{Recv: &Ident{Name: capitalize(id.Name)}, Method: "Call", Args: args}
			}
		}
	}

	// Local BocDecl function literal — already returns *Thunk[T], emit direct call.
	if id, ok := c.Callee.(*ast.Ident); ok {
		if l.localBocVars[id.Name] {
			return &FuncCall{Func: callee, Args: args}
		}
		// Local body-form boc call: f(3) → _f.Call(args).
		// Inside the boc's own Call() body, recursive self-calls use self.Call(args).
		if varName, isBodyBoc := l.localBodyBocVars[id.Name]; isBodyBoc {
			recv := &Ident{Name: varName}
			if l.selfBocName == id.Name && l.recvName != "" {
				// Recursive self-call inside Call() body → self.Call(args)
				recv = &Ident{Name: l.recvName}
			}
			return &MethodCall{Recv: recv, Method: "Call", Args: args}
		}
		// Unqualified call to a sibling method on the current receiver.
		if l.recvMethods[id.Name] && l.recvName != "" {
			if id.Name == l.currentMethodName || !l.syncEligibleMethods[id.Name] {
				// Genuine self-recursion, or a non-leaf callee with no
				// guaranteed sync body: stay on the async tail-queue path
				// (self.F(), IsRecursive-equivalent) so an external caller can
				// still interleave, and so a callee that itself has pending
				// sub-work isn't forced to reacquire self's cown before it is
				// released — see currentMethodName / syncEligibleMethods' doc.
				return &MethodCall{Recv: &Ident{Name: l.recvName}, Method: capitalize(id.Name), Args: args}
			}
			// YZC-0008: self's cown is already held, so call the sync body
			// method directly — foo() → self.foo() — no Schedule/Force, no
			// reentrant deadlock.
			return &MethodCall{Recv: &Ident{Name: l.recvName}, Method: id.Name, Args: args}
		}
	}

	// Other boc identifier calls — goroutine-launched thunks.
	calleeType := l.analyzer.ExprType(c.Callee)
	if bt, ok := calleeType.(*sema.BocType); ok {
		resultType := "std.Unit"
		if len(bt.Returns) > 0 {
			resultType = l.goType(bt.Returns[0])
		}
		callExpr := &FuncCall{Func: callee, Args: args}
		return &ThunkExpr{
			ResultType: resultType,
			Body:       []Stmt{&ReturnStmt{Value: callExpr}},
			Spawn:      true,
		}
	}

	return &FuncCall{Func: callee, Args: args}
}

// isBocMethodCall reports whether an AST expression is a call that returns a
// *Thunk in Go — either a singleton boc method call (counter.value()) or a
// direct BocDecl function call (greet("Alice")).
func (l *lowerer) isBocMethodCall(e ast.Expr) bool {
	// Non-word infix operator on a struct: `a ++ b` → a.Plusplus(b) → *Thunk[T].
	if bin, ok := e.(*ast.BinaryExpr); ok {
		_, isStruct := l.analyzer.ExprType(bin.Left).(*sema.StructType)
		_, isGenInst := l.analyzer.ExprType(bin.Left).(*sema.GenericInstType)
		return isStruct || isGenInst
	}
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	// Boc/struct method call: obj.method()
	if mem, ok := c.Callee.(*ast.MemberExpr); ok {
		// Cross-package singleton method call: pkg.singleton.method()
		if innerMem, ok := mem.Object.(*ast.MemberExpr); ok {
			if pkg := l.resolveExprToPackage(innerMem.Object); pkg != nil {
				if exportedSym, ok := pkg.Exports[innerMem.Member.Name]; ok {
					if isSingletonExport(exportedSym.Type) {
						return true
					}
				}
			}
		}
		// Qualified variant constructor (Shape.Circle(5)) returns *Shape directly —
		// not a thunk. Detect by looking up the base name at file scope.
		if baseIdent, ok := mem.Object.(*ast.Ident); ok {
			if baseSym := l.analyzer.LookupInFile(baseIdent.Name); baseSym != nil {
				if st, ok := baseSym.Type.(*sema.StructType); ok && st.IsVariant {
					return false
				}
				// Nested type constructor (room.Window(size:3)): returns plain struct,
				// not a thunk. (YZC-0081)
				if baseSt, ok := baseSym.Type.(*sema.StructType); ok && baseSt.IsSingleton {
					for _, f := range baseSt.Fields {
						if f.Name == mem.Member.Name && f.IsTypeField {
							if _, ok := f.Type.(*sema.StructType); ok {
								return false
							}
						}
					}
				}
			}
		}
		// Struct instance method call (n.hi() where n is *Named) → returns *Thunk.
		objType := l.analyzer.ExprType(mem.Object)
		if baseSt, isStruct := objType.(*sema.StructType); isStruct {
			// Struct-outer nested type constructor (f.Bar()): returns plain struct,
			// not a thunk — same logic as singleton-outer check above. (YZC-0082)
			if !baseSt.IsSingleton {
				for _, f := range baseSt.Fields {
					if f.Name == mem.Member.Name && f.IsTypeField {
						if _, ok := f.Type.(*sema.StructType); ok {
							return false
						}
					}
				}
			}
			// Held-cown reentrant call (YZC-0008): the receiver's cown is already
			// acquired by the running behaviour (closureHeldCowns), so this call is
			// lowered as a direct sync call in lowerCall (see trySyncExpr), not a
			// thunk — no Schedule/Force needed and none would ever complete.
			if recvIdent, ok := mem.Object.(*ast.Ident); ok {
				if l.closureHeldCowns["&"+recvIdent.Name+".Cown"] {
					return false
				}
			}
			return true
		}
		if _, isGenInst := objType.(*sema.GenericInstType); isGenInst {
			return true
		}
		// YZC-0074: method call on a path-dependent typed variable (node g.Node)
		// where the associated type has a bound interface. The bound's methods return
		// *Thunk[T], so this is a boc method call.
		if _, isPDT := objType.(*sema.PathDependentType); isPDT {
			return true
		}
		// Generic type param with explicit Yz interface constraint (V Describable):
		// methods on such params go through the interface's Yz boc methods, which
		// return *Thunk. Inferred constraints use direct-return Go interface methods.
		if gt, isGeneric := objType.(*sema.GenericType); isGeneric {
			if l.recvStructType != nil {
				if constrs, ok := l.recvStructType.ExplicitConstraints[gt.Name]; ok && len(constrs) > 0 {
					return true
				}
			}
		}
		// Singleton boc method call (counter.increment()) → returns *Thunk.
		objIdent, ok := mem.Object.(*ast.Ident)
		if !ok {
			return false
		}
		sym := l.analyzer.LookupInFile(objIdent.Name)
		if sym == nil {
			return false
		}
		_, isBoc := sym.Type.(*sema.BocType)
		return isBoc
	}
	// Direct BocDecl call: greet("Alice")
	if id, ok := c.Callee.(*ast.Ident); ok {
		if l.localBocVars[id.Name] {
			return true
		}
		// Local body-form boc call: f(3) where f is lifted to a struct.
		if _, isBodyBoc := l.localBodyBocVars[id.Name]; isBodyBoc {
			return true
		}
		// Sibling method call on the current receiver.
		if l.recvMethods[id.Name] && l.recvName != "" {
			if id.Name == l.currentMethodName || !l.syncEligibleMethods[id.Name] {
				// Genuine self-recursion, or a non-leaf callee with no
				// guaranteed sync body, stays on the async path — still
				// returns *Thunk[T] — see currentMethodName / syncEligibleMethods' doc.
				return true
			}
			// YZC-0008: self's cown is already held by the running behaviour
			// (every method body runs inside Schedule(&self.Cown, ...)), so
			// this is a reentrant held-cown call — lowered as a direct sync
			// call in lowerCall, not a thunk.
			return false
		}
		sym := l.analyzer.LookupInFile(id.Name)
		if sym != nil {
			if _, isBD := sym.Node.(*ast.BocDecl); isBD {
				return true
			}
			// Plain body singleton (YZC-0004): sym.Node != nil excludes builtins;
			// sym.ParentTypeName == "" excludes variant constructors.
			if _, isBoc := sym.Type.(*sema.BocType); isBoc && sym.Node != nil && sym.ParentTypeName == "" {
				return true
			}
			// Structured singleton (YZC-0004)
			if st, isStruct := sym.Type.(*sema.StructType); isStruct && st.IsSingleton {
				return true
			}
		}
	}
	return false
}

// isNonLeafHeldCownCall reports whether e is an unqualified sibling/self call
// on the current receiver that must stay on the async path — genuinely
// self-recursive, or with no guaranteed sync (leaf) body — per the identical
// check in lowerCall/isBocMethodCall (see currentMethodName/
// syncEligibleMethods' doc, lines ~3453 and ~3600 above).
//
// Forcing such a call's result synchronously while the receiver's cown is
// still held — as an operand of a binary op, a call argument, a match
// subject, etc. — is the YZC-0107 reentrant deadlock: the callee's own
// recursive/sibling sub-calls need that same cown to finish, and it can't be
// released until the force completes. hoistHeldCownCalls uses this to decide
// which calls must be hoisted into their own spawn-then-wait declaration
// first, rather than forced in place.
func (l *lowerer) isNonLeafHeldCownCall(e ast.Expr) bool {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := c.Callee.(*ast.Ident)
	if !ok {
		return false
	}
	if !l.recvMethods[id.Name] || l.recvName == "" {
		return false
	}
	return id.Name == l.currentMethodName || !l.syncEligibleMethods[id.Name]
}

// hoistHeldCownCalls rewrites a boc-body element list so that any non-leaf,
// held-cown boc call (isNonLeafHeldCownCall) appearing *nested* inside a
// larger expression — rather than being that element's own bare top-level
// value — is replaced with a reference to a synthetic `name : call(...)`
// declaration spliced in immediately before the element that needs it
// (YZC-0107).
//
// This must run before bodyHasBocCallsInStmtPos and the main per-element loop
// in lowerBocBody: the synthetic decl is a real *ast.TypedDecl,
// indistinguishable from a user-written `r : countdown(3)` to the rest of
// that function, which already knows how to run such a call inside the
// receiver's Schedule and defer forcing it until after the cown is released
// (see lowerBocBody's *ast.TypedDecl case). This reduces the inline
// (deadlocking) case to the already-correct bound case instead of adding new
// runtime machinery — confirmed by hand: `r : countdown(3); r == 0` already
// runs correctly where `countdown(3) == 0` deadlocks. See
// docs/Implementation/tasks-detail.md's YZC-0107 entry.
//
// Scope: only lowerBocBody (a boc method's own top-level body) calls this.
// A held-cown call nested inside a match-arm or closure body one level
// further in is not covered — those bodies' own ShortDecl handling
// (lowerBodyShortDecl) doesn't yet give a boc-call RHS the same spawn/wait
// treatment at all, so splicing a decl there wouldn't help. Left as a
// follow-up if that shape is ever hit in practice.
//
// Also out of scope: a condition-match arm's own guard expression
// (ConditionalBoc.Condition) is not hoisted, even though hoistInExprInPlace
// walks into a MatchExpr's Subject. Each arm's guard is evaluated lazily,
// only when control reaches that arm in the generated if/else-if chain; a
// held-cown call there would need its spawn nested inside that specific
// else-if branch, not lifted above the whole match. That's a codegen-shape
// change, not a hoist, and is left for a follow-up if it's ever hit.
//
// Mutates the given elements' expression trees in place (via addressable
// struct-field pointers) rather than building copies. Safe here because every
// parsed AST node is lowered exactly once per compilation — nothing else
// re-visits it afterward.
func (l *lowerer) hoistHeldCownCalls(elems []ast.Node) []ast.Node {
	out := make([]ast.Node, 0, len(elems))
	for _, elem := range elems {
		var pending []ast.Node
		l.hoistInElement(elem, &pending)
		out = append(out, pending...)
		out = append(out, elem)
	}
	return out
}

// hoistInElement hoists held-cown calls nested inside elem's expression
// field(s). Each field is walked as a "top-level" slot (see
// hoistInExprInPlace): a call occupying the slot itself is left alone (that
// exact shape — a bare call as a decl's value, a return value, or a whole
// statement — is already handled correctly downstream); only calls reachable
// *underneath* it, e.g. inside its own arguments, get hoisted.
func (l *lowerer) hoistInElement(elem ast.Node, pending *[]ast.Node) {
	switch e := elem.(type) {
	case *ast.TypedDecl:
		if e.Value != nil {
			l.hoistInTopLevelExpr(&e.Value, pending)
		}
	case *ast.ShortDecl:
		for i := range e.Values {
			l.hoistInTopLevelExpr(&e.Values[i], pending)
		}
	case *ast.Assignment:
		for i := range e.Values {
			l.hoistInTopLevelExpr(&e.Values[i], pending)
		}
	case *ast.ReturnStmt:
		if e.Value != nil {
			l.hoistInTopLevelExpr(&e.Value, pending)
		}
	case ast.Expr:
		l.hoistInTopLevelExpr(&e, pending)
	}
}

// hoistInTopLevelExpr walks *slot for nested held-cown calls without
// replacing *slot itself, even when the expression there matches
// isNonLeafHeldCownCall — see hoistInElement's doc for why that exact slot is
// exempt. Everything reachable underneath it still gets the full
// hoistInExprInPlace treatment.
func (l *lowerer) hoistInTopLevelExpr(slot *ast.Expr, pending *[]ast.Node) {
	l.hoistInExprEx(slot, pending, true)
}

// hoistInExprInPlace hoists held-cown calls out of *slot, updating *slot in
// place: if the expression at *slot itself is a non-leaf held-cown call, it
// is replaced with a reference to a synthetic binding appended to *pending;
// otherwise its children (the positions actually evaluated eagerly — see the
// per-case notes below) are walked recursively for the same treatment.
func (l *lowerer) hoistInExprInPlace(slot *ast.Expr, pending *[]ast.Node) {
	l.hoistInExprEx(slot, pending, false)
}

// hoistInExprEx is the shared implementation of hoistInExprInPlace and
// hoistInTopLevelExpr. topLevel suppresses replacing *slot itself even if it
// matches isNonLeafHeldCownCall — used exactly once, for the outermost slot
// of a decl/return/statement, whose bare-call shape is already handled
// correctly without hoisting. Every recursive call below passes topLevel
// false: a nested occurrence (an argument, an operand, ...) is never exempt.
func (l *lowerer) hoistInExprEx(slot *ast.Expr, pending *[]ast.Node, topLevel bool) {
	e := *slot
	if e == nil {
		return
	}
	if !topLevel && l.isNonLeafHeldCownCall(e) {
		*slot = l.hoistCall(e, pending)
		return
	}
	switch v := e.(type) {
	case *ast.BinaryExpr:
		l.hoistInExprInPlace(&v.Left, pending)
		l.hoistInExprInPlace(&v.Right, pending)
	case *ast.UnaryExpr:
		l.hoistInExprInPlace(&v.Operand, pending)
	case *ast.CallExpr:
		for _, a := range v.Args {
			l.hoistInExprInPlace(&a.Value, pending)
		}
		if mem, ok := v.Callee.(*ast.MemberExpr); ok {
			l.hoistInExprInPlace(&mem.Object, pending)
		}
	case *ast.MemberExpr:
		l.hoistInExprInPlace(&v.Object, pending)
	case *ast.IndexExpr:
		l.hoistInExprInPlace(&v.Object, pending)
		l.hoistInExprInPlace(&v.Index, pending)
	case *ast.GroupExpr:
		l.hoistInExprInPlace(&v.Expr, pending)
	case *ast.InterpolatedStringExpr:
		// All parts are evaluated eagerly to build the string — no laziness.
		for i := range v.Parts {
			if v.Parts[i].IsExpr {
				l.hoistInExprInPlace(&v.Parts[i].Expr, pending)
			}
		}
	case *ast.ConditionalExpr:
		// Only Cond is eager. TrueCase/FalseCase are lazy branch bodies (each
		// a *ast.BocLiteral, which this switch doesn't match — left untouched
		// here and hoisted independently, in their own scope, when
		// lowerConditionalExpr/tryLowerConditional lower their Elements via
		// lowerMatchArmBody/lowerBocAsStmts).
		l.hoistInExprInPlace(&v.Cond, pending)
	case *ast.MatchExpr:
		// Only Subject is eager; each arm's body and guard are lazy — see this
		// function's doc for why arm guards specifically are still unhandled.
		l.hoistInExprInPlace(&v.Subject, pending)
	case *ast.InfixMatchExpr:
		// Only Subject is eager; Body/ElseBody are lazy branch bodies.
		l.hoistInExprInPlace(&v.Subject, pending)
	case *ast.ArrayLiteral:
		for i := range v.Elements {
			l.hoistInExprInPlace(&v.Elements[i], pending)
		}
	case *ast.DictLiteral:
		for _, entry := range v.Entries {
			l.hoistInExprInPlace(&entry.Key, pending)
			l.hoistInExprInPlace(&entry.Value, pending)
		}
	}
}

// hoistCall splices a synthetic `name : call(...)` declaration for e
// (verified by the caller to be a non-leaf held-cown call) onto *pending, and
// returns a bare Ident referencing it, for the caller to substitute in e's
// place. The name and decl exist only in this lowering pass — invisible in
// source, never seen by sema (e is untouched, so every sema.ExprType lookup
// keyed by its pointer identity keeps working regardless of which parent node
// now references it).
func (l *lowerer) hoistCall(e ast.Expr, pending *[]ast.Node) ast.Expr {
	l.hoistCounter++
	name := fmt.Sprintf("__yz_h%d", l.hoistCounter)
	*pending = append(*pending, &ast.TypedDecl{
		Name:  &ast.Ident{Name: name},
		Value: e,
	})
	return &ast.Ident{Name: name}
}

// isScalarBocCallExpr reports whether e is a boc method call whose result type
// is a built-in scalar (std.String, std.Int, etc.) and therefore returned as a
// lazy scalar rather than *Thunk[T].
// isScalarBocCallExpr reports whether e is a boc method call whose Go method
// was dethunkified to return the scalar type directly (not *Thunk[T]).
// Generic struct instance methods (GenericInstType receiver) still return
// *Thunk[T] because we cannot specialize the Go generic method signature.
func (l *lowerer) isScalarBocCallExpr(e ast.Expr) bool {
	if !l.isBocMethodCall(e) {
		return false
	}
	if l.callReceiverIsGeneric(e) {
		return false
	}
	// For GenericType receivers, use constraint interface lookup (ExprType may be Unknown).
	if c, ok := e.(*ast.CallExpr); ok {
		if mem, ok := c.Callee.(*ast.MemberExpr); ok {
			if gt, ok := l.analyzer.ExprType(mem.Object).(*sema.GenericType); ok {
				return isScalarGoType(l.genericTypeMethodReturnGoType(gt, mem.Member.Name))
			}
		}
	}
	semType := l.analyzer.ExprType(e)
	return isScalarGoType(l.goType(semType))
}

func (l *lowerer) isUnitBocCallExpr(e ast.Expr) bool {
	if !l.isBocMethodCall(e) {
		return false
	}
	if l.callReceiverIsGeneric(e) {
		return false
	}
	// For GenericType receivers, use constraint interface lookup (ExprType may be Unknown).
	if c, ok := e.(*ast.CallExpr); ok {
		if mem, ok := c.Callee.(*ast.MemberExpr); ok {
			if gt, ok := l.analyzer.ExprType(mem.Object).(*sema.GenericType); ok {
				return l.genericTypeMethodReturnGoType(gt, mem.Member.Name) == "std.Unit"
			}
		}
	}
	semType := l.analyzer.ExprType(e)
	return l.goType(semType) == "std.Unit"
}

// callReceiverIsGeneric reports whether e emits *Thunk[T] in Go and is therefore
// NOT dethunkified. Returns true for:
//   - BocDecl function calls and local-boc calls (emit std.Go → *Thunk[T])
//   - Method calls on generic inst, path-dependent, or generic-type-param receivers
//
// Returns false for receiver-method calls (unqualified foo() → self.Foo()) and
// qualified singleton method calls (counter.value()) which are dethunkified.
func (l *lowerer) callReceiverIsGeneric(e ast.Expr) bool {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if mem, ok := c.Callee.(*ast.MemberExpr); ok {
		// Qualified method call: check receiver type.
		switch objType := l.analyzer.ExprType(mem.Object).(type) {
		case *sema.GenericInstType:
			// Generic struct instance: dethunkified if the method's declared return type
			// (before type-param substitution) is a concrete scalar.
			if l.genericInstMethodReturnsScalar(objType, mem.Member.Name) {
				return false
			}
			return true
		case *sema.PathDependentType:
			// Path-dependent type (g.Node): sema resolves the call return type through
			// the bound interface, so ExprType(c) is already concrete.
			retType := l.analyzer.ExprType(c)
			if isScalarGoType(l.goType(retType)) {
				return false
			}
			return true
		case *sema.GenericType:
			// Type param with explicit/synthesized constraint: the Go interface method
			// mirrors the dethunkified signature. Check the constraint interface's method
			// return type (more reliable than ExprType, which may be Unknown for
			// synthesized constraints registered after the call was analyzed).
			if isScalarGoType(l.genericTypeMethodReturnGoType(objType, mem.Member.Name)) {
				return false
			}
			return true
		}
		return false
	}
	// Ident callee: receiver method, local boc, singleton, or standalone BocDecl.
	if id, ok := c.Callee.(*ast.Ident); ok {
		// Unqualified receiver method call (value() → self.Value()) — dethunkified.
		if l.recvMethods[id.Name] {
			return false
		}
		// Local lifted body-boc call: uses struct.Call() which is Schedule-based — dethunkified.
		if _, isBodyBoc := l.localBodyBocVars[id.Name]; isBodyBoc {
			return false
		}
		// Top-level singleton call (greeting() → Greeting.Call()) — dethunkified.
		// BocDecl: non-generic lowers to singleton (dethunkified); generic uses std.Go → *Thunk[T].
		if sym := l.analyzer.LookupInFile(id.Name); sym != nil {
			if bws, isBocDecl := sym.Node.(*ast.BocDecl); isBocDecl {
				// Generic BocDecl (identity[V](...)) → *Thunk[T], not dethunkified.
				if len(collectSigTypeParams(bws.Sig)) > 0 {
					return true
				}
				// Non-generic BocDecl singleton (accept(...)) → dethunkified.
				return false
			}
			// Plain body singleton or structured singleton without BocDecl — dethunkified.
			if _, isBoc := sym.Type.(*sema.BocType); isBoc && sym.Node != nil && sym.ParentTypeName == "" {
				return false
			}
			if st, isStruct := sym.Type.(*sema.StructType); isStruct && st.IsSingleton {
				return false
			}
		}
		// Local boc var and standalone BocDecl: emit std.Go → *Thunk[T].
	}
	// All other direct calls (BocDecl, localBocVars, generic functions) emit *Thunk[T].
	return true
}

// genericInstMethodReturnsScalar reports whether a method on a generic struct instance
// has a concrete scalar return type (before type-param substitution), meaning the
// emitted Go method returns the scalar directly (dethunkified) rather than *Thunk[T].
func (l *lowerer) genericInstMethodReturnsScalar(git *sema.GenericInstType, methodName string) bool {
	sym := l.analyzer.LookupInFile(git.Name)
	if sym == nil {
		return false
	}
	st, ok := sym.Type.(*sema.StructType)
	if !ok {
		return false
	}
	for _, f := range st.Fields {
		if f.Name == methodName {
			bt, ok := f.Type.(*sema.BocType)
			if !ok || len(bt.Returns) == 0 {
				return false
			}
			// Check the uninstantiated return type.
			return isScalarGoType(l.goType(bt.Returns[0]))
		}
	}
	return false
}

// pathDepMethodReturnGoType returns the Go type string for the return type of
// methodName on a PathDependentType receiver (e.g. g.Node). It resolves the
// bound interface of the type field and looks up the method there.
func (l *lowerer) pathDepMethodReturnGoType(pdt *sema.PathDependentType, methodName string) string {
	// Find the param's interface type. Check recvStructType fields first,
	// then fall back to file-scope lookup (for singleton body context).
	var paramInterfaceType *sema.StructType
	if l.recvStructType != nil {
		for _, f := range l.recvStructType.Fields {
			if f.Name == pdt.Param {
				if st, ok := f.Type.(*sema.StructType); ok {
					paramInterfaceType = st
				}
				break
			}
		}
	}
	// For singleton bodies where recvStructType isn't available, find the param's
	// type via the sema type of the Param identifier (e.g., ExprType of "g").
	if paramInterfaceType == nil {
		if sym := l.analyzer.LookupInFile(pdt.Param); sym != nil {
			if st, ok := sym.Type.(*sema.StructType); ok && st.IsInterface {
				paramInterfaceType = st
			}
		}
	}
	if paramInterfaceType == nil {
		return "any"
	}
	// Find the type field (e.g., "Node") and its bound.
	for _, f := range paramInterfaceType.Fields {
		if f.Name == pdt.Member && f.IsTypeField && f.Bound != nil {
			if bound, ok := f.Bound.(*sema.StructType); ok {
				for _, bf := range bound.Fields {
					if bf.Name == methodName {
						if bt, ok := bf.Type.(*sema.BocType); ok && len(bt.Returns) > 0 {
							return l.goType(bt.Returns[0])
						}
						return "std.Unit"
					}
				}
			}
		}
	}
	return "any"
}

// genericTypeMethodReturnGoType returns the Go type string for the return type of
// methodName on a GenericType receiver (type param with explicit or synthesized constraint).
// Returns "any" if the method or constraint cannot be found.
func (l *lowerer) genericTypeMethodReturnGoType(gt *sema.GenericType, methodName string) string {
	if l.recvStructType == nil {
		return "any"
	}
	constrs, ok := l.recvStructType.ExplicitConstraints[gt.Name]
	if !ok || len(constrs) == 0 {
		return "any"
	}
	for _, ifaceName := range constrs {
		sym := l.analyzer.LookupInFile(ifaceName)
		if sym == nil {
			continue
		}
		st, ok := sym.Type.(*sema.StructType)
		if !ok || !st.IsInterface {
			continue
		}
		for _, f := range st.Fields {
			if f.Name == methodName {
				bt, ok := f.Type.(*sema.BocType)
				if !ok || len(bt.Returns) == 0 {
					return "std.Unit"
				}
				return l.goType(bt.Returns[0])
			}
		}
	}
	return "any"
}

// exprRefsAny reports whether expr (recursively) references any identifier in names.
// Used to detect data dependencies between pending concurrent boc calls.
func exprRefsAny(expr ast.Expr, names map[string]bool) bool {
	if len(names) == 0 {
		return false
	}
	switch e := expr.(type) {
	case *ast.Ident:
		return names[e.Name]
	case *ast.CallExpr:
		if exprRefsAny(e.Callee, names) {
			return true
		}
		for _, arg := range e.Args {
			if exprRefsAny(arg.Value, names) {
				return true
			}
		}
	case *ast.MemberExpr:
		return exprRefsAny(e.Object, names)
	case *ast.BinaryExpr:
		return exprRefsAny(e.Left, names) || exprRefsAny(e.Right, names)
	case *ast.UnaryExpr:
		return exprRefsAny(e.Operand, names)
	case *ast.IndexExpr:
		return exprRefsAny(e.Object, names) || exprRefsAny(e.Index, names)
	case *ast.InterpolatedStringExpr:
		for _, part := range e.Parts {
			if part.IsExpr && exprRefsAny(part.Expr, names) {
				return true
			}
		}
	}
	return false
}

// isStructInstanceMethodCall reports whether e is a method call on a
// non-singleton struct instance — a cown-per-instance type whose cown will be
// acquired by ScheduleMulti, making the call a candidate for ScheduleAsSuccessor.
func (l *lowerer) isStructInstanceMethodCall(e ast.Expr) bool {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	mem, ok := c.Callee.(*ast.MemberExpr)
	if !ok {
		return false
	}
	st, isStruct := l.analyzer.ExprType(mem.Object).(*sema.StructType)
	return isStruct && !st.IsSingleton && !st.IsInterface
}

// bocDeclHeldCowns scans a BocDecl call's params to find which actual
// argument variables correspond to cown-bearing struct params. Returns a set of
// "&varName.Cown" addresses that will be held (via ScheduleMulti) when any
// closure argument to this call is invoked.
func (l *lowerer) bocDeclHeldCowns(c *ast.CallExpr) map[string]bool {
	id, ok := c.Callee.(*ast.Ident)
	if !ok {
		return nil
	}
	sym := l.analyzer.LookupInFile(id.Name)
	if sym == nil {
		return nil
	}
	bws, isBD := sym.Node.(*ast.BocDecl)
	if !isBD || bws.Sig == nil {
		return nil
	}

	// Collect named input params (same filter as lowerBocDecl).
	var inputs []*ast.BocParam
	for _, p := range bws.Sig.Params {
		if p.Variant == nil && p.Label != "" {
			inputs = append(inputs, p)
		}
	}

	held := map[string]bool{}
	for i, p := range inputs {
		if i >= len(c.Args) {
			break
		}
		ste, ok := p.Type.(*ast.SimpleTypeExpr)
		if !ok {
			continue
		}
		typeSym := l.analyzer.LookupInFile(ste.Name)
		if typeSym == nil {
			continue
		}
		st, isStruct := typeSym.Type.(*sema.StructType)
		if !isStruct || st.IsSingleton || st.IsInterface {
			continue
		}
		// The actual arg's cown will be held when any closure arg is called.
		argIdent, ok := c.Args[i].Value.(*ast.Ident)
		if !ok {
			continue
		}
		held["&"+argIdent.Name+".Cown"] = true
	}
	return held
}

// trySyncExpr checks whether e is a method call on a variable whose cown is in
// closureHeldCowns. If yes, returns a MethodCall node using the sync body name
// (lowercase first letter of the exported Go name) so the codegen emits a direct
// sync call — no cown acquisition, no Force(). Returns nil when not applicable.
func (l *lowerer) trySyncExpr(e ast.Expr) Expr {
	if l.closureHeldCowns == nil {
		return nil
	}
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	mem, ok := c.Callee.(*ast.MemberExpr)
	if !ok {
		return nil
	}
	recvIdent, ok := mem.Object.(*ast.Ident)
	if !ok {
		return nil
	}
	if !l.closureHeldCowns["&"+recvIdent.Name+".Cown"] {
		return nil
	}
	// Verify the receiver is a cown-bearing struct instance.
	st, isStruct := l.analyzer.ExprType(mem.Object).(*sema.StructType)
	if !isStruct || st.IsSingleton || st.IsInterface {
		return nil
	}
	// Derive the sync body method name: lowercase first letter of exported Go name.
	exportedName := lowerMethodName(mem.Member.Name)
	syncName := strings.ToLower(exportedName[:1]) + exportedName[1:]
	recv := l.lowerExpr(mem.Object)
	var args []Expr
	for _, arg := range c.Args {
		args = append(args, l.lowerExpr(arg.Value))
	}
	return &MethodCall{Recv: recv, Method: syncName, Args: args}
}

// lowerExprForced lowers e and wraps the result in ForceExpr when e is a boc
// method call that must be materialized at the call site.
// - Non-scalar boc calls return *Thunk[T] — always ForceExpr.
// - Unit scalar boc calls: ForceExpr{IsScalar:true} so codegen emits .Await().
// - Non-Unit scalar boc calls: returned directly (caller forces via GoX()).
func (l *lowerer) lowerExprForced(e ast.Expr) Expr {
	expr := l.lowerExpr(e)
	if !l.isBocMethodCall(e) {
		return expr
	}
	if !l.isScalarBocCallExpr(e) {
		return &ForceExpr{Thunk: expr}
	}
	if l.isUnitBocCallExpr(e) {
		return &ForceExpr{Thunk: expr, IsScalar: true}
	}
	return expr
}

// lowerExprOrSpawn lowers e for statement position. When bocGroupCtx is set and
// e is a boc call, it registers the call as a SpawnExpr on the active BocGroup.
// Unit scalar boc calls are awaited immediately when no BocGroup is active.
// Non-Unit scalar boc calls are emitted directly (caller forces via GoX()).
func (l *lowerer) lowerExprOrSpawn(e ast.Expr) Expr {
	expr := l.lowerExpr(e)
	if !l.isBocMethodCall(e) {
		return expr
	}
	isScalar := l.isScalarBocCallExpr(e)
	if isScalar {
		if l.bocGroupCtx != "" {
			return &SpawnExpr{GroupVar: l.bocGroupCtx, Thunk: expr, IsScalar: true}
		}
		if l.isUnitBocCallExpr(e) {
			return &ForceExpr{Thunk: expr, IsScalar: true}
		}
		return expr
	}
	if l.bocGroupCtx != "" {
		return &SpawnExpr{GroupVar: l.bocGroupCtx, Thunk: expr}
	}
	return &ForceExpr{Thunk: expr}
}


// bodyHasBocCallsInStmtPos reports whether any element in elems is a
// statement-position boc call — either a direct boc call (non-last), a
// conditional/match whose branches contain boc calls, or a last element that
// is a method call on a cown-bearing struct instance (requires ScheduleAsSuccessor).
//
// resultType is the enclosing boc's declared result type. A last-element
// conditional whose result type isn't std.Unit is lowered as a value-returning
// IIFE (see the isConditional gate in lowerBocBody), not as a stmt-position
// IfStmt with spawned branches — so its branch calls are ordinary synchronous
// calls inside the IIFE, not BocGroup spawns, and must not be counted here.
// Miscounting them creates an unused bgVar and, worse, a dangling WaitStmt
// appended after the branch's terminal ReturnStmt (YZC-0106).
func (l *lowerer) bodyHasBocCallsInStmtPos(elems []ast.Node, resultType string) bool {
	for i, elem := range elems {
		// ShortDecl and TypedDecl are statement nodes, not expressions; check them directly.
		if sd, ok := elem.(*ast.ShortDecl); ok {
			if len(sd.Names) == 1 && len(sd.Values) == 1 && l.isBocMethodCall(sd.Values[0]) {
				return true
			}
			continue
		}
		if td, ok := elem.(*ast.TypedDecl); ok {
			if td.Value != nil && l.isBocMethodCall(td.Value) {
				return true
			}
			continue
		}
		e, ok := elem.(ast.Expr)
		if !ok {
			continue
		}
		isLast := i == len(elems)-1
		if !isLast && l.isBocMethodCall(e) {
			return true
		}
		if isLast && l.isStructInstanceMethodCall(e) {
			return true
		}
		if cond, ok := e.(*ast.ConditionalExpr); ok {
			if isLast && resultType != "std.Unit" {
				continue
			}
			if l.branchSliceHasBocCalls(branchElements(cond.TrueCase)) {
				return true
			}
			if l.branchSliceHasBocCalls(branchElements(cond.FalseCase)) {
				return true
			}
		}
	}
	return false
}

// branchSliceHasBocCalls reports whether any element in a branch body is a boc
// call (all positions in branch bodies are statement-position).
func (l *lowerer) branchSliceHasBocCalls(elems []ast.Node) bool {
	for _, elem := range elems {
		e, ok := elem.(ast.Expr)
		if !ok {
			continue
		}
		if l.isBocMethodCall(e) {
			return true
		}
		if cond, ok := e.(*ast.ConditionalExpr); ok {
			if l.branchSliceHasBocCalls(branchElements(cond.TrueCase)) {
				return true
			}
			if l.branchSliceHasBocCalls(branchElements(cond.FalseCase)) {
				return true
			}
		}
	}
	return false
}

// branchElements returns the element slice for a boc literal branch expression,
// or wraps a single non-boc expression in a slice.
func branchElements(e ast.Expr) []ast.Node {
	if b, ok := e.(*ast.BocLiteral); ok {
		return b.Elements
	}
	if e == nil {
		return nil
	}
	return []ast.Node{e}
}

// isSingletonBoc reports whether expr is an Ident that refers to a
// singleton boc (a lowercase boc defined at file scope).
func (l *lowerer) isSingletonBoc(expr Expr) bool {
	id, ok := expr.(*Ident)
	if !ok {
		return false
	}
	sym := l.analyzer.LookupInFile(id.Name)
	if sym == nil {
		return false
	}
	if _, isBoc := sym.Type.(*sema.BocType); isBoc {
		return true
	}
	if st, isStruct := sym.Type.(*sema.StructType); isStruct && st.IsSingleton {
		return true
	}
	return false
}

// tryLowerConditional detects a ConditionalExpr or a one-armed `cond ? {body}`
// BinaryExpr and lowers it to an IfStmt. Returns (stmt, true) on match.
func (l *lowerer) tryLowerConditional(e ast.Expr) (Stmt, bool) {
	var condExpr Expr
	var condAST ast.Expr
	var trueCase, falseCase ast.Expr

	switch c := e.(type) {
	case *ast.ConditionalExpr:
		condAST = c.Cond
		trueCase = c.TrueCase
		falseCase = c.FalseCase
	case *ast.BinaryExpr:
		if c.Op != "?" {
			return nil, false
		}
		// `cond ? { body }` with no false branch.
		condAST = c.Left
		trueCase = c.Right
		falseCase = nil
	default:
		return nil, false
	}

	condExpr = l.lowerExpr(condAST)

	var thenStmts, elseStmts []Stmt
	if b, ok := trueCase.(*ast.BocLiteral); ok {
		thenStmts = l.lowerBocAsStmts(b)
	} else {
		thenStmts = []Stmt{&ExprStmt{Expr: l.lowerExpr(trueCase)}}
	}
	if falseCase != nil {
		if b, ok := falseCase.(*ast.BocLiteral); ok {
			elseStmts = l.lowerBocAsStmts(b)
		} else {
			elseStmts = []Stmt{&ExprStmt{Expr: l.lowerExpr(falseCase)}}
		}
	}
	return &IfStmt{Cond: condExpr, Then: thenStmts, Else: elseStmts}, true
}

// lowerConditionalExpr lowers a ConditionalExpr used in expression position
// as an immediately-invoked closure (IIFE) with an if/else inside.
func (l *lowerer) lowerConditionalExpr(cond *ast.ConditionalExpr) Expr {
	// YZC-0105: the whole ConditionalExpr's sema type — not the true-case
	// boc's own type — is already unwrapped to the branch's return value by
	// Analyzer.analyzeExpr's *ast.ConditionalExpr case ("the ? operator calls
	// the branch; the result is the branch's return value, not the branch boc
	// itself"). The true-case boc literal itself is typed as *sema.BocLiteralType,
	// never *sema.BocType, so checking for *sema.BocType here always missed and
	// silently defaulted to std.Unit, mirroring lowerMatchExpr's approach instead.
	resultType := l.goType(l.analyzer.ExprType(cond))

	condExpr := l.lowerExpr(cond.Cond)

	var trueBody []Stmt
	if tc, ok := cond.TrueCase.(*ast.BocLiteral); ok {
		trueBody = l.lowerMatchArmBody(tc.Elements, resultType)
	}

	var falseBody []Stmt
	if fc, ok := cond.FalseCase.(*ast.BocLiteral); ok {
		falseBody = l.lowerMatchArmBody(fc.Elements, resultType)
	}

	return &MatchExpr{
		ResultType: resultType,
		Arms: []*MatchArm{
			{Cond: condExpr, Body: trueBody},
			{Cond: nil, Body: falseBody},
		},
	}
}

// ---------------------------------------------------------------------------
// Match expression lowering
// ---------------------------------------------------------------------------

// lowerMatchExpr lowers a MatchExpr for expression position (IIFE).
func (l *lowerer) lowerMatchExpr(m *ast.MatchExpr) Expr {
	// Discriminant match in expression position → SwitchExpr IIFE.
	if m.Subject != nil {
		if sw, ok := l.tryLowerDiscriminantMatchExpr(m); ok {
			return sw
		}
	}

	semType := l.analyzer.ExprType(m)
	resultType := l.goType(semType)

	var arms []*MatchArm
	for _, arm := range m.Arms {
		var cond Expr
		if arm.Condition != nil {
			cond = l.lowerExpr(arm.Condition)
		}
		body := l.lowerMatchArmBody(arm.Body, resultType)
		arms = append(arms, &MatchArm{Cond: cond, Body: body})
	}
	return &MatchExpr{ResultType: resultType, Arms: arms}
}

// tryLowerMatch detects a MatchExpr or InfixMatchExpr and lowers it to a statement.
// Discriminant match (Subject != nil) → SwitchStmt.
// Condition match (Subject == nil) → IfStmt chain.
func (l *lowerer) tryLowerMatch(e ast.Expr) (Stmt, bool) {
	if im, ok := e.(*ast.InfixMatchExpr); ok {
		return l.lowerInfixMatchStmt(im)
	}
	m, ok := e.(*ast.MatchExpr)
	if !ok {
		return nil, false
	}
	if len(m.Arms) == 0 {
		return nil, false
	}

	// Discriminant match: `match expr { Variant => body }`
	if m.Subject != nil {
		if sw, ok := l.tryLowerDiscriminantMatch(m); ok {
			return sw, true
		}
	}

	// Build chain from last arm to first.
	var pendingElse []Stmt // else body for the arm above
	var topIf *IfStmt
	for i := len(m.Arms) - 1; i >= 0; i-- {
		arm := m.Arms[i]
		body := l.lowerElementStmts(arm.Body)
		if arm.Condition == nil {
			// Default arm — becomes the else body of the arm above.
			pendingElse = body
		} else {
			cond := l.lowerExpr(arm.Condition)
			st := &IfStmt{Cond: cond, Then: body, Else: pendingElse}
			pendingElse = []Stmt{st}
			topIf = st
		}
	}
	if topIf == nil {
		// All arms were default — just emit the body as statements directly.
		// Wrap in a trivially true if so we still return a Stmt.
		return &IfStmt{Cond: &BoolLit{Val: true}, Then: pendingElse}, true
	}
	return topIf, true
}

// ---------------------------------------------------------------------------
// Discriminant (variant) match lowering
// ---------------------------------------------------------------------------

// tryLowerDiscriminantMatch lowers `match subject { Variant => body }` to
// a SwitchStmt. Returns (stmt, true) when all arms have TYPE_IDENT conditions
// and the subject is a variant struct type.
func (l *lowerer) tryLowerDiscriminantMatch(m *ast.MatchExpr) (Stmt, bool) {
	typeName, ok := l.variantDiscriminantType(m.Subject)
	if !ok {
		return nil, false
	}
	isOpt := l.isOptionSubject(m.Subject)
	subject := l.lowerExpr(m.Subject)
	sw := &SwitchStmt{Subject: subject, TypeName: typeName}
	if isOpt {
		sw.FieldName = "Variant"
	}
	for _, arm := range m.Arms {
		body := l.lowerElementStmts(arm.Body)
		if arm.Condition == nil {
			// Default arm (no `=>`) — emitted as Go's `default:` case.
			sw.Cases = append(sw.Cases, &SwitchCase{Body: body, IsDefault: true})
			continue
		}
		variantName, ok := l.armVariantName(arm)
		if !ok {
			return nil, false
		}
		var constName string
		if isOpt {
			constName = optionConstName(variantName)
		} else {
			constName = "_" + l.variantStructName(m.Subject) + variantName
		}
		sw.Cases = append(sw.Cases, &SwitchCase{ConstName: constName, Body: body})
	}
	return sw, true
}

// tryLowerDiscriminantMatchExpr lowers discriminant match in expression position.
func (l *lowerer) tryLowerDiscriminantMatchExpr(m *ast.MatchExpr) (Expr, bool) {
	typeName, ok := l.variantDiscriminantType(m.Subject)
	if !ok {
		return nil, false
	}
	isOpt := l.isOptionSubject(m.Subject)
	subject := l.lowerExpr(m.Subject)
	semType := l.analyzer.ExprType(m)
	resultType := l.goType(semType)
	sw := &SwitchExpr{Subject: subject, ResultType: resultType}
	_ = typeName
	if isOpt {
		sw.FieldName = "Variant"
	}
	for _, arm := range m.Arms {
		body := l.lowerMatchArmBody(arm.Body, resultType)
		if arm.Condition == nil {
			// Default arm (no `=>`) — emitted as Go's `default:` case.
			sw.Cases = append(sw.Cases, &SwitchCase{Body: body, IsDefault: true})
			continue
		}
		variantName, ok := l.armVariantName(arm)
		if !ok {
			return nil, false
		}
		var constName string
		if isOpt {
			constName = optionConstName(variantName)
		} else {
			constName = "_" + l.variantStructName(m.Subject) + variantName
		}
		sw.Cases = append(sw.Cases, &SwitchCase{ConstName: constName, Body: body})
	}
	return sw, true
}

// variantDiscriminantType returns the Go discriminant type name for the subject
// expression (e.g. "_PetVariant") if the subject is a variant struct, else "".
func (l *lowerer) variantDiscriminantType(subject ast.Expr) (string, bool) {
	if _, ok := l.analyzer.ExprType(subject).(*sema.OptionType); ok {
		return "std.OptionVariant", true
	}
	st := l.resolveVariantStruct(subject)
	if st == nil {
		return "", false
	}
	return "_" + st.Name + "Variant", true
}

// isOptionSubject reports whether subject has the built-in OptionType.
func (l *lowerer) isOptionSubject(subject ast.Expr) bool {
	_, ok := l.analyzer.ExprType(subject).(*sema.OptionType)
	return ok
}

// optionConstName maps a variant name (Some/None) to the std const name.
func optionConstName(variantName string) string {
	return "std.Option" + variantName
}

// variantStructName returns the struct name from a subject expression.
func (l *lowerer) variantStructName(subject ast.Expr) string {
	st := l.resolveVariantStruct(subject)
	if st != nil {
		return st.Name
	}
	return ""
}

// resolveVariantStruct returns the StructType for a variant expression,
// resolving through GenericInstType when needed (e.g. Option[String] → Option).
func (l *lowerer) resolveVariantStruct(subject ast.Expr) *sema.StructType {
	semType := l.analyzer.ExprType(subject)
	if st, ok := semType.(*sema.StructType); ok && st.IsVariant && st.Name != "" {
		return st
	}
	if git, ok := semType.(*sema.GenericInstType); ok {
		if sym := l.analyzer.LookupInFile(git.Name); sym != nil {
			if st, ok := sym.Type.(*sema.StructType); ok && st.IsVariant {
				return st
			}
		}
	}
	return nil
}

// armVariantName extracts the variant name from a match arm condition.
// The condition must be a TYPE_IDENT (e.g. Cat, Dog).
func (l *lowerer) armVariantName(arm *ast.ConditionalBoc) (string, bool) {
	if arm.Condition == nil {
		return "", false
	}
	id, ok := arm.Condition.(*ast.Ident)
	if !ok {
		return "", false
	}
	if id.TokType != token.TYPE_IDENT {
		return "", false
	}
	return id.Name, true
}

// ---------------------------------------------------------------------------
// Infix match lowering  (YZC-0063)
// ---------------------------------------------------------------------------

// variantTestExpr builds a VariantTestExpr for `subject match Constructor`.
func (l *lowerer) variantTestExpr(subject ast.Expr, constructorName string) *VariantTestExpr {
	if l.isOptionSubject(subject) {
		return &VariantTestExpr{
			Subject:   l.lowerExpr(subject),
			ConstName: optionConstName(constructorName),
			FieldName: "Variant",
		}
	}
	typeName := l.variantStructName(subject)
	return &VariantTestExpr{
		Subject:   l.lowerExpr(subject),
		ConstName: "_" + typeName + constructorName,
	}
}

// lowerInfixMatchStmt lowers `p match C => { body }` in statement position.
// Bool form (`p match C` with no body) is a no-op as a statement.
func (l *lowerer) lowerInfixMatchStmt(m *ast.InfixMatchExpr) (Stmt, bool) {
	if m.Body == nil {
		return nil, false // bool form in statement position — discard
	}
	cond := l.variantTestExpr(m.Subject, m.Constructor.Name)
	then := l.lowerElementStmts(m.Body.Elements)
	var els []Stmt
	if m.ElseBody != nil {
		els = l.lowerElementStmts(m.ElseBody.Elements)
	}
	return &IfStmt{Cond: cond, Then: then, Else: els}, true
}

// lowerInfixMatchExpr lowers `p match C` (bool) or `p match C => { body }`
// (IIFE) in expression position.
func (l *lowerer) lowerInfixMatchExpr(m *ast.InfixMatchExpr) Expr {
	test := l.variantTestExpr(m.Subject, m.Constructor.Name)
	if m.Body == nil {
		return test // bool form — the VariantTestExpr itself is the expression
	}
	semType := l.analyzer.ExprType(m)
	resultType := l.goType(semType)
	bodyStmts := l.lowerMatchArmBody(m.Body.Elements, resultType)
	arms := []*MatchArm{{Cond: test, Body: bodyStmts}}
	if m.ElseBody != nil {
		elseStmts := l.lowerMatchArmBody(m.ElseBody.Elements, resultType)
		arms = append(arms, &MatchArm{Cond: nil, Body: elseStmts})
	}
	return &MatchExpr{ResultType: resultType, Arms: arms}
}

// lowerMatchArmBody lowers a match arm's body elements for expression-position
// match (IIFE). The last expression becomes a ReturnStmt.
func (l *lowerer) lowerMatchArmBody(elements []ast.Node, resultType string) []Stmt {
	var stmts []Stmt
	for i, elem := range elements {
		isLast := i == len(elements)-1
		switch e := elem.(type) {
		case *ast.Assignment:
			stmts = append(stmts, l.lowerAssignment(e))
		case *ast.ShortDecl:
			stmts = append(stmts, l.lowerBodyShortDecl(e, isLast, resultType)...)
		case *ast.ReturnStmt:
			var val Expr
			if e.Value != nil {
				val = l.lowerExpr(e.Value)
			}
			stmts = append(stmts, &ReturnStmt{Value: val})
		case ast.Expr:
			// A one-armed ternary (`cond ? { body }`, no `, {}` false case) has no
			// value for its false branch, so it can't go through the general
			// BinaryExpr lowering (which emits Qm(trueCase, falseCase) — with no
			// false case AST node to lower, that path silently emits a one-arg
			// Qm call, a mismatch only `go build` catches. Mirrors the same guard
			// in lowerBocBody (YZC-0105): route it through tryLowerConditional's
			// else-less IfStmt instead, whenever it isn't required to produce a
			// value (not last, or the arm itself returns std.Unit).
			isOneArmedTernary := false
			if be, ok := e.(*ast.BinaryExpr); ok && be.Op == "?" {
				isOneArmedTernary = true
			}
			if isOneArmedTernary && (!isLast || resultType == "std.Unit") {
				is, _ := l.tryLowerConditional(e)
				stmts = append(stmts, is)
				if isLast {
					stmts = append(stmts, &ReturnStmt{Value: &UnitLit{}})
				}
				continue
			}
			expr := l.lowerExprForced(e)
			if isLast {
				stmts = append(stmts, &ReturnStmt{Value: expr})
			} else {
				stmts = append(stmts, &ExprStmt{Expr: expr})
			}
		}
	}
	if len(stmts) == 0 || !isReturnStmt(stmts[len(stmts)-1]) {
		stmts = append(stmts, &ReturnStmt{Value: &UnitLit{}})
	}
	return stmts
}

// lowerElementStmts lowers a slice of AST nodes as flat statements with no
// return-wrapping. Used for match arm bodies and conditional branch bodies.
// trySyncExpr is applied when closureHeldCowns is non-nil (inside ScheduleMulti).
func (l *lowerer) lowerElementStmts(elements []ast.Node) []Stmt {
	var stmts []Stmt
	for _, elem := range elements {
		switch e := elem.(type) {
		case *ast.Assignment:
			stmts = append(stmts, l.lowerAssignment(e))
		case *ast.ShortDecl:
			stmts = append(stmts, l.lowerBodyShortDecl(e, false, "std.Unit")...)
		case ast.Expr:
			if is, ok := l.tryLowerConditional(e); ok {
				stmts = append(stmts, is)
			} else if ms, ok := l.tryLowerMatch(e); ok {
				stmts = append(stmts, ms)
			} else if synced := l.trySyncExpr(e); synced != nil {
				stmts = append(stmts, &ExprStmt{Expr: synced})
			} else {
				stmts = append(stmts, &ExprStmt{Expr: l.lowerExprOrSpawn(e)})
			}
		}
	}
	return stmts
}

// lowerBocAsStmts lowers boc literal elements as flat statements.
func (l *lowerer) lowerBocAsStmts(b *ast.BocLiteral) []Stmt {
	return l.lowerElementStmts(b.Elements)
}

// lowerBuiltinCall emits a direct std.Xxx(...) call.
// For while: the boc arguments are emitted as closures, not thunks.
// For print/info: arguments are passed directly (thunks are force-materialized if needed).
func (l *lowerer) lowerBuiltinCall(goName string, c *ast.CallExpr) Expr {
	var args []Expr
	for _, arg := range c.Args {
		val := arg.Value
		if _, isBoc := val.(*ast.BocLiteral); isBoc {
			// Boc literal arg to a builtin → closure (not a goroutine-thunk).
			args = append(args, l.lowerExpr(val))
		} else {
			args = append(args, l.lowerExprForced(val))
		}
	}
	return &FuncCall{Func: &Ident{Name: goName}, Args: args}
}

func (l *lowerer) lowerBocLitExpr(b *ast.BocLiteral) Expr {
	st, ok := l.analyzer.ExprType(b).(*sema.BocLiteralType)
	if !ok {
		// Invariant 1 (YZC-0080): every BocLiteral node must be stamped with
		// BocLiteralType by sema. Reaching here means a stamp was missed.
		panic(fmt.Sprintf("lowerBocLitExpr: BocLiteral missing BocLiteralType stamp (got %T)", l.analyzer.ExprType(b)))
	}
	// Use-site dispatch: if any field has BocType (method body), emit as anonymous
	// struct; otherwise emit as closure using the derived interface for params.
	for _, f := range st.Fields {
		if _, isBoc := f.Type.(*sema.BocType); isBoc {
			return l.lowerAnonBocLit(b)
		}
	}
	iface := st.DeriveInterface()
	var params []*ParamSpec
	for _, p := range iface.Params {
		params = append(params, &ParamSpec{Name: p.Label, Type: l.goType(p.Type)})
	}
	resultType := "std.Unit"
	if len(iface.Returns) > 0 {
		resultType = l.goType(iface.Returns[0])
	}
	body := l.lowerClosureBody(b.Elements, resultType)
	return &ClosureExpr{Params: params, ResultType: resultType, Body: body}
}

// lowerAnonBocLit lowers an anonymous boc literal with inner methods
// (e.g. `{ describe: { "a boc" } }`) into an anonymous Go struct type.
// A unique `_anonBocN` struct is emitted; the call site receives `&_anonBocN{}`.
func (l *lowerer) lowerAnonBocLit(b *ast.BocLiteral) Expr {
	name := fmt.Sprintf("_anonBoc%d", l.anonBocCount)
	l.anonBocCount++

	sd := &StructDecl{Name: name, NoConstructor: true}

	for _, elem := range b.Elements {
		switch e := elem.(type) {
		case *ast.ShortDecl:
			if len(e.Names) == 1 && len(e.Values) == 1 {
				inner, isInnerBoc := e.Values[0].(*ast.BocLiteral)
				if isInnerBoc {
					bocSemType := l.analyzer.ExprType(e)
					m := l.lowerMethod(e.Names[0].Name, "*"+name, inner, map[string]bool{}, bocSemType)
					sd.Methods = append(sd.Methods, m)
				}
			}
		case *ast.BocDecl:
			if e.Body != nil {
				m := l.lowerBocDeclAsMethod(e, "*"+name, map[string]bool{})
				sd.Methods = append(sd.Methods, m)
			}
		}
	}

	l.anonDecls = append(l.anonDecls, sd)
	return &NewStructExpr{TypeName: name}
}

// lowerClosureBody lowers boc elements as a synchronous closure body.
// Unlike lowerBocBody, it does NOT wrap in a ThunkExpr.
// TypedDecl with nil Value (params) are skipped — already captured in ClosureExpr.Params.
func (l *lowerer) lowerClosureBody(elements []ast.Node, resultType string) []Stmt {
	// Closures have their own scope; they don't inherit the enclosing BocGroup.
	prevBocGroupCtx := l.bocGroupCtx
	l.bocGroupCtx = ""
	defer func() { l.bocGroupCtx = prevBocGroupCtx }()

	var stmts []Stmt
	for i, elem := range elements {
		isLast := i == len(elements)-1
		switch e := elem.(type) {
		case *ast.TypedDecl:
			if e.Value == nil {
				continue // param — already in ClosureExpr.Params
			}
			expr := l.lowerExpr(e.Value)
			if l.isBocMethodCall(e.Value) {
				goType := l.goType(l.analyzer.ExprType(e.Value))
				bgVar := "_bgs_" + e.Name.Name
				isScalar := l.isScalarBocCallExpr(e.Value)
				stmts = append(stmts,
					&DeclStmt{Name: e.Name.Name, Type: goType},
					&DeclStmt{Name: bgVar, Init: &NewGroupExpr{}},
					&ExprStmt{Expr: &SpawnExpr{GroupVar: bgVar, StoreVar: e.Name.Name, IsScalar: isScalar, Thunk: expr}},
					&WaitStmt{GroupVar: bgVar},
				)
			} else {
				stmts = append(stmts, &DeclStmt{Name: e.Name.Name, Init: expr})
			}
		case *ast.ShortDecl:
			stmts = append(stmts, l.lowerBodyShortDecl(e, isLast, resultType)...)
		case *ast.Assignment:
			stmts = append(stmts, l.lowerAssignment(e))
		case *ast.ReturnStmt:
			var val Expr
			if e.Value != nil {
				val = l.lowerExpr(e.Value)
			}
			stmts = append(stmts, &ReturnStmt{Value: val})
		case ast.Expr:
			if is, ok := l.tryLowerConditional(e); ok {
				stmts = append(stmts, is)
				if isLast {
					stmts = append(stmts, &ReturnStmt{Value: &UnitLit{}})
				}
			} else if isLast {
				// If this is a method call on a held-cown receiver, emit the sync
				// body directly (no cown acquisition) to avoid a deadlock when the
				// closure is called while the cown is held by the caller's ScheduleMulti.
				if synced := l.trySyncExpr(e); synced != nil {
					stmts = append(stmts, &ReturnStmt{Value: synced})
				} else {
					stmts = append(stmts, &ReturnStmt{Value: l.lowerExprForced(e)})
				}
			} else {
				if ms, ok := l.tryLowerMatch(e); ok {
					stmts = append(stmts, ms)
				} else if synced := l.trySyncExpr(e); synced != nil {
					stmts = append(stmts, &ExprStmt{Expr: synced})
				} else {
					stmts = append(stmts, &ExprStmt{Expr: l.lowerExprForced(e)})
				}
			}
		}
	}
	if len(stmts) == 0 || !isReturnStmt(stmts[len(stmts)-1]) {
		stmts = append(stmts, &ReturnStmt{Value: &UnitLit{}})
	}
	return stmts
}

// lowerInterpString lowers an InterpolatedStringExpr to a chain of Plus calls.
// Backtick parts (IsDebug=true): use std.StringifyRepr — homoiconic dump (YZC-0020).
// Dollar-brace parts (IsDebug=false): call to_str() — sema guarantees the method exists.
func (l *lowerer) lowerInterpString(e *ast.InterpolatedStringExpr) Expr {
	var result Expr
	for _, part := range e.Parts {
		var node Expr
		if part.IsExpr {
			inner := l.lowerExprForced(part.Expr)
			if part.IsDebug {
				// Backtick form: homoiconic dump (YZC-0020).
				// Special case: bare type name (e.g. `Shape`) — emit compile-time signature.
				if id, ok := part.Expr.(*ast.Ident); ok {
					sym := l.analyzer.LookupInFile(id.Name)
					if sym != nil {
						if st, isStruct := sym.Type.(*sema.StructType); isStruct && !st.IsSingleton {
							// Emit std.NewString("Name #(...)") with a raw Go string literal.
							node = &FuncCall{
								Func: &Ident{Name: "std.NewString"},
								Args: []Expr{&Ident{Name: fmt.Sprintf("%q", sema.TypeSignature(st))}},
							}
						}
					}
				}
				if node == nil {
					node = &FuncCall{
						Func: &Ident{Name: "std.NewString"},
						Args: []Expr{&FuncCall{
							Func: &Ident{Name: "std.StringifyRepr"},
							Args: []Expr{inner},
						}},
					}
				}
			} else {
				// Dollar-brace form: call to_str() — sema ensures it exists.
				// YZC-0008: this MethodCall is built by hand, bypassing
				// lowerCall/isBocMethodCall entirely, so a held-cown receiver
				// here is invisible to Part A's check there — check directly
				// and call the sync body (toStr) instead of the async ToStr().
				toStrMethod := "ToStr"
				if recvIdent, ok := part.Expr.(*ast.Ident); ok {
					if l.closureHeldCowns["&"+recvIdent.Name+".Cown"] {
						if st, isStruct := l.analyzer.ExprType(part.Expr).(*sema.StructType); isStruct && !st.IsSingleton && !st.IsInterface {
							toStrMethod = "toStr"
						}
					}
				}
				toStrCall := &MethodCall{Recv: inner, Method: toStrMethod}
				// Builtin types and Option return std.String directly.
				// Concrete struct/generic-inst/boc types: ToStr() is dethunkified (returns std.String).
				// Generic type params and path-dependent types still return *Thunk[String].
				exprType := l.analyzer.ExprType(part.Expr)
				_, isBuiltin := exprType.(*sema.BuiltinType)
				_, isOption := exprType.(*sema.OptionType)
				_, isStruct := exprType.(*sema.StructType)
				_, isGenInst := exprType.(*sema.GenericInstType)
				_, isBocT := exprType.(*sema.BocType)
				if isBuiltin || isOption || isStruct || isGenInst || isBocT {
					node = toStrCall
				} else {
					node = &ForceExpr{Thunk: toStrCall}
				}
			}
		} else {
			node = &StringLit{Val: unquoteString(`"` + part.Text + `"`)}
		}
		if result == nil {
			result = node
		} else {
			result = &MethodCall{Recv: result, Method: "Plus", Args: []Expr{node}}
		}
	}
	if result == nil {
		result = &StringLit{Val: ""}
	}
	return result
}

func (l *lowerer) lowerArrayLit(arr *ast.ArrayLiteral) Expr {
	// Emit std.NewArray(elem0, elem1, ...) — represented as FuncCall.
	var args []Expr
	for _, el := range arr.Elements {
		args = append(args, l.lowerExpr(el))
	}
	fn := "std.NewArray"
	if len(args) == 0 {
		// Empty form `[T]()` / `[]`: Go cannot infer T without elements,
		// so emit an explicit type argument (mirrors lowerDictLit).
		elemType := "any"
		if at, ok := l.analyzer.ExprType(arr).(*sema.ArrayType); ok {
			elemType = l.goType(at.Elem)
		} else if arr.ElemType != nil {
			elemType = l.goTypeFromTypeExpr(arr.ElemType)
		}
		fn = "std.NewArray[" + elemType + "]"
	}
	return &FuncCall{
		Func: &Ident{Name: fn},
		Args: args,
	}
}

func (l *lowerer) lowerDictLit(d *ast.DictLiteral) Expr {
	// Determine key and value Go types from the sema type.
	keyType, valType := "any", "any"
	if dt, ok := l.analyzer.ExprType(d).(*sema.DictType); ok {
		keyType = l.goType(dt.Key)
		valType = l.goType(dt.Val)
	} else if d.KeyType != nil {
		// Empty-type form [K:V]() — use the explicit type expressions.
		keyType = l.goTypeFromTypeExpr(d.KeyType)
		valType = l.goTypeFromTypeExpr(d.ValType)
	}

	// Base: std.NewDict[K, V]()
	var result Expr = &FuncCall{
		Func: &Ident{Name: "std.NewDict[" + keyType + ", " + valType + "]"},
	}

	// Chain .Set(k, v) for each entry.
	for _, entry := range d.Entries {
		result = &MethodCall{
			Recv:   result,
			Method: "Set",
			Args:   []Expr{l.lowerExpr(entry.Key), l.lowerExpr(entry.Value)},
		}
	}
	return result
}

// ---------------------------------------------------------------------------
// Receiver context helpers
// ---------------------------------------------------------------------------

type receiverState struct {
	name       string
	fields     map[string]bool
	structType *sema.StructType
	methodBody *ast.BocLiteral
}

// setReceiver enters a new receiver context. It clears methodBody: callers
// that lower a method body set it afterwards.
func (l *lowerer) setReceiver(name string, fields map[string]bool) receiverState {
	prev := receiverState{name: l.recvName, fields: l.recvFields, structType: l.recvStructType, methodBody: l.methodBody}
	l.recvName = name
	l.recvFields = fields
	l.methodBody = nil
	return prev
}

func (l *lowerer) restoreReceiver(prev receiverState) {
	l.recvName = prev.name
	l.recvFields = prev.fields
	l.recvStructType = prev.structType
	l.methodBody = prev.methodBody
}

// ---------------------------------------------------------------------------
// Generic type-param helpers
// ---------------------------------------------------------------------------

// sigParams builds the Go parameter list for a BocDecl (shorthand or method form).
// It uses sema BocType for ordering and filtering (handles shortdecl/default params
// that have no explicit AST type), but prefers AST type expressions when they carry
// generic TypeArgs (e.g. Option(V) → *Option[V]).
func (l *lowerer) sigParams(sig *ast.BocTypeExpr, bt *sema.BocType) []*ParamSpec {
	// Index AST params by label for fast lookup.
	astParamByLabel := map[string]ast.TypeExpr{}
	if sig != nil {
		for _, p := range sig.Params {
			if p.Label != "" && p.Type != nil {
				astParamByLabel[p.Label] = p.Type
			}
		}
	}
	var params []*ParamSpec
	if bt != nil {
		for _, p := range bt.Params {
			if p.IsReturn || p.Label == "" {
				continue
			}
			// YZC-0074: for PathDependentType params (e.g. node g.Node), resolve the
			// Go type via the formal BocType params — goTypeFromTypeExpr can't find
			// function-level param `g` because it's not a file-level symbol.
			if pdt, ok := p.Type.(*sema.PathDependentType); ok {
				goTyp := l.resolvePDTGoType(pdt, bt)
				params = append(params, &ParamSpec{Name: p.Label, Type: goTyp})
				continue
			}
			goTyp := l.goType(p.Type) // default: sema-resolved type
			if astTE, ok := astParamByLabel[p.Label]; ok {
				goTyp = l.goTypeFromTypeExpr(astTE) // prefer AST (preserves TypeArgs)
			}
			params = append(params, &ParamSpec{Name: p.Label, Type: goTyp})
		}
	}
	return params
}

// resolvePDTGoType returns the Go type string for a PathDependentType parameter
// (e.g. node g.Node) by looking up `g`'s type among the formal BocType params
// and finding the associated type field's bound interface.
func (l *lowerer) resolvePDTGoType(pdt *sema.PathDependentType, bt *sema.BocType) string {
	for _, param := range bt.Params {
		if param.Label != pdt.Param {
			continue
		}
		if st, ok := param.Type.(*sema.StructType); ok {
			for _, f := range st.Fields {
				if f.Name == pdt.Member && f.IsTypeField {
					if _, isMeta := f.Type.(*sema.MetaType); isMeta {
						// YZC-0074: use bound interface if available.
						if f.Bound != nil {
							return l.goType(f.Bound)
						}
						return "any"
					}
					return l.goType(f.Type)
				}
			}
		}
		break
	}
	return "any"
}

// collectSigTypeParams scans a BocTypeExpr's param type expressions and
// returns the names of all GENERIC_IDENTs (single-letter type params) used.
// Order is the order of first appearance; duplicates are deduplicated.
func collectSigTypeParams(sig *ast.BocTypeExpr) []string {
	if sig == nil {
		return nil
	}
	seen := map[string]bool{}
	var result []string
	for _, p := range sig.Params {
		if p.Type != nil {
			collectGenericIdentsFromType(p.Type, seen, &result)
		}
	}
	return result
}

// collectGenericIdentsFromType recursively collects GENERIC_IDENT names from a TypeExpr.
func collectGenericIdentsFromType(te ast.TypeExpr, seen map[string]bool, result *[]string) {
	if te == nil {
		return
	}
	switch t := te.(type) {
	case *ast.SimpleTypeExpr:
		if t.TokType == token.GENERIC_IDENT && !seen[t.Name] {
			seen[t.Name] = true
			*result = append(*result, t.Name)
		}
		for _, arg := range t.TypeArgs {
			collectGenericIdentsFromType(arg, seen, result)
		}
	case *ast.ArrayTypeExpr:
		collectGenericIdentsFromType(t.ElemType, seen, result)
	case *ast.DictTypeExpr:
		collectGenericIdentsFromType(t.KeyType, seen, result)
		collectGenericIdentsFromType(t.ValType, seen, result)
	}
}

// getResultTypeFromSig extracts the return Go type string from a BocDecl.
// It prefers the explicit return type annotation in the AST sig (which preserves
// generic TypeArgs) over the sema-inferred return type.
// bodyOnly must be true for the `name #(sig) = { body }` form, where ALL sig
// params are inputs and there are no return-type annotations.
func (l *lowerer) getResultTypeFromSig(sig *ast.BocTypeExpr, bt *sema.BocType, bodyOnly bool) string {
	if sig != nil && !bodyOnly {
		for _, p := range sig.Params {
			if p.Label == "" && p.Type != nil {
				return l.goTypeFromTypeExpr(p.Type)
			}
		}
	}
	if bt != nil && len(bt.Returns) > 0 {
		return l.goType(bt.Returns[0])
	}
	return "std.Unit"
}

// ---------------------------------------------------------------------------
// Type helpers
// ---------------------------------------------------------------------------

// goType converts a sema.Type to a Go type string.
func (l *lowerer) goType(t sema.Type) string {
	if t == nil {
		return "any"
	}
	switch tt := t.(type) {
	case *sema.BuiltinType:
		switch tt.String() {
		case "Int":
			return "std.Int"
		case "Decimal":
			return "std.Decimal"
		case "String":
			return "std.String"
		case "Bool":
			return "std.Bool"
		case "Unit":
			return "std.Unit"
		}
	case *sema.BocType:
		if len(tt.Returns) == 1 {
			inner := l.goType(tt.Returns[0])
			return fmt.Sprintf("*std.Thunk[%s]", inner)
		}
		return "*std.Thunk[any]"
	case *sema.StructType:
		// Nested singleton type (YZC-0081): use the registered namespaced Go name.
		if goName, ok := l.nestedTypeGoName[tt]; ok {
			return "*" + goName
		}
		if tt.Name != "" {
			if tt.IsSingleton {
				if tt.Name == "_anonBoc" {
					return "any" // anonymous boc type — concrete name not known at this point
				}
				return "*_" + tt.Name + "Boc" // singleton boc instance type
			}
			if tt.IsInterface {
				return tt.Name // Go interfaces are already reference types
			}
			if len(tt.TypeParams) > 0 {
				return "*" + tt.Name + "[" + strings.Join(tt.TypeParams, ", ") + "]"
			}
			return "*" + tt.Name
		}
		return "any"
	case *sema.ArrayType:
		return fmt.Sprintf("std.Array[%s]", l.goType(tt.Elem))
	case *sema.DictType:
		return fmt.Sprintf("std.Dict[%s, %s]", l.goType(tt.Key), l.goType(tt.Val))
	case *sema.OptionType:
		return fmt.Sprintf("*std.Option[%s]", l.goType(tt.Inner))
	case *sema.ThunkType:
		return fmt.Sprintf("*std.Thunk[%s]", l.goType(tt.Inner))
	case *sema.GenericType:
		return tt.Name
	case *sema.GenericInstType:
		args := make([]string, len(tt.TypeArgs))
		for i, arg := range tt.TypeArgs {
			args[i] = l.goType(arg)
		}
		return "*" + tt.Name + "[" + strings.Join(args, ", ") + "]"
	case *sema.PathDependentType:
		return "any" // abstract at definition site; concrete at call site
	case *sema.UnknownType:
		return "any"
	}
	return "any"
}

// variantTypeArgs returns explicit Go type args for a generic variant constructor
// call when Go cannot infer all type params from the constructor arguments alone.
// This happens when a type param of the parent struct doesn't appear in the
// specific variant's own fields (e.g. Err(error E) in Result[T,E] — T is not in Err's args).
// Returns nil when Go can infer all params or when any param is still unbound.
func (l *lowerer) variantTypeArgs(callType sema.Type, calleeBocType *sema.BocType) []string {
	// callType is a *GenericInstType for a resolved instantiation (Option(Int),
	// or Option(T) inside another generic context where T is itself the type
	// arg), but sema hands back the bare, uninstantiated *StructType instead
	// (TypeParams: ["T"], no TypeArgs at all) when nothing at the call site
	// pins down a concrete instantiation — e.g. `Option.None()` returned
	// directly from a boc generic over T itself (YZC-0115). Both shapes name
	// the same parent struct and the same TypeParams list; only the source of
	// each position's concrete-or-still-generic argument differs.
	var parentName string
	var typeArgs []sema.Type // nil when callType carried no instantiation info at all
	switch ct := callType.(type) {
	case *sema.GenericInstType:
		if len(ct.TypeArgs) == 0 {
			return nil
		}
		parentName = ct.Name
		typeArgs = ct.TypeArgs
	case *sema.StructType:
		if !ct.IsVariant || len(ct.TypeParams) == 0 {
			return nil
		}
		parentName = ct.Name
	default:
		return nil
	}
	// Collect which generic type param names appear in the constructor's own params.
	inParams := make(map[string]bool)
	var collectGenericNames func(t sema.Type)
	collectGenericNames = func(t sema.Type) {
		switch tt := t.(type) {
		case *sema.GenericType:
			inParams[tt.Name] = true
		case *sema.ArrayType:
			collectGenericNames(tt.Elem)
		case *sema.BocType:
			for _, p := range tt.Params {
				collectGenericNames(p.Type)
			}
		}
	}
	if calleeBocType != nil {
		for _, p := range calleeBocType.Params {
			collectGenericNames(p.Type)
		}
	}
	// Look up the parent struct to get its TypeParams list (the declaration order).
	// We need at least one param to be unconstrained to justify emitting explicit args.
	var parentTypeParams []string
	needExplicit := false
	if st := l.analyzer.LookupInFile(parentName); st != nil {
		if parentSt, ok := st.Type.(*sema.StructType); ok {
			parentTypeParams = parentSt.TypeParams
			for _, tp := range parentSt.TypeParams {
				if !inParams[tp] {
					needExplicit = true
					break
				}
			}
		}
	}
	if !needExplicit {
		return nil
	}
	// A type arg that's still a bare GenericType (e.g. Option(T) inside a boc
	// generic over T itself, as opposed to a fully concrete instantiation like
	// Option(Int)) is not "unknown" — T is the enclosing generic function's own
	// type parameter, valid to reference directly in its body. Emit its name
	// literally (NewOptionNone[T]()) rather than bailing out: a zero-argument
	// generic variant constructor (like `None()`) gives Go's own type inference
	// nothing to work from when only the return type constrains it, so without
	// an explicit type argument here the generated call fails with "cannot
	// infer T" (YZC-0115). When callType carried no instantiation at all (the
	// bare-StructType case above), fall back to the parent's own TypeParams
	// names directly — same reasoning, one level further removed.
	if typeArgs == nil {
		args := make([]string, len(parentTypeParams))
		for i, tp := range parentTypeParams {
			args[i] = tp
		}
		return args
	}
	args := make([]string, len(typeArgs))
	for i, ta := range typeArgs {
		if gt, isUnbound := ta.(*sema.GenericType); isUnbound {
			args[i] = gt.Name
			continue
		}
		args[i] = l.goType(ta)
	}
	return args
}

// goTypeForVar returns the Go type string for a variable declaration.
// Returns "" (triggering := inference) when the type cannot be expressed
// precisely — e.g. an ArrayType whose element type is unknown (map result),
// or a generic struct whose type args are resolved by Go.
func (l *lowerer) goTypeForVar(t sema.Type) string {
	if at, ok := t.(*sema.ArrayType); ok {
		if _, isUnknown := at.Elem.(*sema.UnknownType); isUnknown {
			return ""
		}
	}
	if st, ok := t.(*sema.StructType); ok && len(st.TypeParams) > 0 {
		return ""
	}
	if _, ok := t.(*sema.GenericType); ok {
		return "" // unresolved type var — let Go infer via :=
	}
	if git, ok := t.(*sema.GenericInstType); ok {
		// If any type arg is still generic (unresolved) or is an anonymous boc type,
		// let Go infer the concrete type via :=.
		for _, arg := range git.TypeArgs {
			if _, isGen := arg.(*sema.GenericType); isGen {
				return ""
			}
			if st, isSt := arg.(*sema.StructType); isSt && st.IsSingleton && st.Name == "_anonBoc" {
				return "" // anonymous boc — concrete _anonBocN type only known in lowerer
			}
			if _, isBlt := arg.(*sema.BocLiteralType); isBlt {
				return "" // anonymous boc literal — concrete _anonBocN type only known in lowerer
			}
		}
		return l.goType(t)
	}
	if _, ok := t.(*sema.PathDependentType); ok {
		return "" // abstract; let Go infer via :=
	}
	return l.goType(t)
}

// goTypeFromTypeExpr converts an ast.TypeExpr to a Go type string.
func (l *lowerer) goTypeFromTypeExpr(te ast.TypeExpr) string {
	if te == nil {
		return "any"
	}
	switch t := te.(type) {
	case *ast.SimpleTypeExpr:
		if t.TokType == token.GENERIC_IDENT {
			return t.Name // generic type param (e.g., V) — no pointer
		}
		// Generic application: Option(T) → *Option[T], Option(String) → *Option[std.String]
		if len(t.TypeArgs) > 0 {
			var args []string
			for _, arg := range t.TypeArgs {
				args = append(args, l.goTypeFromTypeExpr(arg))
			}
			return "*" + t.Name + "[" + strings.Join(args, ", ") + "]"
		}
		switch t.Name {
		case "Int":
			return "std.Int"
		case "Decimal":
			return "std.Decimal"
		case "String":
			return "std.String"
		case "Bool":
			return "std.Bool"
		case "Unit":
			return "std.Unit"
		default:
			sym := l.analyzer.LookupInFile(t.Name)
			if sym != nil {
				if st, ok := sym.Type.(*sema.StructType); ok {
					if st.IsSingleton {
						return "*_" + t.Name + "Boc" // singleton boc instance type
					}
					if st.IsInterface {
						return t.Name // Go interfaces are already reference types
					}
					// Generic struct with no explicit type args: the struct's own
					// type params are in scope (e.g. Pair in swap[K,V] → *Pair[K,V]).
					if len(st.TypeParams) > 0 {
						return "*" + t.Name + "[" + strings.Join(st.TypeParams, ", ") + "]"
					}
				}
			}
			return "*" + t.Name
		}
	case *ast.ArrayTypeExpr:
		return fmt.Sprintf("std.Array[%s]", l.goTypeFromTypeExpr(t.ElemType))
	case *ast.DictTypeExpr:
		return fmt.Sprintf("std.Dict[%s, %s]",
			l.goTypeFromTypeExpr(t.KeyType),
			l.goTypeFromTypeExpr(t.ValType))
	case *ast.BocTypeExpr:
		// #(Bool) → func() std.Bool  |  #(name String, Bool) → func(std.String) std.Bool
		// Anonymous (no-label) params are return types in the shorthand form.
		var inputTypes []string
		returnType := "std.Unit"
		for _, p := range t.Params {
			if p.Label == "" {
				returnType = l.goTypeFromTypeExpr(p.Type)
			} else {
				inputTypes = append(inputTypes, l.goTypeFromTypeExpr(p.Type))
			}
		}
		return fmt.Sprintf("func(%s) %s", strings.Join(inputTypes, ", "), returnType)
	case *ast.MemberTypeExpr:
		// Path-dependent type `g.Node`: resolve via sema.
		// First try file-level lookup (e.g. g is a file-level singleton).
		// If that fails, check if t.Object is a field of the current receiver struct
		// (e.g. sg in Resolver.resolve #(sg.Node)).
		sym := l.analyzer.LookupInFile(t.Object)
		if sym == nil && l.recvStructType != nil {
			for _, f := range l.recvStructType.Fields {
				if f.Name == t.Object {
					sym = &sema.Symbol{Type: f.Type}
					break
				}
			}
		}
		if sym == nil {
			return "any"
		}
		if st, ok := sym.Type.(*sema.StructType); ok {
			for _, f := range st.Fields {
				if f.Name == t.Member && f.IsTypeField {
					if _, isMeta := f.Type.(*sema.MetaType); isMeta {
						// YZC-0074: use bound interface if available.
						if f.Bound != nil {
							return l.goType(f.Bound)
						}
						return "any"
					}
					return l.goType(f.Type)
				}
			}
		}
		return "any"
	}
	return "any"
}

// ---------------------------------------------------------------------------
// Utility helpers
// ---------------------------------------------------------------------------

func isUppercase(name string) bool {
	if name == "" {
		return false
	}
	return unicode.IsUpper(rune(name[0]))
}

// capitalize uppercases the first letter of name, leaving the rest unchanged.
// Used to produce exported Go identifiers from Yz (lowercase-first) names.
func capitalize(name string) string {
	if name == "" {
		return name
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// goIdentGoName converts any Yz identifier to an exported Go identifier.
// Splits into alternating word/symbol segments and maps each:
//
//	balance-=  →  BalanceMinusEq   (word + symbol segments)
//	++         →  Plusplus         (pure symbol)
//	hello      →  Hello            (pure word)
//	>=         →  Gteq             (symbol, via lookup table)
func goIdentGoName(name string) string {
	if name == "" {
		return ""
	}
	runes := []rune(name)
	var result strings.Builder
	i := 0
	for i < len(runes) {
		ch := runes[i]
		if unicode.IsLetter(ch) || ch == '_' || unicode.IsDigit(ch) {
			j := i
			for j < len(runes) && (unicode.IsLetter(runes[j]) || runes[j] == '_' || unicode.IsDigit(runes[j])) {
				j++
			}
			result.WriteString(capitalize(string(runes[i:j])))
			i = j
		} else {
			j := i
			for j < len(runes) && !unicode.IsLetter(runes[j]) && runes[j] != '_' && !unicode.IsDigit(runes[j]) {
				j++
			}
			result.WriteString(capitalize(sema.NonWordMethodName(string(runes[i:j]))))
			i = j
		}
	}
	return result.String()
}

// goMethodName returns the Go-safe exported method name for an Yz identifier.
func goMethodName(ident *ast.Ident) string {
	return lowerMethodName(ident.Name)
}

// goMethodNameStr is like goMethodName but takes a plain string.
func goMethodNameStr(name string) string {
	return lowerMethodName(name)
}

func (l *lowerer) valueAt(vals []ast.Expr, i int) ast.Expr {
	if i < len(vals) {
		return vals[i]
	}
	return nil
}

// pathDepStoreType returns typ when expr is a BocDecl call whose return type is
// PathDependentType (emits *Thunk[any]) but the declared variable type is concrete.
// This signals that GoStoreAny[typ] should be used instead of GoStore.
func (l *lowerer) pathDepStoreType(expr ast.Expr, typ string) string {
	if typ == "" || typ == "any" {
		return ""
	}
	c, ok := expr.(*ast.CallExpr)
	if !ok {
		return ""
	}
	id, ok := c.Callee.(*ast.Ident)
	if !ok {
		return ""
	}
	sym := l.analyzer.LookupInFile(id.Name)
	if sym == nil {
		return ""
	}
	bt, ok := sym.Type.(*sema.BocType)
	if !ok {
		return ""
	}
	if len(bt.Returns) == 0 {
		return ""
	}
	if _, isPDT := bt.Returns[0].(*sema.PathDependentType); isPDT {
		return typ
	}
	return ""
}

// unquoteString strips the surrounding quote characters from a raw string
// literal value (e.g. `"hello"` → `hello`, `'world'` → `world`) and resolves
// escape sequences to their actual characters.
func unquoteString(raw string) string {
	if len(raw) < 2 {
		return raw
	}
	// Both " and ' delimiters are valid in Yz.
	if (raw[0] == '"' && raw[len(raw)-1] == '"') ||
		(raw[0] == '\'' && raw[len(raw)-1] == '\'') {
		inner := raw[1 : len(raw)-1]
		var b strings.Builder
		b.Grow(len(inner))
		// Single left-to-right pass — chained strings.ReplaceAll calls would
		// reinterpret output of an earlier pass (e.g. `\\n` unescaping `\\` to
		// `\` first left a bare `n` that the later `\n` pass would then wrongly
		// turn into a newline).
		for i := 0; i < len(inner); i++ {
			ch := inner[i]
			if ch == '\\' && i+1 < len(inner) {
				i++
				switch inner[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				case '\\':
					b.WriteByte('\\')
				case '\'':
					b.WriteByte('\'')
				case '"':
					b.WriteByte('"')
				case '`':
					// Not in the formal escape_sequence grammar (spec
					// §1.10), but required in practice: a bare backtick in a
					// string starts homoiconic interpolation (`` `expr` ``),
					// so this is the only way to include a literal backtick.
					b.WriteByte('`')
				case '0':
					b.WriteByte(0)
				default:
					// Not a recognized escape — keep both characters as-is.
					b.WriteByte('\\')
					b.WriteByte(inner[i])
				}
				continue
			}
			b.WriteByte(ch)
		}
		return b.String()
	}
	return raw
}
