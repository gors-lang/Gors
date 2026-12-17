package sema

import (
	"fmt"

	"gors/internal/ast"
	"gors/internal/token"
)

// CheckBorrow runs the ownership and borrowing analysis over all functions.
//
// The rules are a pragmatic subset of Rust's borrow checker:
//   - values of non-Copy types are moved, not copied;
//   - using a moved value is an error;
//   - a place may have many shared borrows OR exactly one mutable borrow;
//   - you cannot move/assign a place while it is borrowed;
//   - a borrow ends at the last use of the reference (NLL-style).
func CheckBorrow(prog *ast.Program, info *Info) []*Error {
	b := &borrowChecker{info: info, seqOf: map[ast.Expr]int{}, lastUse: map[string]int{}}
	for _, fn := range prog.Funcs {
		b.checkFunc(fn)
	}
	return b.errs
}

type varState struct {
	typ     Type
	mut     bool
	moved   bool
	movedAt token.Pos
	// paths records fields moved out of a partially moved value.
	paths map[string]bool
}

type loan struct {
	root     string
	mutable  bool
	borrower string
	end      int
	pos      token.Pos
}

type borrowChecker struct {
	info *Info
	errs []*Error

	scopes  []map[string]*varState
	loans   []*loan
	seqOf   map[ast.Expr]int
	lastUse map[string]int

	curSeq     int
	maxSeq     int
	callEnd    int
	endOf      map[ast.Expr]int
	loopEnd    map[*ast.WhileStmt]int
	forEnd     map[*ast.ForStmt]int
	loopOwners []map[*varState]bool
	// loopPending records, for each enclosing loop, values declared outside
	// that loop which were moved on the current path and not reassigned yet,
	// keyed by the position of the move.
	loopPending []map[string]token.Pos
}

// checkState is a snapshot of the ownership state at one program point.
type checkState struct {
	moved   map[string]moveState
	loans   []*loan
	pending []map[string]token.Pos
}

func (b *borrowChecker) errf(code string, pos token.Pos, format string, args ...any) {
	e := &Error{Code: code, Pos: pos, Msg: fmt.Sprintf(format, args...)}
	if len(args) > 0 {
		if name, ok := args[0].(string); ok {
			if code == "E200" {
				if st := b.lookup(name); st != nil && st.movedAt.Line > 0 {
					e.Notes = append(e.Notes, Note{st.movedAt, "value moved here"})
				}
				e.Hint = "Borrow the value with & instead of transferring ownership, or create a new value."
			} else if code == "E202" || code == "E203" || code == "E204" || code == "E205" || code == "E206" {
				if l := b.activeLoan(name, code == "E202" || code == "E205"); l != nil {
					e.Notes = append(e.Notes, Note{l.pos, "borrow starts here"})
				}
				e.Hint = "Finish using the existing reference before this operation."
			} else if code == "E207" {
				e.Hint = "Declare the binding with let mut if it needs to change."
			}
		}
	}
	b.errs = append(b.errs, e)
}

// --- numbering pass ---

func (b *borrowChecker) numberFunc(fn *ast.FuncDecl) {
	b.seqOf = map[ast.Expr]int{}
	b.endOf = map[ast.Expr]int{}
	b.loopEnd = map[*ast.WhileStmt]int{}
	b.forEnd = map[*ast.ForStmt]int{}
	b.callEnd = 0
	b.loopOwners = nil
	b.lastUse = map[string]int{}
	b.curSeq = 0
	b.numberBlock(fn.Body)
	b.maxSeq = b.curSeq
}

func (b *borrowChecker) numberBlock(blk *ast.Block) {
	for _, s := range blk.Stmts {
		b.numberStmt(s)
	}
}

func (b *borrowChecker) numberStmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		b.numberExpr(st.Value)
	case *ast.AssignStmt:
		b.numberExpr(st.Target)
		b.numberExpr(st.Value)
	case *ast.ExprStmt:
		b.numberExpr(st.X)
	case *ast.ReturnStmt:
		if st.X != nil {
			b.numberExpr(st.X)
		}
	case *ast.IfStmt:
		b.numberExpr(st.Cond)
		b.numberBlock(st.Then)
		if st.Else != nil {
			b.numberStmt(st.Else)
		}
	case *ast.IfLetStmt:
		b.numberExpr(st.Value)
		b.numberBlock(st.Then)
		if st.Else != nil {
			b.numberStmt(st.Else)
		}
	case *ast.WhileStmt:
		b.numberExpr(st.Cond)
		b.numberBlock(st.Body)
		b.loopEnd[st] = b.curSeq
	case *ast.ForStmt:
		b.numberExpr(st.Iter)
		b.numberBlock(st.Body)
		b.forEnd[st] = b.curSeq
	case *ast.BreakStmt, *ast.ContinueStmt:
	case *ast.MatchStmt:
		b.numberExpr(st.Value)
		for _, arm := range st.Arms {
			if arm.Guard != nil {
				b.numberExpr(arm.Guard)
			}
			if arm.Body != nil {
				b.numberBlock(arm.Body)
			}
			if arm.Expr != nil {
				b.numberExpr(arm.Expr)
			}
		}

	case *ast.Block:
		b.numberBlock(st)
	}
}

