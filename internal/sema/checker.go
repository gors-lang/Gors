package sema

import (
	"fmt"
	"strconv"

	"gors/internal/ast"
	"gors/internal/token"
)

// Check resolves types, validates declarations and checks all bodies.
func Check(prog *ast.Program) (*Info, []*Error) {
	c := &checker{
		info: &Info{
			Structs:    map[string]*StructT{},
			Funcs:      map[string]*FuncSig{},
			Methods:    map[string]map[string]*FuncSig{},
			MethodSel:  map[ast.Expr]bool{},
			PatTypes:   map[ast.Pattern]Type{},
			IfLetTypes: map[*ast.IfLetStmt]Type{},
			IfLetByRef: map[*ast.IfLetStmt]bool{},
			Moves:      map[ast.Expr]bool{},
			ExprTypes:  map[ast.Expr]Type{},
			LetTypes:   map[*ast.LetStmt]Type{},
			ForTypes:   map[*ast.ForStmt]Type{},
		},
	}
	c.declareStructs(prog)
	c.validateTypes(prog)
	if len(c.errs) > 0 {
		return c.info, c.errs
	}
	c.declareFuncs(prog)
	for _, fn := range prog.Funcs {
		c.checkFunc(fn)
	}
	return c.info, c.errs
}

type checker struct {
	info   *Info
	errs   []*Error
	scopes []map[string]*varInfo

	curRet         Type
	curFunc        string
	curElidedParam string
	loopDepth      int
}

type varInfo struct {
	Type Type
	Mut  bool
}

func (c *checker) errf(code string, pos token.Pos, format string, args ...any) {
	c.errs = append(c.errs, &Error{Code: code, Pos: pos, Msg: fmt.Sprintf(format, args...)})
}

// --- declarations ---

func (c *checker) declareStructs(prog *ast.Program) {
	for _, sd := range prog.Structs {
		if _, dup := c.info.Structs[sd.Name]; dup {
			c.errf("E100", sd.At, "struct %q is already declared", sd.Name)
			continue
		}
		st := &StructT{Name: sd.Name, Fields: map[string]Type{}}
		c.info.Structs[sd.Name] = st
	}

	for _, sd := range prog.Structs {
		st, ok := c.info.Structs[sd.Name]
		if !ok {
			continue
		}
		seen := map[string]bool{}
		for _, f := range sd.Fields {
			if seen[f.Name] {
				c.errf("E101", f.At, "duplicate field %q in struct %q", f.Name, sd.Name)
				continue
			}
			seen[f.Name] = true
			ft := c.resolveType(f.Type)
			if ft == nil {
				continue
			}
			st.Fields[f.Name] = ft
			st.Order = append(st.Order, f.Name)
		}
	}
}

func (c *checker) declareFuncs(prog *ast.Program) {
	for _, fn := range prog.Funcs {
		if fn.Recv != nil {
			c.declareMethod(fn)
			continue
		}
		if _, dup := c.info.Structs[fn.Name]; dup {
			c.errf("E102", fn.At, "function name conflicts with a type")
			continue
		}
		if _, dup := c.info.Funcs[fn.Name]; dup {
			c.errf("E102", fn.At, "function %q is already declared", fn.Name)
			continue
		}
		sig := &FuncSig{Name: fn.Name, Ret: VoidT, Public: fn.Public, Decl: fn.At}
		for _, p := range fn.Params {
			pt := c.resolveType(p.Type)
			if pt == nil {
				pt = Int
			}
			sig.Params = append(sig.Params, pt)
		}
		if fn.Ret != nil {
			if rt := c.resolveType(fn.Ret); rt != nil {
				sig.Ret = rt
			}
		}
		sig.ElidedParam = -1
		if containsRef(sig.Ret) {
			refCount := 0
			for i, pt := range sig.Params {
				if containsRef(pt) {
					refCount++
					sig.ElidedParam = i
				}
			}
			if refCount == 0 {
				c.errf("E211", fn.At, "cannot return reference without an input reference")
			} else if refCount > 1 {
				c.errf("E211", fn.At, "ambiguous lifetime: function has %d input references; lifetime annotations not supported", refCount)
			}
		}
		if fn.Name == "main" {
			validParams := len(sig.Params) == 0 ||
				(len(sig.Params) == 1 && sameType(sig.Params[0], &Slice{Elem: String}))
			if !validParams || (sig.Ret != VoidT && !sameType(sig.Ret, Int)) {
				c.errf("E117", fn.At, "main must take no parameters or one []string parameter, and may only return int")
			}
		}
		c.info.Funcs[fn.Name] = sig
	}
}

func (c *checker) declareMethod(fn *ast.FuncDecl) {
	rt := c.resolveType(fn.Recv.Type)
	if rt == nil {
		return
	}
	base := rt
	if p, ok := base.(*Ptr); ok {
		base = p.Elem
	}
	st, ok := base.(*StructT)
	if !ok {
		c.errf("E140", fn.Recv.At, "method receiver must be a struct or &struct, got %s", rt.String())
		return
	}
	if c.info.Methods[st.Name] == nil {
		c.info.Methods[st.Name] = map[string]*FuncSig{}
	}
	if _, dup := c.info.Methods[st.Name][fn.Name]; dup {
		c.errf("E141", fn.At, "method %q is already declared on %q", fn.Name, st.Name)
		return
	}
	if _, isField := st.Fields[fn.Name]; isField {
		c.errf("E142", fn.At, "method %q conflicts with a field of %q", fn.Name, st.Name)
	}

	sig := &FuncSig{Name: st.Name + "." + fn.Name, Ret: VoidT, Public: fn.Public, Decl: fn.At}
	sig.Params = append(sig.Params, rt) // receiver is Params[0]
	for _, p := range fn.Params {
		pt := c.resolveType(p.Type)
		if pt == nil {
			pt = Int
		}
		sig.Params = append(sig.Params, pt)
	}
	if fn.Ret != nil {
		if r := c.resolveType(fn.Ret); r != nil {
			sig.Ret = r
		}
	}
	sig.ElidedParam = -1
	if containsRef(sig.Ret) {
		if containsRef(sig.Params[0]) {
			sig.ElidedParam = 0
		} else {
			refCount := 0
			for i := 1; i < len(sig.Params); i++ {
				if containsRef(sig.Params[i]) {
					refCount++
					sig.ElidedParam = i
				}
			}
			if refCount == 0 {
				c.errf("E211", fn.At, "cannot return reference without an input reference")
			} else if refCount > 1 {
				c.errf("E211", fn.At, "ambiguous lifetime: method has %d input references; lifetime annotations not supported", refCount)
			}
		}
	}
	c.info.Methods[st.Name][fn.Name] = sig
}

func (c *checker) resolveType(te ast.TypeExpr) Type {
	if te == nil {
		return nil
	}
	switch t := te.(type) {
	case *ast.NamedType:
		switch t.Name {
		case "int":
			return Int
		case "float":
			return Float
		case "bool":
			return Bool
		case "string":
			return String
		case "Option":
			if len(t.Args) != 1 {
				c.errf("E145", t.At, "Option requires exactly one type argument")
				return nil
			}
			elem := c.resolveType(t.Args[0])
			if elem == nil {
				return nil
			}
			if containsRef(elem) {
				c.errf("E211", t.At, "references cannot be stored in Option")
				return nil
			}
			return &OptionT{Elem: elem}
		case "Result":
			if len(t.Args) != 2 {
				c.errf("E146", t.At, "Result requires exactly two type arguments")
				return nil
			}
			ok := c.resolveType(t.Args[0])
			bad := c.resolveType(t.Args[1])
			if ok == nil || bad == nil {
				return nil
			}
			if containsRef(ok) || containsRef(bad) {
				c.errf("E211", t.At, "references cannot be stored in Result")
				return nil
			}
			return &ResultT{Ok: ok, Err: bad}
		case "Box":
			// A user struct may reuse the name as long as it is not generic.
			if st, ok := c.info.Structs[t.Name]; ok && len(t.Args) == 0 {
				return st
			}
			if len(t.Args) != 1 {
				c.errf("E145", t.At, "Box requires exactly one type argument")
				return nil
			}
			elem := c.resolveType(t.Args[0])
			if elem == nil {
				return nil
			}
			if containsRef(elem) {
				c.errf("E211", t.At, "references cannot be stored in Box")
				return nil
			}
			return &BoxT{Elem: elem}
		}
		if len(t.Args) > 0 {
			c.errf("E147", t.At, "type %q is not generic", t.Name)
			return nil
		}
		if st, ok := c.info.Structs[t.Name]; ok {
			return st
		}
		c.errf("E103", t.At, "unknown type %q", t.Name)
		return nil
	case *ast.PtrType:
		elem := c.resolveType(t.Elem)
		if elem == nil {
			return nil
		}
		if containsRef(elem) {
			c.errf("E211", t.At, "nested references are not supported")
			return nil
		}
		return &Ptr{Elem: elem, Mut: t.Mut}
	case *ast.SliceType:
		elem := c.resolveType(t.Elem)
		if elem == nil {
			return nil
		}
		if containsRef(elem) {
			c.errf("E211", t.At, "references cannot be stored in slices")
			return nil
		}
		return &Slice{Elem: elem}
	}
	return nil
}

// --- scopes ---

func (c *checker) pushScope() { c.scopes = append(c.scopes, map[string]*varInfo{}) }

func (c *checker) popScope() { c.scopes = c.scopes[:len(c.scopes)-1] }

func (c *checker) declare(name string, v *varInfo) bool {
	if name == "_" {
		return true
	}
	scope := c.scopes[len(c.scopes)-1]
	for _, s := range c.scopes {
		if _, dup := s[name]; dup {
			return false
		}
	}
	scope[name] = v
	return true
}

func (c *checker) lookup(name string) (*varInfo, bool) {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if v, ok := c.scopes[i][name]; ok {
			return v, true
		}
	}
	return nil, false
}

// --- function bodies ---

func (c *checker) checkFunc(fn *ast.FuncDecl) {
	var sig *FuncSig
	offset := 0
	if fn.Recv != nil {
		rt := c.resolveType(fn.Recv.Type)
		if rt == nil {
			return
		}
		base := rt
		if p, ok := base.(*Ptr); ok {
			base = p.Elem
		}
		st, ok := base.(*StructT)
		if !ok {
			return
		}
		sig = c.info.Methods[st.Name][fn.Name]
		offset = 1
	} else {
		sig = c.info.Funcs[fn.Name]
	}
	if sig == nil {
		return
	}
	c.curRet = sig.Ret
	c.curFunc = fn.Name
	c.curElidedParam = ""
	if fn.Recv != nil {
		if sig.ElidedParam == 0 {
			c.curElidedParam = fn.Recv.Name
		} else if sig.ElidedParam > 0 && sig.ElidedParam-1 < len(fn.Params) {
			c.curElidedParam = fn.Params[sig.ElidedParam-1].Name
		}
	} else {
		if sig.ElidedParam >= 0 && sig.ElidedParam < len(fn.Params) {
			c.curElidedParam = fn.Params[sig.ElidedParam].Name
		}
	}
	c.scopes = nil
	c.pushScope()
	if fn.Recv != nil {
		c.declare(fn.Recv.Name, &varInfo{Type: sig.Params[0], Mut: false})
	}
	for i, p := range fn.Params {
		if !c.declare(p.Name, &varInfo{Type: sig.Params[i+offset], Mut: false}) {
			c.errf("E104", p.At, "duplicate parameter %q", p.Name)
		}
	}
	c.checkBlock(fn.Body)
	if sig.Ret != VoidT && !ast.Terminates(fn.Body) {
		c.errf("E118", fn.At, "not all paths return a value")
	}
	c.popScope()
}

func (c *checker) checkBlock(b *ast.Block) {
	c.pushScope()
	c.checkStatements(b.Stmts)
	c.popScope()
}