func (b *borrowChecker) numberExpr(e ast.Expr) {
	if e == nil {
		return
	}
	defer func() { b.endOf[e] = b.curSeq }()
	b.curSeq++
	b.seqOf[e] = b.curSeq

	switch ex := e.(type) {
	case *ast.Ident:
		b.lastUse[ex.Name] = b.curSeq
	case *ast.Unary:
		b.numberExpr(ex.X)
	case *ast.Binary:
		b.numberExpr(ex.X)
		b.numberExpr(ex.Y)
	case *ast.Call:
		if _, method := ex.Fn.(*ast.Field); method {
			b.numberExpr(ex.Fn)
		}
		for _, a := range ex.Args {
			b.numberExpr(a)
		}
	case *ast.Field:
		b.numberExpr(ex.X)
	case *ast.Index:
		b.numberExpr(ex.X)
		b.numberExpr(ex.Idx)
	case *ast.SliceExpr:
		b.numberExpr(ex.X)
		if ex.Low != nil {
			b.numberExpr(ex.Low)
		}
		if ex.High != nil {
			b.numberExpr(ex.High)
		}
	case *ast.StructLit:
		for _, fi := range ex.Fields {
			b.numberExpr(fi.Value)
		}
	case *ast.SliceLit:
		for _, e := range ex.Elems {
			b.numberExpr(e)
		}
	case *ast.TryExpr:
		b.numberExpr(ex.X)
	case *ast.AddrOf:
		b.numberExpr(ex.X)
	case *ast.MatchExpr:
		b.numberExpr(ex.Value)
		for _, arm := range ex.Arms {
			if arm.Guard != nil {
				b.numberExpr(arm.Guard)
			}
			if arm.Body != nil {
				b.numberBlock(arm.Body)
			}
			if arm.Expr != nil {
				b.numberExpr(arm.Expr)
			}
		}
	}
}

// --- checking pass ---

func (b *borrowChecker) checkFunc(fn *ast.FuncDecl) {
	var sig *FuncSig
	offset := 0
	if fn.Recv != nil {
		receiver := fn.Recv.Type
		if ptr, ok := receiver.(*ast.PtrType); ok {
			receiver = ptr.Elem
		}
		if named, ok := receiver.(*ast.NamedType); ok {
			sig = b.info.Methods[named.Name][fn.Name]
		}
		offset = 1
	} else {
		sig = b.info.Funcs[fn.Name]
	}
	if sig == nil {
		return
	}
	b.numberFunc(fn)

	b.scopes = nil
	b.loans = nil
	b.pushScope()
	if fn.Recv != nil {
		b.declare(fn.Recv.Name, &varState{typ: sig.Params[0]})
	}
	for i, p := range fn.Params {
		b.declare(p.Name, &varState{typ: sig.Params[i+offset], mut: false})
	}
	b.checkBlock(fn.Body)
	b.popScope()
}

func (b *borrowChecker) pushScope() { b.scopes = append(b.scopes, map[string]*varState{}) }
func (b *borrowChecker) popScope()  { b.scopes = b.scopes[:len(b.scopes)-1] }

func (b *borrowChecker) declare(name string, st *varState) {
	b.scopes[len(b.scopes)-1][name] = st
}

func (b *borrowChecker) lookup(name string) *varState {
	for i := len(b.scopes) - 1; i >= 0; i-- {
		if v, ok := b.scopes[i][name]; ok {
			return v
		}
	}
	return nil
}

func (b *borrowChecker) at(e ast.Expr) {
	if s, ok := b.seqOf[e]; ok {
		b.curSeq = s
	}
	b.prune()
}

func (b *borrowChecker) prune() {
	alive := b.loans[:0]
	for _, l := range b.loans {
		if l.end >= b.curSeq {
			alive = append(alive, l)
		}
	}
	b.loans = alive
}

func (b *borrowChecker) activeLoan(root string, mutableOnly bool) *loan {
	for _, l := range b.loans {
		if l.root != root {
			continue
		}
		if mutableOnly && !l.mutable {
			continue
		}
		return l
	}
	return nil
}

func (b *borrowChecker) checkBlock(blk *ast.Block) {
	b.pushScope()
	for _, s := range blk.Stmts {
		b.checkStmt(s)
	}
	// Loans whose borrower was declared in this block die with the block.
	scope := b.scopes[len(b.scopes)-1]
	alive := b.loans[:0]
	for _, l := range b.loans {
		if l.borrower != "" {
			if _, local := scope[l.borrower]; local {
				continue
			}
		}
		alive = append(alive, l)
	}
	b.loans = alive
	b.popScope()
}