func (c *checker) checkStmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		var declared Type
		if st.Type != nil {
			declared = c.resolveType(st.Type)
			if declared == nil {
				return
			}
		}
		var vt Type
		if declared != nil {
			vt = c.checkExprExpected(st.Value, declared)
		} else {
			vt = c.checkExpr(st.Value)
		}
		if vt == nil {
			// Keep the name bound to avoid cascading "undefined name" errors.
			c.declare(st.Name, &varInfo{Type: Int, Mut: st.Mut})
			return
		}
		if nestedRef(vt) {
			c.errf("E211", st.At, "references cannot be stored in aggregates or borrowed through another reference")
			return
		}
		if _, isVoid := vt.(*Void); isVoid {
			c.errf("E105", st.At, "let binding requires a value, got void expression")
			return
		}
		final := vt
		if declared != nil {
			if !assignable(declared, vt) {
				c.errf("E106", st.At, "cannot bind %s to %s", vt.String(), declared.String())
				return
			}
			final = declared
		}
		if !c.declare(st.Name, &varInfo{Type: final, Mut: st.Mut}) {
			c.errf("E107", st.At, "%q is already declared in this scope", st.Name)
		}
		c.info.LetTypes[st] = final
		c.info.ExprTypes[st.Value] = vt

	case *ast.AssignStmt:
		tt := c.checkExpr(st.Target)
		if tt == nil {
			return
		}
		if _, ref := tt.(*Ptr); ref {
			c.errf("E210", st.At, "reference bindings cannot be reassigned in v0.1")
		}
		vt := c.checkExprExpected(st.Value, tt)
		if tt == nil || vt == nil {
			return
		}
		if !isPlace(st.Target) {
			c.errf("E108", st.At, "cannot assign to this expression")
			return
		}
		if !assignable(tt, vt) {
			c.errf("E109", st.At, "cannot assign %s to %s", vt.String(), tt.String())
		}

	case *ast.ExprStmt:
		c.checkExpr(st.X)

	case *ast.ReturnStmt:
		if st.X == nil {
			if _, isVoid := c.curRet.(*Void); !isVoid {
				c.errf("E110", st.At, "function %q must return %s", c.curFunc, c.curRet.String())
			}
			return
		}
		vt := c.checkExprExpected(st.X, c.curRet)
		if vt == nil {
			return
		}
		if _, isVoid := c.curRet.(*Void); isVoid {
			c.errf("E111", st.At, "function %q returns nothing", c.curFunc)
			return
		}
		if !assignable(c.curRet, vt) {
			c.errf("E112", st.At, "cannot return %s from function returning %s", vt.String(), c.curRet.String())
		}
		if containsRef(c.curRet) {
			root, ok := rootIdent(st.X)
			if !ok || root != c.curElidedParam {
				if ok {
					c.errf("E211", st.At, "cannot return reference to local variable %q", root)
				} else {
					c.errf("E211", st.At, "cannot return reference not derived from parameter %q", c.curElidedParam)
				}
			}
		}

	case *ast.IfStmt:
		ct := c.checkExpr(st.Cond)
		if ct != nil {
			if b, ok := ct.(*Basic); !ok || b.Name != "bool" {
				c.errf("E113", st.Cond.Pos(), "if condition must be bool, got %s", ct.String())
			}
		}
		c.checkBlock(st.Then)
		if st.Else != nil {
			c.checkStmt(st.Else)
		}

	case *ast.WhileStmt:
		ct := c.checkExpr(st.Cond)
		if ct != nil {
			if b, ok := ct.(*Basic); !ok || b.Name != "bool" {
				c.errf("E113", st.Cond.Pos(), "while condition must be bool, got %s", ct.String())
			}
		}
		c.loopDepth++
		c.checkBlock(st.Body)
		c.loopDepth--

	case *ast.BreakStmt:
		if c.loopDepth == 0 {
			c.errf("E180", st.At, "break outside of loop")
		}

	case *ast.ContinueStmt:
		if c.loopDepth == 0 {
			c.errf("E181", st.At, "continue outside of loop")
		}

	case *ast.ForStmt:
		it := c.checkExpr(st.Iter)
		var elemT Type
		if it != nil {
			var sl *Slice
			if s, ok := it.(*Slice); ok {
				sl = s
			} else if ptr, ok := it.(*Ptr); ok {
				if s, ok := ptr.Elem.(*Slice); ok {
					sl = s
				}
			}
			if sl == nil {
				c.errf("E182", st.Iter.Pos(), "for loop requires a slice, got %s", it.String())
			} else {
				elemT = sl.Elem
			}
		}

		c.loopDepth++
		c.pushScope()
		if st.Key != "" && st.Key != "_" {
			if !c.declare(st.Key, &varInfo{Type: Int, Mut: false}) {
				c.errf("E107", st.At, "%q is already declared in this scope", st.Key)
			}
		}
		if st.Value != "" && st.Value != "_" && elemT != nil {
			valType := elemT
			if !IsCopy(elemT) {
				valType = &Ptr{Elem: elemT, Mut: false}
			}
			c.info.ForTypes[st] = valType
			if !c.declare(st.Value, &varInfo{Type: valType, Mut: false}) {
				c.errf("E107", st.At, "%q is already declared in this scope", st.Value)
			}
		}
		for _, s := range st.Body.Stmts {
			c.checkStmt(s)
		}
		c.popScope()
		c.loopDepth--

	case *ast.IfLetStmt:
		vt := c.checkExpr(st.Value)
		if vt == nil {
			return
		}
		// Matching through a reference binds references instead of values.
		byRef := false
		if ptr, ok := vt.(*Ptr); ok && isMatchable(ptr.Elem) {
			byRef = true
			vt = ptr.Elem
		}
		var bound Type
		switch st.Kind {
		case "Some":
			opt, ok := vt.(*OptionT)
			if !ok {
				c.errf("E151", st.At, "if let Some requires Option<T>, got %s", vt.String())
				return
			}
			bound = opt.Elem
		case "Ok", "Err":
			res, ok := vt.(*ResultT)
			if !ok {
				c.errf("E151", st.At, "if let %s requires Result<T, E>, got %s", st.Kind, vt.String())
				return
			}
			if st.Kind == "Ok" {
				bound = res.Ok
			} else {
				bound = res.Err
			}
		default:
			c.errf("E152", st.At, "unknown pattern %q; expected Some, Ok or Err", st.Kind)
			return
		}
		if byRef {
			bound = &Ptr{Elem: bound}
		}
		c.info.IfLetTypes[st] = bound
		c.info.IfLetByRef[st] = byRef
		c.checkBlockWith(st.Then, st.Name, bound)
		if st.Else != nil {
			c.checkStmt(st.Else)
		}

	case *ast.MatchStmt:
		vt := c.checkExpr(st.Value)
		if vt == nil {
			return
		}
		byRef := false
		if ptr, ok := vt.(*Ptr); ok && isMatchable(ptr.Elem) {
			byRef = true
			vt = ptr.Elem
		}
		if !isMatchable(vt) {
			c.errf("E170", st.At, "match requires Option, Result, or primitive type, got %s", vt.String())
			return
		}
		if c.variantOnScalar(st.Arms, vt) {
			return
		}
		var unguarded []ast.Pattern
		seen := map[string]bool{}
		for _, arm := range st.Arms {
			if patternsExhaustive(unguarded, vt) {
				c.errf("E172", arm.At, "unreachable match arm")
			}
			bindings := map[string]Type{}
			c.checkPattern(arm.Pat, vt, byRef, bindings)
			if arm.Guard == nil {
				key := patternKey(arm.Pat)
				if seen[key] {
					c.errf("E172", arm.At, "duplicate match arm %s", patternLabel(arm.Pat))
				}
				seen[key] = true
				unguarded = append(unguarded, arm.Pat)
			}
			c.pushScope()
			for name, bt := range bindings {
				c.declare(name, &varInfo{Type: bt, Mut: false})
			}
			if arm.Guard != nil {
				gt := c.checkExpr(arm.Guard)
				if gt != nil && !sameType(gt, Bool) {
					c.errf("E113", arm.Guard.Pos(), "match guard must be bool, got %s", gt.String())
				}
			}
			c.checkStatements(arm.Body.Stmts)
			c.popScope()
		}
		if !patternsExhaustive(unguarded, vt) {
			c.errf("E174", st.At, "non-exhaustive match on %s", vt.String())
		}

	case *ast.Block:
		c.checkBlock(st)
	}
}

func (c *checker) checkBlockWith(b *ast.Block, name string, t Type) {
	c.pushScope()
	c.declare(name, &varInfo{Type: t, Mut: false})
	c.checkStatements(b.Stmts)
	c.popScope()
}

func (c *checker) checkMatchExpr(ex *ast.MatchExpr, expected Type) Type {
	vt := c.checkExpr(ex.Value)
	if vt == nil {
		return nil
	}
	byRef := false
	if ptr, ok := vt.(*Ptr); ok && isMatchable(ptr.Elem) {
		byRef = true
		vt = ptr.Elem
	}
	if !isMatchable(vt) {
		c.errf("E170", ex.At, "match requires Option, Result, or primitive type, got %s", vt.String())
		return nil
	}
	if c.variantOnScalar(ex.Arms, vt) {
		return nil
	}
	var retType Type = expected
	seen := map[string]bool{}
	var unguarded []ast.Pattern
	for _, arm := range ex.Arms {
		if patternsExhaustive(unguarded, vt) {
			c.errf("E172", arm.At, "unreachable match arm")
		}
		bindings := map[string]Type{}
		c.checkPattern(arm.Pat, vt, byRef, bindings)
		if arm.Guard == nil {
			key := patternKey(arm.Pat)
			if seen[key] {
				c.errf("E172", arm.At, "duplicate match arm %s", patternLabel(arm.Pat))
			}
			seen[key] = true
			unguarded = append(unguarded, arm.Pat)
		}
		c.pushScope()
		for name, bt := range bindings {
			c.declare(name, &varInfo{Type: bt, Mut: false})
		}
		if arm.Guard != nil {
			gt := c.checkExpr(arm.Guard)
			if gt != nil && !sameType(gt, Bool) {
				c.errf("E113", arm.Guard.Pos(), "match guard must be bool, got %s", gt.String())
			}
		}
		if arm.Body != nil {
			c.checkStatements(arm.Body.Stmts)
		}
		var armT Type
		if arm.Expr != nil {
			armT = c.checkExprExpected(arm.Expr, retType)
		}
		c.popScope()
		if armT != nil {
			if retType == nil {
				retType = armT
			} else if !assignable(retType, armT) {
				c.errf("E175", arm.At, "match arm returns %s, expected %s", armT.String(), retType.String())
			}
		}
	}
	if !patternsExhaustive(unguarded, vt) {
		c.errf("E174", ex.At, "non-exhaustive match on %s", vt.String())
	}
	if retType == nil {
		c.errf("E175", ex.At, "cannot infer result type of match expression")
		return nil
	}
	c.info.ExprTypes[ex] = retType
	return retType
}

// VariantPayload resolves the payload a variant pattern binds on value type t.
// hasPayload is false for None, whose pattern takes no argument.
func VariantPayload(t Type, kind string) (payload Type, hasPayload, ok bool) {
	switch tt := t.(type) {
	case *OptionT:
		switch kind {
		case "Some":
			return tt.Elem, true, true
		case "None":
			return nil, false, true
		}
	case *ResultT:
		switch kind {
		case "Ok":
			return tt.Ok, true, true
		case "Err":
			return tt.Err, true, true
		}
	}
	return nil, false, false
}

// isMatchable reports whether a value of type t can be matched.
func isMatchable(t Type) bool {
	switch tt := t.(type) {
	case *OptionT, *ResultT:
		return true
	case *Basic:
		return tt.Name != "void"
	}
	return false
}

// variantOnScalar reports an error when a variant pattern is applied to a
// primitive subject, where only literals and catch-all patterns make sense.
func (c *checker) variantOnScalar(arms []*ast.MatchArm, t Type) bool {
	if _, ok := t.(*Basic); !ok {
		return false
	}
	for _, arm := range arms {
		if hasVariantPattern(arm.Pat) {
			c.errf("E170", arm.At, "match on %s requires Option or Result for variant patterns", t.String())
			return true
		}
	}
	return false
}

func hasVariantPattern(p ast.Pattern) bool {
	switch p.(type) {
	case *ast.VariantPat:
		return true
	case *ast.LiteralPat, *ast.BindingPat, *ast.WildcardPat:
		return false
	case nil:
		return false
	}
	return false
}

// patternKey identifies patterns that match exactly the same values.
func patternKey(p ast.Pattern) string {
	switch pt := p.(type) {
	case *ast.WildcardPat, *ast.BindingPat:
		return "_"
	case *ast.LiteralPat:
		return "lit:" + literalKey(pt.Value)
	case *ast.VariantPat:
		if pt.Arg == nil {
			return pt.Kind
		}
		return pt.Kind + "(" + patternKey(pt.Arg) + ")"
	}
	return "?"
}

func literalKey(e ast.Expr) string {
	switch ex := e.(type) {
	case *ast.IntLit:
		return "int:" + strconv.FormatInt(ex.Value, 10)
	case *ast.FloatLit:
		return "float:" + strconv.FormatFloat(ex.Value, 'g', -1, 64)
	case *ast.StringLit:
		return "string:" + ex.Value
	case *ast.BoolLit:
		if ex.Value {
			return "bool:true"
		}
		return "bool:false"
	case *ast.Unary:
		return "neg:" + literalKey(ex.X)
	}
	return "?"
}

// patternLabel names a pattern in diagnostics.
func patternLabel(p ast.Pattern) string {
	if v, ok := p.(*ast.VariantPat); ok {
		return v.Kind
	}
	return patternKey(p)
}