func (b *borrowChecker) checkStmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		vt := b.info.LetTypes[st]
		if vt == nil {
			return
		}
		if addr, ok := st.Value.(*ast.AddrOf); ok {
			b.at(st.Value)
			b.checkPlace(addr.X)
			b.newBorrow(addr, st.Name)
		} else {
			b.at(st.Value)
			b.checkExpr(st.Value, !IsCopy(vt))
			if ptr, ok := vt.(*Ptr); ok {
				if id, ok := st.Value.(*ast.Ident); ok {
					if ptr.Mut {
						b.errf("E209", st.At, "mutable reference %q cannot be copied", id.Name)
					} else {
						var aliases []*loan
						for _, l := range b.loans {
							if l.borrower == id.Name {
								copy := *l
								copy.borrower = st.Name
								copy.end = b.lastUse[st.Name]
								aliases = append(aliases, &copy)
							}
						}
						b.loans = append(b.loans, aliases...)
					}
				} else if call, ok := st.Value.(*ast.Call); ok {
					var rootPlace ast.Expr
					if field, ok := call.Fn.(*ast.Field); ok && b.info.MethodSel[call.Fn] {
						sig := b.methodSig(field)
						if sig != nil && sig.ElidedParam == 0 {
							rootPlace = field.X
						}
					} else if id, ok := call.Fn.(*ast.Ident); ok {
						sig := b.info.Funcs[id.Name]
						if sig != nil && sig.ElidedParam >= 0 && sig.ElidedParam < len(call.Args) {
							rootPlace = call.Args[sig.ElidedParam]
						}
					}
					if rootPlace != nil {
						if addr, ok := rootPlace.(*ast.AddrOf); ok {
							b.borrowPlace(addr.X, ptr.Mut, call.Pos(), st.Name)
						} else {
							b.borrowPlace(rootPlace, ptr.Mut, call.Pos(), st.Name)
						}
					}
				}
			}
		}
		b.declare(st.Name, &varState{typ: vt, mut: st.Mut})

	case *ast.AssignStmt:
		b.at(st.Target)
		root, ok := rootIdent(st.Target)
		if !ok {
			return
		}
		_, whole := st.Target.(*ast.Ident)
		v := b.lookup(root)
		if v != nil {
			if !v.mut && !isMutRef(v.typ) {
				b.errf("E207", st.Target.Pos(), "cannot assign to %q: it is immutable (use `let mut %s`)", root, root)
			}
			if l := b.activeLoan(root, false); l != nil {
				b.errf("E206", st.Target.Pos(), "cannot assign to %q: it is borrowed", root)
			}
		}
		if !whole {
			b.checkExpr(st.Target, false)
		}
		wasMoved := v != nil && v.moved
		b.checkExpr(st.Value, true)
		if v == nil {
			return
		}
		if whole {
			v.moved = false
			v.paths = nil
			b.forgetPending(root)
		} else if !wasMoved && v.moved {
			b.errf("E200", st.Target.Pos(), "use of moved value %q", root)
		}

	case *ast.ExprStmt:
		b.at(st.X)
		b.checkExpr(st.X, false)

	case *ast.ReturnStmt:
		if st.X != nil {
			b.at(st.X)
			b.checkExpr(st.X, true)
		}
		// Returning leaves every enclosing loop, so nothing is pending.
		b.clearAllPending()

	case *ast.IfStmt:
		b.at(st.Cond)
		b.checkExpr(st.Cond, false)
		before := b.snapshot()

		b.checkBlock(st.Then)
		then := b.snapshot()

		b.restore(before)
		if st.Else != nil {
			b.checkStmt(st.Else)
		}
		other := b.snapshot()

		b.joinBranches(st.Then, st.Else, then, other)

	case *ast.WhileStmt:
		owners := map[*varState]bool{}
		for _, sc := range b.scopes {
			for _, v := range sc {
				owners[v] = true
			}
		}
		b.loopOwners = append(b.loopOwners, owners)
		b.loopPending = append(b.loopPending, map[string]token.Pos{})
		defer func() {
			b.loopOwners = b.loopOwners[:len(b.loopOwners)-1]
			b.loopPending = b.loopPending[:len(b.loopPending)-1]
		}()
		for _, l := range b.loans {
			if l.end >= b.seqOf[st.Cond] && l.end < b.loopEnd[st] {
				l.end = b.loopEnd[st]
			}
		}
		b.at(st.Cond)
		b.checkExpr(st.Cond, false)
		before := b.snapshot()
		b.checkBlock(st.Body)
		b.checkPendingMoves()
		body := b.snapshot()
		// The body may run zero times or many times: keep the union of
		// pre-loop and body states, but restore the pre-loop loans.
		merged := mergeStates(before, body)
		merged.loans = before.loans
		b.restore(merged)

	case *ast.ForStmt:
		owners := map[*varState]bool{}
		for _, sc := range b.scopes {
			for _, v := range sc {
				owners[v] = true
			}
		}
		b.loopOwners = append(b.loopOwners, owners)
		b.loopPending = append(b.loopPending, map[string]token.Pos{})
		defer func() {
			b.loopOwners = b.loopOwners[:len(b.loopOwners)-1]
			b.loopPending = b.loopPending[:len(b.loopPending)-1]
		}()

		endSeq := b.forEnd[st]
		for _, l := range b.loans {
			if l.end >= b.seqOf[st.Iter] && l.end < endSeq {
				l.end = endSeq
			}
		}
		b.at(st.Iter)
		b.checkExpr(st.Iter, false)

		before := b.snapshot()

		if root, ok := rootIdent(st.Iter); ok {
			b.loans = append(b.loans, &loan{root: root, end: endSeq, pos: st.At})
		}
		b.pushScope()
		if st.Key != "" && st.Key != "_" {
			b.declare(st.Key, &varState{typ: Int, mut: false})
		}
		if st.Value != "" && st.Value != "_" {
			vt := b.info.ForTypes[st]
			if vt != nil {
				b.declare(st.Value, &varState{typ: vt, mut: false})
			}
		}
		for _, s := range st.Body.Stmts {
			b.checkStmt(s)
		}
		b.popScope()
		b.checkPendingMoves()

		body := b.snapshot()
		merged := mergeStates(before, body)
		merged.loans = before.loans
		b.restore(merged)

	case *ast.BreakStmt:
		// Leaving the loop ends the iteration, so a value moved out stays
		// moved for the code after the loop and nothing is pending here.
		b.clearPendingMoves()

	case *ast.ContinueStmt:
		// The next iteration would read the value, so anything moved and not
		// reassigned on this path is an error.
		b.checkPendingMoves()

	case *ast.IfLetStmt:
		b.at(st.Value)
		b.checkMatchSubject(st.Value)
		before := b.snapshot()
		bound := b.info.IfLetTypes[st]
		b.checkBlockWithName(st.Then, st.Name, bound)
		then := b.snapshot()
		b.restore(before)
		if st.Else != nil {
			b.checkStmt(st.Else)
		}
		other := b.snapshot()
		b.joinBranches(st.Then, st.Else, then, other)

	case *ast.MatchStmt:
		b.at(st.Value)
		b.checkMatchSubject(st.Value)
		before := b.snapshot()
		var merged checkState
		for _, arm := range st.Arms {
			b.restore(before)
			b.checkMatchArm(arm, false)
			if ast.ExitsBlock(arm.Body) {
				continue
			}
			merged = mergeStates(merged, b.snapshot())
		}
		b.restore(merged)

	case *ast.Block:
		b.checkBlock(st)
	}
}

func (b *borrowChecker) joinBranches(then, other ast.Stmt, thenState, otherState checkState) {
	if ast.ExitsBlock(other) {
		b.restore(thenState)
		return
	}
	if !ast.ExitsBlock(then) {
		otherState = mergeStates(thenState, otherState)
	}
	b.restore(otherState)
}

// checkBlockWithName checks a block with one extra binding in scope.
func (b *borrowChecker) checkBlockWithName(blk *ast.Block, name string, t Type) {
	b.pushScope()
	b.declare(name, &varState{typ: t, mut: false})
	for _, s := range blk.Stmts {
		b.checkStmt(s)
	}
	scope := b.scopes[len(b.scopes)-1]
	alive := b.loans[:0]
	for _, l := range b.loans {
		if l.borrower != "" {
			if _, local := scope[l.borrower]; local {
				continue
			}
		}
		alive = append(alive, l)
	}
	b.loans = alive
	b.popScope()
}

func (b *borrowChecker) declarePattern(pat ast.Pattern) {
	if pat == nil {
		return
	}
	switch pt := pat.(type) {
	case *ast.BindingPat:
		if pt.Name != "" && pt.Name != "_" {
			b.declare(pt.Name, &varState{typ: b.info.PatTypes[pt], mut: false})
		}
	case *ast.VariantPat:
		b.declarePattern(pt.Arg)
	}
}

func (b *borrowChecker) checkMatchArm(arm *ast.MatchArm, move bool) {
	b.pushScope()
	b.declarePattern(arm.Pat)
	if arm.Guard != nil {
		b.checkExpr(arm.Guard, false)
	}
	if arm.Body != nil {
		for _, s := range arm.Body.Stmts {
			b.checkStmt(s)
		}
	}
	if arm.Expr != nil {
		b.checkExpr(arm.Expr, move)
	}
	scope := b.scopes[len(b.scopes)-1]
	alive := b.loans[:0]
	for _, l := range b.loans {
		if l.borrower != "" {
			if _, local := scope[l.borrower]; local {
				continue
			}
		}
		alive = append(alive, l)
	}
	b.loans = alive
	b.popScope()
}

type moveState struct {
	moved bool
	pos   token.Pos
	paths map[string]bool
}

func clonePaths(paths map[string]bool) map[string]bool {
	if len(paths) == 0 {
		return nil
	}
	out := make(map[string]bool, len(paths))
	for k := range paths {
		out[k] = true
	}
	return out
}

func (m moveState) clone() moveState {
	return moveState{moved: m.moved, pos: m.pos, paths: clonePaths(m.paths)}
}

// mergeMoved unions two states that both reach the next statement: a value or
// field moved on either path counts as moved afterwards.
func mergeMoved(before, after map[string]moveState) map[string]moveState {
	out := make(map[string]moveState, len(before))
	for k, v := range before {
		out[k] = v.clone()
	}
	for k, v := range after {
		cur := out[k]
		if v.moved {
			cur.moved = true
			cur.pos = v.pos
		}
		if len(v.paths) > 0 {
			if cur.paths == nil {
				cur.paths = map[string]bool{}
			}
			for p := range v.paths {
				cur.paths[p] = true
			}
		}
		out[k] = cur
	}
	return out
}