// checkPattern validates p against value type t and records the types of the
// bindings it introduces. When byRef is set the subject is borrowed, so a
// binding introduces &T instead of T.
func (c *checker) checkPattern(p ast.Pattern, t Type, byRef bool, bindings map[string]Type) {
	switch pt := p.(type) {
	case *ast.WildcardPat:
		c.info.PatTypes[p] = nil

	case *ast.BindingPat:
		if pt.Name == "" || pt.Name == "_" {
			c.info.PatTypes[p] = nil
			return
		}
		if _, dup := bindings[pt.Name]; dup {
			c.errf("E176", pt.At, "identifier %q is bound twice in one pattern", pt.Name)
			return
		}
		bt := t
		if byRef {
			bt = &Ptr{Elem: t}
		}
		bindings[pt.Name] = bt
		c.info.PatTypes[p] = bt

	case *ast.LiteralPat:
		c.checkLiteralPattern(pt, t)

	case *ast.VariantPat:
		payload, hasPayload, ok := VariantPayload(t, pt.Kind)
		if !ok {
			c.errf("E171", pt.At, "pattern %s does not belong to %s", pt.Kind, t.String())
			return
		}
		if hasPayload != (pt.Arg != nil) {
			c.errf("E173", pt.At, "pattern %s has an invalid binding", pt.Kind)
			return
		}
		c.info.PatTypes[p] = payload
		if pt.Arg != nil {
			c.checkPattern(pt.Arg, payload, byRef, bindings)
		}
	}
}

func (c *checker) checkLiteralPattern(p *ast.LiteralPat, t Type) {
	want := literalType(p.Value)
	if want == nil {
		c.errf("E177", p.At, "unsupported literal pattern")
		return
	}
	if !sameType(want, t) {
		c.errf("E177", p.At, "literal pattern of type %s does not match %s", want.String(), t.String())
	}
	c.info.PatTypes[p] = nil
}

func literalType(e ast.Expr) Type {
	switch ex := e.(type) {
	case *ast.IntLit:
		return Int
	case *ast.FloatLit:
		return Float
	case *ast.StringLit:
		return String
	case *ast.BoolLit:
		return Bool
	case *ast.Unary:
		if ex.Op == "-" {
			return literalType(ex.X)
		}
	}
	return nil
}

// patternsExhaustive reports whether the unguarded patterns cover every value
// of type t.
func patternsExhaustive(pats []ast.Pattern, t Type) bool {
	for _, p := range pats {
		switch p.(type) {
		case *ast.WildcardPat, *ast.BindingPat:
			return true
		}
	}
	switch tt := t.(type) {
	case *OptionT:
		none := false
		var some []ast.Pattern
		for _, p := range pats {
			if v, ok := p.(*ast.VariantPat); ok {
				switch v.Kind {
				case "None":
					none = true
				case "Some":
					if v.Arg != nil {
						some = append(some, v.Arg)
					}
				}
			}
		}
		return none && patternsExhaustive(some, tt.Elem)
	case *ResultT:
		okSeen, errSeen := false, false
		var oks, errs []ast.Pattern
		for _, p := range pats {
			if v, ok := p.(*ast.VariantPat); ok {
				switch v.Kind {
				case "Ok":
					okSeen = true
					if v.Arg != nil {
						oks = append(oks, v.Arg)
					}
				case "Err":
					errSeen = true
					if v.Arg != nil {
						errs = append(errs, v.Arg)
					}
				}
			}
		}
		return okSeen && errSeen && patternsExhaustive(oks, tt.Ok) && patternsExhaustive(errs, tt.Err)
	}
	return false
}


// checkExprExpected checks e knowing the type the context expects.
// It is what makes `None` and `Ok(x)` inferable.
func (c *checker) checkExprExpected(e ast.Expr, expected Type) Type {
	if match, ok := e.(*ast.MatchExpr); ok {
		return c.checkMatchExpr(match, expected)
	}
	if expected == nil {
		return c.checkExpr(e)
	}
	if id, ok := e.(*ast.Ident); ok && id.Name == "None" {
		if _, isOpt := expected.(*OptionT); isOpt {
			c.info.ExprTypes[e] = expected
			return expected
		}
		c.errf("E150", id.At, "cannot infer the type of None; annotate it as Option<T>")
		return nil
	}
	if lit, ok := e.(*ast.SliceLit); ok && len(lit.Elems) == 0 {
		if sl, isSlice := expected.(*Slice); isSlice {
			c.info.ExprTypes[e] = sl
			return sl
		}
		c.errf("E153", lit.At, "cannot infer the element type of an empty slice literal; annotate it as []T")
		return nil
	}
	if call, ok := e.(*ast.Call); ok {
		if id, ok := call.Fn.(*ast.Ident); ok && (id.Name == "Ok" || id.Name == "Err") {
			rt, isRes := expected.(*ResultT)
			if !isRes {
				c.errf("E150", call.At, "cannot infer the Result type of %s; annotate it", id.Name)
				for _, a := range call.Args {
					c.checkExpr(a)
				}
				return nil
			}
			if len(call.Args) != 1 {
				c.errf("E148", call.At, "%s takes exactly one argument", id.Name)
				return rt
			}
			at := c.checkExpr(call.Args[0])
			want := rt.Ok
			if id.Name == "Err" {
				want = rt.Err
			}
			if at != nil && !assignable(want, at) {
				c.errf("E149", call.At, "%s expects %s, got %s", id.Name, want.String(), at.String())
			}
			c.info.ExprTypes[e] = rt
			return rt
		}
	}
	return c.checkExpr(e)
}

func (c *checker) checkExpr(e ast.Expr) Type {
	t := c.expr(e)
	if nestedRef(t) {
		c.errf("E211", e.Pos(), "references cannot be stored in aggregates or nested references")
		return nil
	}
	if t != nil {
		c.info.ExprTypes[e] = t
	}
	return t
}