func (b *borrowChecker) snapshot() checkState {
	moved := map[string]moveState{}
	for _, sc := range b.scopes {
		for name, st := range sc {
			moved[name] = moveState{moved: st.moved, pos: st.movedAt, paths: clonePaths(st.paths)}
		}
	}
	loans := make([]*loan, len(b.loans))
	copy(loans, b.loans)
	return checkState{moved: moved, loans: loans, pending: clonePending(b.loopPending)}
}

func (b *borrowChecker) restore(s checkState) {
	for _, sc := range b.scopes {
		for name, st := range sc {
			if m, ok := s.moved[name]; ok {
				st.moved = m.moved
				st.movedAt = m.pos
				st.paths = clonePaths(m.paths)
			}
		}
	}
	if s.loans != nil {
		b.loans = make([]*loan, len(s.loans))
		copy(b.loans, s.loans)
	}
	if s.pending != nil {
		b.loopPending = clonePending(s.pending)
	}
}

func clonePending(pending []map[string]token.Pos) []map[string]token.Pos {
	if pending == nil {
		return nil
	}
	out := make([]map[string]token.Pos, len(pending))
	for i, set := range pending {
		cp := make(map[string]token.Pos, len(set))
		for name, pos := range set {
			cp[name] = pos
		}
		out[i] = cp
	}
	return out
}

// mergeStates unions two states that both reach the next statement: a value
// moved, or a loop move still waiting for reassignment, on either path counts
// on the merged path.
func mergeStates(a, c checkState) checkState {
	out := checkState{moved: mergeMoved(a.moved, c.moved), loans: mergeLoans(a.loans, c.loans)}
	n := len(a.pending)
	if len(c.pending) > n {
		n = len(c.pending)
	}
	if n > 0 {
		out.pending = make([]map[string]token.Pos, n)
		for i := 0; i < n; i++ {
			set := map[string]token.Pos{}
			if i < len(a.pending) {
				for name, pos := range a.pending[i] {
					set[name] = pos
				}
			}
			if i < len(c.pending) {
				for name, pos := range c.pending[i] {
					if _, ok := set[name]; !ok {
						set[name] = pos
					}
				}
			}
			out.pending[i] = set
		}
	}
	return out
}

func mergeLoans(a, c []*loan) []*loan {
	seen := map[string]bool{}
	var out []*loan
	for _, l := range append(append([]*loan{}, a...), c...) {
		key := l.root + "|" + l.borrower + "|" + boolKey(l.mutable)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, l)
	}
	return out
}

func boolKey(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (b *borrowChecker) checkExpr(e ast.Expr, moveCtx bool) {
	if e == nil {
		return
	}
	if _, ok := b.seqOf[e]; ok {
		b.curSeq = b.seqOf[e]
		b.prune()
	}

	switch ex := e.(type) {
	case *ast.Ident:
		if moveCtx && !IsCopy(b.typeOf(ex)) {
			b.moveOut(ex.Name, ex.At)
			b.info.Moves[ex] = true
			return
		}
		b.readIdent(ex.Name, ex.At)

	case *ast.Unary:
		b.checkExpr(ex.X, false)
		if ex.Op == "*" && moveCtx && !IsCopy(b.typeOf(ex)) {
			if _, boxed := b.typeOf(ex.X).(*BoxT); boxed {
				b.errf("E208", ex.At, "cannot move out of Box; call unbox instead")
			} else {
				b.errf("E208", ex.At, "cannot move out of a borrowed value")
			}
		}

	case *ast.Binary:
		saved := b.callEnd
		b.callEnd = b.endOf[ex]
		b.checkExpr(ex.X, false)
		b.borrowRead(ex.X)
		b.checkExpr(ex.Y, false)
		b.borrowRead(ex.Y)
		b.curSeq = b.endOf[ex] + 1
		b.prune()
		b.callEnd = saved

	case *ast.Field:
		b.checkFieldBase(ex.X)
		if moveCtx && !IsCopy(b.typeOf(ex)) {
			if b.moveThroughBox(ex.X, ex.At) {
				break
			}
			if key, ok := fieldPath(ex); ok {
				b.moveField(key, ex.At)
			} else if root, ok := rootIdent(ex.X); ok {
				b.moveOut(root, ex.At)
			}
			b.info.Moves[ex] = true
		} else if key, ok := fieldPath(ex); ok {
			b.readField(key, ex.At)
		}

	case *ast.Index:
		b.checkExpr(ex.X, false)
		b.checkExpr(ex.Idx, false)
		if moveCtx && !IsCopy(b.typeOf(ex)) {
			if b.moveThroughBox(ex.X, ex.At) {
				break
			}
			if root, ok := rootIdent(ex.X); ok {
				b.moveOut(root, ex.At)
			}
			b.info.Moves[ex] = true
		}
	case *ast.SliceExpr:
		saved := b.callEnd
		b.callEnd = b.endOf[ex]
		b.holdReference(ex.X, b.endOf[ex])
		b.checkExpr(ex.X, false)
		b.borrowRead(ex.X)
		if ex.Low != nil {
			b.checkExpr(ex.Low, false)
		}
		if ex.High != nil {
			b.checkExpr(ex.High, false)
		}
		b.curSeq = b.endOf[ex] + 1
		b.prune()
		b.callEnd = saved

	case *ast.StructLit:
		for _, fi := range ex.Fields {
			b.checkExpr(fi.Value, true)
		}

	case *ast.AddrOf:
		b.checkPlace(ex.X)
		b.newBorrow(ex, "")

	case *ast.SliceLit:
		for _, e := range ex.Elems {
			b.checkExpr(e, true)
		}

	case *ast.TryExpr:
		b.checkExpr(ex.X, true)

	case *ast.Call:
		b.checkCall(ex)

	case *ast.MatchExpr:
		b.at(ex.Value)
		b.checkMatchSubject(ex.Value)
		before := b.snapshot()
		var merged checkState
		for _, arm := range ex.Arms {
			b.restore(before)
			b.checkMatchArm(arm, moveCtx)
			merged = mergeStates(merged, b.snapshot())
		}
		b.restore(merged)
	}
}

// checkMatchSubject consumes the value being matched, unless it is a
// reference: matching through a reference borrows it for the whole match.
func (b *borrowChecker) checkMatchSubject(e ast.Expr) {
	if _, byRef := b.typeOf(e).(*Ptr); byRef {
		b.checkExpr(e, false)
		b.holdReference(e, b.endOf[e])
		return
	}
	b.checkExpr(e, true)
}

func (b *borrowChecker) checkCall(c *ast.Call) {
	// A reference argument remains borrowed throughout the whole call, even
	// when its final textual occurrence is the first argument.
	for _, a := range c.Args {
		b.holdReference(a, b.endOf[c])
	}
	if field, ok := c.Fn.(*ast.Field); ok {
		b.holdReference(field.X, b.endOf[c])
	}

	before := b.callEnd
	b.callEnd = b.endOf[c]
	defer func() { b.curSeq = b.endOf[c] + 1; b.prune(); b.callEnd = before }()
	if id, ok := c.Fn.(*ast.Ident); ok {
		switch id.Name {
		case "Some", "Ok", "Err":
			for _, a := range c.Args {
				b.checkExpr(a, true)
			}
			return
		case "push":
			if len(c.Args) == 2 {
				if addr, ok := c.Args[0].(*ast.AddrOf); ok {
					b.checkPlace(addr.X)
					b.borrowPlace(addr.X, true, addr.At, "")
				} else {
					b.checkExpr(c.Args[0], false)
					b.borrowPlace(c.Args[0], true, c.Args[0].Pos(), "")
				}
				b.checkExpr(c.Args[1], true)
			}
			return
		case "box", "unbox":
			for _, a := range c.Args {
				b.checkExpr(a, true)
			}
			return
		}
	}
	if field, ok := c.Fn.(*ast.Field); ok && b.info.MethodSel[c.Fn] {
		b.checkMethodCall(c, field)
		return
	}
	if id, ok := c.Fn.(*ast.Ident); ok {
		switch id.Name {
		case "println", "print", "eprintln", "assert", "len", "read_bytes", "write_text", "bytes_to_string", "native_c":
			for _, a := range c.Args {
				b.checkExpr(a, false)
				b.borrowRead(a)
			}
			return
		case "sort_ints", "sort_strings":
			if len(c.Args) == 1 {
				if addr, ok := c.Args[0].(*ast.AddrOf); ok {
					b.checkPlace(addr.X)
					b.borrowPlace(addr.X, true, addr.At, "")
				} else {
					b.checkExpr(c.Args[0], false)
					b.borrowPlace(c.Args[0], true, c.Args[0].Pos(), "")
				}
			}
			return
		}
		if _, isUser := b.info.Funcs[id.Name]; !isUser {
			if _, ok := StdlibSigFor(id.Name); ok {
				// Standard-library calls borrow their arguments: trim(s) must
				// not consume s.
				for _, a := range c.Args {
					b.checkExpr(a, false)
					b.borrowRead(a)
				}
				return
			}
		}
		sig, ok := b.info.Funcs[id.Name]
		if !ok {
			return
		}
		for i, a := range c.Args {
			if i >= len(sig.Params) {
				b.checkExpr(a, false)
				continue
			}
			b.checkArgument(a, sig.Params[i])
		}
		return
	}
	for _, a := range c.Args {
		b.checkExpr(a, false)
	}
}

// checkPlace validates a place expression used as a borrow target.
// checkMethodCall applies receiver rules: &T borrows, &mut T borrows mutably,
// a by-value receiver moves the value.
func (b *borrowChecker) checkMethodCall(c *ast.Call, field *ast.Field) {
	sig := b.methodSig(field)
	if sig == nil || len(sig.Params) == 0 {
		for _, a := range c.Args {
			b.checkExpr(a, false)
		}
		return
	}
	recvType := sig.Params[0]
	if p, isPtr := recvType.(*Ptr); isPtr {
		b.checkExpr(field.X, false)
		b.borrowPlace(field.X, p.Mut, field.X.Pos(), "")
	} else {
		b.checkExpr(field.X, !IsCopy(recvType))
	}
	for i, a := range c.Args {
		if i+1 < len(sig.Params) {
			b.checkArgument(a, sig.Params[i+1])
		} else {
			b.checkExpr(a, false)
		}
	}
}

func (b *borrowChecker) methodSig(field *ast.Field) *FuncSig {
	t := b.info.ExprTypes[field.X]
	base := t
	if p, ok := base.(*Ptr); ok {
		base = p.Elem
	}
	st, ok := base.(*StructT)
	if !ok {
		return nil
	}
	return b.info.Methods[st.Name][field.Name]
}

func (b *borrowChecker) checkPlace(e ast.Expr) {
	root, ok := rootIdent(e)
	if !ok {
		return
	}
	if st := b.lookup(root); st != nil && st.moved {
		b.errf("E200", e.Pos(), "cannot borrow moved value %q", root)
	}
}

func (b *borrowChecker) typeOf(e ast.Expr) Type {
	if t, ok := b.info.ExprTypes[e]; ok {
		return t
	}
	return nil
}

func (b *borrowChecker) readIdent(name string, pos token.Pos) {
	st := b.lookup(name)
	if st == nil {
		return
	}
	if st.moved {
		b.errf("E200", pos, "use of moved value %q", name)
		return
	}
	if len(st.paths) > 0 {
		b.errf("E200", pos, "use of partially moved value %q", name)
		return
	}
	if l := b.activeLoan(name, true); l != nil {
		b.errf("E202", pos, "cannot use %q while it is mutably borrowed", name)
	}
}

// checkFieldBase validates the base of a field access. A partial move of one
// field must not block reading a different field.
func (b *borrowChecker) checkFieldBase(e ast.Expr) {
	if id, ok := e.(*ast.Ident); ok {
		st := b.lookup(id.Name)
		if st == nil {
			b.checkExpr(e, false)
			return
		}
		if st.moved {
			b.errf("E200", id.At, "use of moved value %q", id.Name)
			return
		}
		if l := b.activeLoan(id.Name, true); l != nil {
			b.errf("E202", id.At, "cannot use %q while it is mutably borrowed", id.Name)
		}
		return
	}
	b.checkExpr(e, false)
}

// isFieldPrefix reports whether prefix names a field path that contains path,
// such as "a.b" for "a.b.c".
func isFieldPrefix(prefix, path string) bool {
	return len(prefix) < len(path) && path[len(prefix)] == '.' && path[:len(prefix)] == prefix
}

// fieldPath renders the place a field expression names, such as "node.left".
func fieldPath(e ast.Expr) (string, bool) {
	switch ex := e.(type) {
	case *ast.Ident:
		return ex.Name, true
	case *ast.Field:
		base, ok := fieldPath(ex.X)
		if !ok {
			return "", false
		}
		return base + "." + ex.Name, true
	}
	return "", false
}

func (b *borrowChecker) readField(key string, pos token.Pos) {
	root := key
	for i := 0; i < len(key); i++ {
		if key[i] == '.' {
			root = key[:i]
			break
		}
	}
	st := b.lookup(root)
	if st == nil {
		return
	}
	if st.moved {
		b.errf("E200", pos, "use of moved value %q", key)
		return
	}
	for p := range st.paths {
		if p == key || isFieldPrefix(p, key) || isFieldPrefix(key, p) {
			b.errf("E200", pos, "use of moved value %q", key)
			return
		}
	}
}

func (b *borrowChecker) moveField(key string, pos token.Pos) {
	root := key
	for i := 0; i < len(key); i++ {
		if key[i] == '.' {
			root = key[:i]
			break
		}
	}
	st := b.lookup(root)
	if st == nil {
		return
	}
	if _, borrowed := st.typ.(*Ptr); borrowed {
		b.errf("E208", pos, "cannot move out of borrowed value %q", root)
		return
	}
	if st.moved {
		b.errf("E200", pos, "use of moved value %q", root)
		return
	}
	// Moving a field again, a parent of a moved field, or a field of a moved
	// one would transfer the same value twice.
	for p := range st.paths {
		if p == key || isFieldPrefix(p, key) || isFieldPrefix(key, p) {
			b.errf("E200", pos, "use of moved value %q", key)
			return
		}
	}
	b.pendingMove(st, root, pos)
	if st.paths == nil {
		st.paths = map[string]bool{}
	}
	st.paths[key] = true
}

// moveThroughBox reports an error when a field or element is moved out of a
// Box, which would leave the cell owning a value that already left it.
func (b *borrowChecker) moveThroughBox(base ast.Expr, pos token.Pos) bool {
	if _, boxed := b.typeOf(base).(*BoxT); boxed {
		b.errf("E208", pos, "cannot move out of Box; call unbox first")
		return true
	}
	return false
}

func (b *borrowChecker) moveOut(name string, pos token.Pos) {
	st := b.lookup(name)
	if st == nil {
		return
	}
	if _, borrowed := st.typ.(*Ptr); borrowed {
		b.errf("E208", pos, "cannot move out of borrowed value %q", name)
		return
	}
	if st.moved {
		b.errf("E200", pos, "use of moved value %q", name)
		return
	}
	if len(st.paths) > 0 {
		b.errf("E200", pos, "use of partially moved value %q", name)
		return
	}
	if l := b.activeLoan(name, false); l != nil {
		b.errf("E203", pos, "cannot move %q while it is borrowed", name)
		return
	}
	// Moving an outer value inside a loop is allowed when the variable is
	// reassigned before the iteration ends; that is checked at the end of the
	// body and on continue.
	b.pendingMove(st, name, pos)
	st.moved = true
	st.movedAt = pos
	st.paths = nil
}

// pendingMove records a move of an outer value for every enclosing loop whose
// iteration could repeat without reassigning it. A move inside a nested loop
// is pending for both loops: breaking out of the inner one does not end the
// outer iteration.
func (b *borrowChecker) pendingMove(st *varState, name string, pos token.Pos) {
	for i, owners := range b.loopOwners {
		if !owners[st] {
			continue
		}
		if _, seen := b.loopPending[i][name]; !seen {
			b.loopPending[i][name] = pos
		}
	}
}

// checkPendingMoves reports values moved out of the enclosing loop and never
// reassigned on this path.
func (b *borrowChecker) checkPendingMoves() {
	if len(b.loopPending) == 0 {
		return
	}
	top := b.loopPending[len(b.loopPending)-1]
	for name, pos := range top {
		b.errf("E212", pos, "cannot move %q declared outside a repeating loop", name)
		b.forgetPending(name)
	}
	b.loopPending[len(b.loopPending)-1] = map[string]token.Pos{}
}

func (b *borrowChecker) clearPendingMoves() {
	if len(b.loopPending) == 0 {
		return
	}
	b.loopPending[len(b.loopPending)-1] = map[string]token.Pos{}
}

// clearAllPending drops pending moves for every loop, for paths that leave
// the function.
func (b *borrowChecker) clearAllPending() {
	for i := range b.loopPending {
		b.loopPending[i] = map[string]token.Pos{}
	}
}

// forgetPending records that st was reassigned, so a move earlier in the
// iteration no longer blocks the loop back edge.
func (b *borrowChecker) forgetPending(name string) {
	for _, set := range b.loopPending {
		delete(set, name)
	}
}

func (b *borrowChecker) newBorrow(addr *ast.AddrOf, borrower string) {
	b.borrowPlace(addr.X, addr.Mut, addr.At, borrower)
}

// borrowPlace registers a borrow of the place e and validates it against
// existing loans.
func (b *borrowChecker) borrowPlace(e ast.Expr, mut bool, pos token.Pos, borrower string) {
	root, ok := rootIdent(e)
	if !ok {
		return
	}
	st := b.lookup(root)
	if st == nil {
		return
	}
	if st.moved {
		b.errf("E200", pos, "cannot borrow moved value %q", root)
		return
	}
	if mut && !st.mut && !isMutRef(st.typ) {
		b.errf("E124", pos, "cannot borrow immutable %q as mutable", root)
		return
	}
	if mut {
		if l := b.activeLoan(root, false); l != nil {
			b.errf("E204", pos, "cannot borrow %q as mutable: it is already borrowed", root)
			return
		}
	} else {
		if l := b.activeLoan(root, true); l != nil {
			b.errf("E205", pos, "cannot borrow %q as immutable: it is already mutably borrowed", root)
			return
		}
	}

	end := b.curSeq
	if b.callEnd > end {
		end = b.callEnd
	}
	if borrower != "" {
		end = b.maxSeq
		if u, ok := b.lastUse[borrower]; ok && u > 0 {
			end = u
		}
	}
	b.loans = append(b.loans, &loan{root: root, mutable: mut, borrower: borrower, end: end, pos: pos})
}

func (b *borrowChecker) checkArgument(a ast.Expr, t Type) {
	b.checkExpr(a, !IsCopy(t))
	if p, ref := t.(*Ptr); ref {
		if _, addr := a.(*ast.AddrOf); !addr {
			b.borrowPlace(a, p.Mut, a.Pos(), "")
		}
	}
}

// Builtins and string operations borrow owning places until they finish; a
// later operand must not free a string that an earlier operand still reads.
func (b *borrowChecker) borrowRead(e ast.Expr) {
	b.holdReference(e, b.callEnd)
	if t := b.typeOf(e); t != nil && !IsCopy(t) {
		b.borrowPlace(e, false, e.Pos(), "")
	}
}

func (b *borrowChecker) holdReference(e ast.Expr, end int) {
	root, ok := rootIdent(e)
	if !ok {
		return
	}
	st := b.lookup(root)
	if st == nil {
		return
	}
	if _, ref := st.typ.(*Ptr); !ref {
		return
	}
	for _, l := range b.loans {
		if l.borrower == root && l.end < end {
			l.end = end
		}
	}
}