func (c *checker) expr(e ast.Expr) Type {
	switch ex := e.(type) {
	case *ast.IntLit:
		return Int
	case *ast.FloatLit:
		return Float
	case *ast.StringLit:
		return String
	case *ast.BoolLit:
		return Bool

	case *ast.Ident:
		if ex.Name == "_" {
			c.errf("E121", ex.At, "discard binding _ cannot be read")
			return nil
		}
		if v, ok := c.lookup(ex.Name); ok {
			return v.Type
		}
		if ex.Name == "None" {
			c.errf("E150", ex.At, "cannot infer the type of None; annotate it as Option<T>")
			return nil
		}
		if _, ok := c.info.Funcs[ex.Name]; ok {
			c.errf("E114", ex.At, "function %q used as a value; call it instead", ex.Name)
			return nil
		}
		if isBuiltin(ex.Name) {
			c.errf("E114", ex.At, "%q is a builtin and cannot be used as a value", ex.Name)
			return nil
		}
		c.errf("E115", ex.At, "undefined name %q", ex.Name)
		return nil

	case *ast.Unary:
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		switch ex.Op {
		case "-":
			if !isNumeric(xt) {
				c.errf("E116", ex.At, "unary - requires a number, got %s", xt.String())
				return nil
			}
			return xt
		case "!":
			if !isBool(xt) {
				c.errf("E117", ex.At, "! requires bool, got %s", xt.String())
				return nil
			}
			return Bool
		case "*":
			if p, ok := xt.(*Ptr); ok {
				return p.Elem
			}
			if b, ok := xt.(*BoxT); ok {
				return b.Elem
			}
			c.errf("E118", ex.At, "cannot dereference non-pointer type %s", xt.String())
			return nil
		}
		return nil

	case *ast.Binary:
		xt := c.checkExpr(ex.X)
		yt := c.checkExpr(ex.Y)
		if xt == nil || yt == nil {
			return nil
		}
		switch ex.Op {
		case "+", "-", "*", "/", "%":
			if ex.Op == "+" && isString(xt) && isString(yt) {
				return String
			}
			if !isNumeric(xt) || !isNumeric(yt) {
				c.errf("E118", ex.At, "operator %s requires numbers, got %s and %s", ex.Op, xt.String(), yt.String())
				return nil
			}
			if !sameType(xt, yt) {
				c.errf("E119", ex.At, "mismatched types in %s: %s and %s", ex.Op, xt.String(), yt.String())
				return nil
			}
			return xt
		case "==", "!=":
			if !sameType(xt, yt) {
				c.errf("E119", ex.At, "mismatched types in %s: %s and %s", ex.Op, xt.String(), yt.String())
				return nil
			}
			return Bool
		case "<", ">", "<=", ">=":
			if !isNumeric(xt) || !isNumeric(yt) || !sameType(xt, yt) {
				c.errf("E120", ex.At, "operator %s requires two numbers of the same type", ex.Op)
				return nil
			}
			return Bool
		case "&&", "||":
			if !isBool(xt) || !isBool(yt) {
				c.errf("E121", ex.At, "operator %s requires bools", ex.Op)
				return nil
			}
			return Bool
		}
		c.errf("E122", ex.At, "unknown operator %q", ex.Op)
		return nil

	case *ast.AddrOf:
		if !isPlace(ex.X) {
			c.errf("E123", ex.At, "cannot take a reference to this expression")
			return nil
		}
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		if ex.Mut {
			root, ok := rootIdent(ex.X)
			if ok {
				if v, found := c.lookup(root); found && !v.Mut && !isMutRef(v.Type) {
					c.errf("E124", ex.At, "cannot take &mut of immutable %q; declare it with `let mut`", root)
				}
			}
		}
		return &Ptr{Elem: xt, Mut: ex.Mut}

	case *ast.MatchExpr:
		return c.checkMatchExpr(ex, nil)

	case *ast.Field:
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		base := xt
		if p, ok := base.(*Ptr); ok {
			base = p.Elem
		}
		if b, ok := base.(*BoxT); ok {
			base = b.Elem
		}
		st, ok := base.(*StructT)
		if !ok {
			c.errf("E125", ex.At, "type %s has no field %q", xt.String(), ex.Name)
			return nil
		}
		ft, ok := st.Fields[ex.Name]
		if !ok {
			if methods := c.info.Methods[st.Name]; methods != nil {
				if _, isMethod := methods[ex.Name]; isMethod {
					c.errf("E143", ex.At, "method %q must be called: %s.%s(...)", ex.Name, st.Name, ex.Name)
					return nil
				}
			}
			c.errf("E125", ex.At, "struct %q has no field %q", st.Name, ex.Name)
			return nil
		}
		return ft

	case *ast.StructLit:
		st, ok := c.info.Structs[ex.Type]
		if !ok {
			c.errf("E126", ex.At, "unknown struct %q", ex.Type)
			return nil
		}
		seen := map[string]bool{}
		for _, fi := range ex.Fields {
			if seen[fi.Name] {
				c.errf("E127", fi.At, "duplicate field %q", fi.Name)
				continue
			}
			seen[fi.Name] = true
			ft, exists := st.Fields[fi.Name]
			if !exists {
				c.errf("E128", fi.At, "struct %q has no field %q", st.Name, fi.Name)
				continue
			}
			vt := c.checkExprExpected(fi.Value, ft)
			if vt == nil {
				continue
			}
			if !assignable(ft, vt) {
				c.errf("E129", fi.At, "field %q expects %s, got %s", fi.Name, ft.String(), vt.String())
			}
		}
		for _, name := range st.Order {
			if !seen[name] {
				c.errf("E130", ex.At, "missing field %q in %s literal", name, st.Name)
			}
		}
		return st

	case *ast.TryExpr:
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		rt, ok := xt.(*ResultT)
		if !ok {
			c.errf("E160", ex.At, "operator ? requires Result<T, E>, got %s", xt.String())
			return nil
		}
		cur, ok := c.curRet.(*ResultT)
		if !ok {
			c.errf("E161", ex.At, "operator ? requires the enclosing function to return Result<T, E>")
			return nil
		}
		if !sameType(cur.Err, rt.Err) {
			c.errf("E162", ex.At, "? propagates %s but the function returns %s", rt.Err.String(), cur.Err.String())
			return nil
		}
		return rt.Ok

	case *ast.Call:
		return c.checkCall(ex)

	case *ast.SliceLit:
		if len(ex.Elems) == 0 {
			c.errf("E153", ex.At, "cannot infer the element type of an empty slice literal; annotate it as []T")
			return nil
		}
		var elem Type
		for i, e := range ex.Elems {
			t := c.checkExpr(e)
			if t == nil {
				continue
			}
			if elem == nil {
				elem = t
				continue
			}
			if !assignable(elem, t) {
				c.errf("E154", e.Pos(), "slice element %d has type %s, expected %s", i+1, t.String(), elem.String())
			}
		}
		if elem == nil {
			return nil
		}
		return &Slice{Elem: elem}

	case *ast.Index:
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		it := c.checkExpr(ex.Idx)
		if it != nil && !isInt(it) {
			c.errf("E131", ex.At, "index must be int, got %s", it.String())
		}
		base := xt
		if p, ok := base.(*Ptr); ok {
			base = p.Elem
		}
		if b, ok := base.(*BoxT); ok {
			base = b.Elem
		}
		if sl, ok := base.(*Slice); ok {
			return sl.Elem
		}
		c.errf("E132", ex.At, "type %s is not indexable", xt.String())
		return nil

	case *ast.SliceExpr:
		xt := c.checkExpr(ex.X)
		if xt == nil {
			return nil
		}
		if ex.Low != nil {
			lt := c.checkExpr(ex.Low)
			if lt != nil && !isInt(lt) {
				c.errf("E131", ex.Low.Pos(), "slice low index must be int, got %s", lt.String())
			}
		}
		if ex.High != nil {
			ht := c.checkExpr(ex.High)
			if ht != nil && !isInt(ht) {
				c.errf("E131", ex.High.Pos(), "slice high index must be int, got %s", ht.String())
			}
		}
		if sl, ok := xt.(*Slice); ok {
			if !IsCopy(sl.Elem) {
				c.errf("E183", ex.At, "slicing requires Copy elements; deep copying %s is not supported", sl.Elem.String())
			}
			return sl
		}
		if p, ok := xt.(*Ptr); ok {
			if sl, ok := p.Elem.(*Slice); ok {
				if !IsCopy(sl.Elem) {
					c.errf("E183", ex.At, "slicing requires Copy elements; deep copying %s is not supported", sl.Elem.String())
				}
				return sl
			}
		}
		if b, ok := xt.(*Basic); ok && b.Name == "string" {
			return String
		}
		c.errf("E132", ex.At, "type %s cannot be sliced", xt.String())
		return nil
	}
	return nil
}

func (c *checker) checkCall(ex *ast.Call) Type {
	if id, ok := ex.Fn.(*ast.Ident); ok {
		switch id.Name {
		case "Some":
			if len(ex.Args) != 1 {
				c.errf("E148", ex.At, "Some takes exactly one argument")
				return nil
			}
			at := c.checkExpr(ex.Args[0])
			if at == nil {
				return nil
			}
			return &OptionT{Elem: at}
		case "Ok", "Err":
			c.errf("E150", ex.At, "cannot infer the Result type of %s; annotate it", id.Name)
			for _, a := range ex.Args {
				c.checkExpr(a)
			}
			return nil
		}
	}

	// Method call: p.dist2(...)
	if field, ok := ex.Fn.(*ast.Field); ok {
		if sig, _ := c.resolveMethod(field); sig != nil {
			c.info.MethodSel[ex.Fn] = true
			if len(ex.Args) != len(sig.Params)-1 {
				c.errf("E144", ex.At, "method %q expects %d arguments, got %d",
					field.Name, len(sig.Params)-1, len(ex.Args))
				return sig.Ret
			}
			for i, a := range ex.Args {
				at := c.checkExprExpected(a, sig.Params[i+1])
				if at == nil {
					continue
				}
				if _, isVoid := at.(*Void); isVoid {
					c.errf("E138", a.Pos(), "argument %d is a void expression", i+1)
					continue
				}
				if !assignable(sig.Params[i+1], at) {
					c.errf("E139", a.Pos(), "argument %d of %q expects %s, got %s",
						i+1, field.Name, sig.Params[i+1].String(), at.String())
				}
			}
			return sig.Ret
		}
	}

	// Builtins.
	if id, ok := ex.Fn.(*ast.Ident); ok {
		switch id.Name {
		case "println", "print", "eprintln":
			for _, a := range ex.Args {
				c.checkExpr(a)
			}
			return VoidT
		case "assert":
			if len(ex.Args) != 2 {
				c.errf("E188", ex.At, "assert expects a bool condition and a string message")
				return nil
			}
			for i, want := range []Type{Bool, String} {
				if got := c.checkExprExpected(ex.Args[i], want); got != nil && !sameType(got, want) {
					c.errf("E188", ex.Args[i].Pos(), "assert argument %d expects %s", i+1, want.String())
				}
			}
			return VoidT
		case "read_bytes":
			if len(ex.Args) != 1 {
				c.errf("E184", ex.At, "read_bytes takes exactly one path argument")
				return nil
			}
			path := c.checkExpr(ex.Args[0])
			if path == nil {
				return nil
			}
			if !isString(path) {
				c.errf("E184", ex.Args[0].Pos(), "read_bytes requires a string path, got %s", path.String())
				return nil
			}
			return &ResultT{Ok: &Slice{Elem: Int}, Err: String}
		case "write_text":
			if len(ex.Args) != 2 {
				c.errf("E185", ex.At, "write_text takes exactly two arguments: path and text")
				return nil
			}
			for _, arg := range ex.Args {
				t := c.checkExpr(arg)
				if t != nil && !isString(t) {
					c.errf("E185", arg.Pos(), "write_text requires string arguments, got %s", t.String())
				}
			}
			return &ResultT{Ok: Bool, Err: String}
		case "bytes_to_string":
			if len(ex.Args) != 1 {
				c.errf("E186", ex.At, "bytes_to_string expects one []int argument")
				return nil
			}
			want := &Slice{Elem: Int}
			t := c.checkExprExpected(ex.Args[0], want)
			if t != nil && !sameType(t, want) {
				c.errf("E186", ex.Args[0].Pos(), "bytes_to_string expects []int, got %s", t.String())
			}
			return String
		case "box":
			if len(ex.Args) != 1 {
				c.errf("E189", ex.At, "box takes exactly one value")
				return nil
			}
			vt := c.checkExpr(ex.Args[0])
			if vt == nil {
				return nil
			}
			if _, isVoid := vt.(*Void); isVoid {
				c.errf("E189", ex.Args[0].Pos(), "box requires a value, got void")
				return nil
			}
			if containsRef(vt) {
				c.errf("E211", ex.Args[0].Pos(), "references cannot be stored in Box")
				return nil
			}
			return &BoxT{Elem: vt}
		case "unbox":
			if len(ex.Args) != 1 {
				c.errf("E189", ex.At, "unbox takes exactly one Box value")
				return nil
			}
			vt := c.checkExpr(ex.Args[0])
			if vt == nil {
				return nil
			}
			bt, ok := vt.(*BoxT)
			if !ok {
				c.errf("E189", ex.Args[0].Pos(), "unbox requires Box<T>, got %s", vt.String())
				return nil
			}
			return bt.Elem
		case "native_c":
			if len(ex.Args) != 5 {
				c.errf("E187", ex.At, "native_c expects source, output path, compiler, opt flag, and arguments")
				return nil
			}
			for i, want := range []Type{String, String, String, String, &Slice{Elem: String}} {
				if actual := c.checkExprExpected(ex.Args[i], want); actual != nil && !sameType(actual, want) {
					c.errf("E187", ex.Args[i].Pos(), "native_c argument %d expects %s", i+1, want.String())
				}
			}
			c.info.UsesNativeC = true
			return Int
		case "push":
			if len(ex.Args) != 2 {
				c.errf("E155", ex.At, "push takes exactly two arguments: push(&mut xs, value)")
				return VoidT
			}
			at := c.checkExpr(ex.Args[0])
			if at == nil {
				return VoidT
			}
			ptr, ok := at.(*Ptr)
			if !ok || !ptr.Mut {
				c.errf("E156", ex.Args[0].Pos(), "push requires &mut []T as its first argument")
				return VoidT
			}
			sl, ok := ptr.Elem.(*Slice)
			if !ok {
				c.errf("E156", ex.Args[0].Pos(), "push requires &mut []T, got %s", at.String())
				return VoidT
			}
			vt := c.checkExprExpected(ex.Args[1], sl.Elem)
			if vt != nil && !assignable(sl.Elem, vt) {
				c.errf("E157", ex.Args[1].Pos(), "cannot push %s into []%s", vt.String(), sl.Elem.String())
			}
			return VoidT

		case "len":
			if len(ex.Args) != 1 {
				c.errf("E133", ex.At, "len takes exactly one argument")
				return nil
			}
			at := c.checkExpr(ex.Args[0])
			if at == nil {
				return nil
			}
			if !isString(at) {
				if _, ok := at.(*Slice); !ok {
					c.errf("E134", ex.At, "len requires a string or a slice, got %s", at.String())
					return nil
				}
			}
			return Int

		default:
			// A user declaration wins over a builtin of the same name.
			if _, isUser := c.info.Funcs[id.Name]; isUser {
				break
			}
			if sig, ok := StdlibSigFor(id.Name); ok {
				if len(ex.Args) != len(sig.Params) {
					c.errf("E190", ex.At, "%s expects %d argument(s), got %d", id.Name, len(sig.Params), len(ex.Args))
					for _, a := range ex.Args {
						c.checkExpr(a)
					}
					return sig.Ret
				}
				for i, a := range ex.Args {
					at := c.checkExprExpected(a, sig.Params[i])
					if at == nil {
						continue
					}
					if !assignable(sig.Params[i], at) {
						c.errf("E190", a.Pos(), "argument %d of %s expects %s, got %s",
							i+1, id.Name, sig.Params[i].String(), at.String())
					}
				}
				return sig.Ret
			}
		}
	}

	fnIdent, ok := ex.Fn.(*ast.Ident)
	if !ok {
		c.errf("E135", ex.Fn.Pos(), "only named functions can be called")
		return nil
	}
	if fnIdent.Name == "main" {
		c.errf("E119", ex.At, "entry function main cannot be called")
		return nil
	}
	sig, ok := c.info.Funcs[fnIdent.Name]
	if !ok {
		c.errf("E136", ex.At, "undefined function %q", fnIdent.Name)
		return nil
	}
	if len(ex.Args) != len(sig.Params) {
		c.errf("E137", ex.At, "function %q expects %d arguments, got %d", sig.Name, len(sig.Params), len(ex.Args))
		return sig.Ret
	}
	for i, a := range ex.Args {
		at := c.checkExprExpected(a, sig.Params[i])
		if at == nil {
			continue
		}
		if _, isVoid := at.(*Void); isVoid {
			c.errf("E138", a.Pos(), "argument %d is a void expression", i+1)
			continue
		}
		if !assignable(sig.Params[i], at) {
			c.errf("E139", a.Pos(), "argument %d of %q expects %s, got %s", i+1, sig.Name, sig.Params[i].String(), at.String())
		}
	}
	return sig.Ret
}

// resolveMethod finds the method behind a selector expression like p.dist2.
func (c *checker) resolveMethod(field *ast.Field) (*FuncSig, *StructT) {
	t := c.checkExpr(field.X)
	if t == nil {
		return nil, nil
	}
	base := t
	if p, ok := base.(*Ptr); ok {
		base = p.Elem
	}
	st, ok := base.(*StructT)
	if !ok {
		return nil, nil
	}
	methods := c.info.Methods[st.Name]
	if methods == nil {
		return nil, nil
	}
	sig, ok := methods[field.Name]
	if !ok {
		return nil, nil
	}
	if !sig.Public && sig.Decl.File != field.At.File {
		c.errf("E307", field.At, "method %q is private to its module", field.Name)
		return nil, nil
	}
	return sig, st
}

// --- helpers ---

func isBuiltin(name string) bool {
	switch name {
	case "println", "print", "eprintln", "assert", "len", "read_bytes", "write_text", "bytes_to_string", "native_c", "box", "unbox":
		return true
	}
	_, ok := StdlibSigFor(name)
	return ok
}

func IsPlace(e ast.Expr) bool {
	return isPlace(e)
}

func isPlace(e ast.Expr) bool {
	switch ex := e.(type) {
	case *ast.Ident:
		return true
	case *ast.Field:
		return isPlace(ex.X)
	case *ast.Index:
		return true
	case *ast.Unary:
		if ex.Op == "*" {
			return true
		}
	}
	return false
}

func rootIdent(e ast.Expr) (string, bool) {
	switch ex := e.(type) {
	case *ast.Ident:
		return ex.Name, true
	case *ast.Field:
		return rootIdent(ex.X)
	case *ast.Index:
		return rootIdent(ex.X)
	case *ast.SliceExpr:
		return rootIdent(ex.X)
	case *ast.Unary:
		if ex.Op == "*" {
			return rootIdent(ex.X)
		}
	case *ast.AddrOf:
		return rootIdent(ex.X)
	}
	return "", false
}

func isNumeric(t Type) bool {
	b, ok := t.(*Basic)
	return ok && (b.Name == "int" || b.Name == "float")
}

func isInt(t Type) bool {
	b, ok := t.(*Basic)
	return ok && b.Name == "int"
}

func isBool(t Type) bool {
	b, ok := t.(*Basic)
	return ok && b.Name == "bool"
}

func isString(t Type) bool {
	b, ok := t.(*Basic)
	return ok && b.Name == "string"
}

func sameType(a, b Type) bool {
	return a.String() == b.String()
}

func assignable(dst, src Type) bool {
	return sameType(dst, src)
}

func (c *checker) checkStatements(stmts []ast.Stmt) {
	termReason := ""
	for _, s := range stmts {
		if termReason != "" {
			c.errf("E120", s.Pos(), "unreachable statement after %s", termReason)
			return
		}
		c.checkStmt(s)
		switch s.(type) {
		case *ast.ReturnStmt:
			termReason = "return"
		case *ast.BreakStmt:
			termReason = "break"
		case *ast.ContinueStmt:
			termReason = "continue"
		default:
			if ast.Terminates(s) {
				termReason = "return"
			}
		}
	}
}
