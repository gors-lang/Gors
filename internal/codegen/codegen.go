// Package codegen lowers a checked GoRs program to Go source code.
//
// Go is used as one of two backends: it gives a mature runtime and a very fast
// native compiler, while GoRs itself owns the semantics (ownership,
// immutability, no nulls) at compile time.
package codegen

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"gors/internal/ast"
	"gors/internal/sema"
)

// Generate produces a complete Go source file for prog.
func Generate(prog *ast.Program, info *sema.Info) (string, error) {
	g := &gen{info: info, out: &bytes.Buffer{}}

	g.line("package main")
	g.line("")
	g.line("import (\"fmt\"; \"os\"; \"strconv\"; \"strings\"; \"sort\"; \"math\")")
	mono := sema.MonoTypes(info)
	if info.UsesNativeC {
		g.line("import (\"os/exec\"; \"path/filepath\"; \"runtime\")")
	} else {
		for _, t := range mono {
			if sema.MonoName(t) == "Result_bool_str" {
				g.line("import \"path/filepath\"")
				break
			}
		}
	}
	g.line("")

	// Match the C backend's checked-index diagnostic and exit status.
	g.out.WriteString(`func __gors_box[T any](v T) *T {
    return &v
}

func __gors_abs(v int64) int64 {
    if v < 0 {
        return -v
    }
    return v
}

func __gors_min(a, b int64) int64 {
    if a < b {
        return a
    }
    return b
}

func __gors_max(a, b int64) int64 {
    if a > b {
        return a
    }
    return b
}

func __gors_replace(s, from, to string) string {
    if from == "" {
        return s
    }
    return strings.ReplaceAll(s, from, to)
}

func __gors_split(s, sep string) []string {
    if sep == "" {
        return []string{s}
    }
    return strings.Split(s, sep)
}

func __gors_file_exists(path string) bool {
    _, err := os.Stat(path)
    return err == nil
}

func __gors_index[T any](xs []T, i int64) int64 {
    if i < 0 || i >= int64(len(xs)) {
        fmt.Fprintf(os.Stderr, "gors: index %d out of bounds (len %d)\n", i, len(xs))
        os.Exit(1)
    }
    return i
}

func __gors_fmt_float(v float64) string {
    return strconv.FormatFloat(v, 'g', 15, 64)
}

func __gors_assert(condition bool, message string) {
    if !condition {
        fmt.Fprintln(os.Stderr, "gors: assertion failed:", message)
        os.Exit(1)
    }
}

func __gors_bytes_to_string(values []int64) string {
    bytes := make([]byte, len(values))
    for i, n := range values {
        if n < 1 || n > 255 {
            fmt.Fprintln(os.Stderr, "gors: bytes_to_string requires bytes in 1..255")
            os.Exit(1)
        }
        bytes[i] = byte(n)
    }
    return string(bytes)
}

func __gors_slice_bounds(low, high, n int64) {
    if low < 0 || high < low || high > n {
        fmt.Fprintf(os.Stderr, "gors: slice bounds out of range [%d:%d] (len %d)\n", low, high, n)
        os.Exit(1)
    }
}

func __gors_slice[T any](xs []T, low, high int64) []T {
    __gors_slice_bounds(low, high, int64(len(xs)))
    out := make([]T, high-low)
    copy(out, xs[low:high])
    return out
}

func __gors_string_slice(s string, low, high int64) string {
    __gors_slice_bounds(low, high, int64(len(s)))
    return s[low:high]
}

`)
	for _, sd := range prog.Structs {
		g.genStruct(sd)
	}
	for _, t := range mono {
		g.genMono(t)
		if sema.MonoName(t) == "Result_Slice_int64_str" {
			g.out.WriteString(`func __gors_read_bytes(path string) Result_Slice_int64_str {
    data, err := os.ReadFile(path)
    if err != nil {
        return Result_Slice_int64_str{err: "could not read file"}
    }
    values := make([]int64, len(data))
    for i, b := range data {
        values[i] = int64(b)
    }
    return Result_Slice_int64_str{ok: true, val: values}
}

`)
		}
		if sema.MonoName(t) == "Result_bool_str" {
			g.out.WriteString(`func __gors_write_text(path, text string) Result_bool_str {    failure := Result_bool_str{err: "could not write file"}
    if path == "" {
        return failure
    }
    file, err := os.CreateTemp(filepath.Dir(path), ".gors-tmp-*")
    if err != nil {
        return failure
    }
    _, writeErr := file.WriteString(text)
    closeErr := file.Close()
    if writeErr != nil || closeErr != nil || os.Rename(file.Name(), path) != nil {
        os.Remove(file.Name())
        return failure
    }
    return Result_bool_str{ok: true, val: true}
}

`)
			g.out.WriteString(`func __gors_remove_file(path string) Result_bool_str {
    if err := os.Remove(path); err != nil {
        return Result_bool_str{err: "could not remove file"}
    }
    return Result_bool_str{ok: true, val: true}
}

`)
		}
		if sema.MonoName(t) == "Result_int64_str" {
			g.out.WriteString(`func __gors_parse_int(s string) Result_int64_str {
    v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
    if err != nil {
        return Result_int64_str{err: "not an integer"}
    }
    return Result_int64_str{ok: true, val: v}
}

`)
		}
		if sema.MonoName(t) == "Result_str_str" {
			g.out.WriteString(`func __gors_read_text(path string) Result_str_str {
    data, err := os.ReadFile(path)
    if err != nil {
        return Result_str_str{err: "could not read file"}
    }
    return Result_str_str{ok: true, val: string(data)}
}

`)
		}
		if sema.MonoName(t) == "Option_str" {
			g.out.WriteString(`func __gors_env_var(name string) Option_str {
    value, ok := os.LookupEnv(name)
    if !ok {
        return Option_str{}
    }
    return Option_str{some: true, val: value}
}

`)
		}
		if sema.MonoName(t) == "Slice_int64" {
			g.out.WriteString(`func __gors_sort_ints(xs *[]int64) {
    sort.Slice(*xs, func(i, j int) bool { return (*xs)[i] < (*xs)[j] })
}

`)
		}
		if sema.MonoName(t) == "Slice_str" {
			g.out.WriteString(`func __gors_sort_strings(xs *[]string) {
    sort.Strings(*xs)
}

`)
		}
	}
	if info.UsesNativeC {
		g.out.WriteString(nativeRuntime)
	}
	for _, fn := range prog.Funcs {
		g.genFunc(fn)
	}

	// The prelude imports are always present; keep them referenced even when a
	// program does not use them.
	g.line("var _ = fmt.Println")
	g.line("var _ = strconv.FormatFloat")
	g.line("var _ = strings.TrimSpace")
	g.line("var _ = sort.Ints")
	g.line("var _ = math.Sqrt")

	return g.out.String(), nil
}

type gen struct {
	out     *bytes.Buffer
	pending bytes.Buffer
	info    *sema.Info
	ind     int
	tmp     int
	retType sema.Type

	scopes []map[string]bool // used flags per block
}

func (g *gen) temp() string {
	g.tmp++
	return fmt.Sprintf("_t%d", g.tmp)
}

func (g *gen) flush() {
	if g.pending.Len() == 0 {
		return
	}
	g.out.Write(g.pending.Bytes())
	g.pending.Reset()
}

func (g *gen) line(format string, args ...any) {
	g.flush()
	if format == "" {
		g.out.WriteString("\n")
		return
	}
	g.out.WriteString(strings.Repeat("\t", g.ind))
	fmt.Fprintf(g.out, format, args...)
	g.out.WriteString("\n")
}

// emitPending queues a statement that must run before the current one.
func (g *gen) emitPending(format string, args ...any) {
	g.emitPendingAt(0, format, args...)
}

func (g *gen) emitPendingAt(extra int, format string, args ...any) {
	g.pending.WriteString(strings.Repeat("\t", g.ind+extra))
	fmt.Fprintf(&g.pending, format, args...)
	g.pending.WriteString("\n")
}

func (g *gen) push() { g.scopes = append(g.scopes, map[string]bool{}) }
func (g *gen) pop()  { g.scopes = g.scopes[:len(g.scopes)-1] }

func (g *gen) declare(name string) {
	if len(g.scopes) > 0 {
		g.scopes[len(g.scopes)-1][name] = false
	}
}

func (g *gen) use(name string) {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		if _, ok := g.scopes[i][name]; ok {
			g.scopes[i][name] = true
			return
		}
	}
}

// --- declarations ---

func (g *gen) genStruct(sd *ast.StructDecl) {
	st := g.info.Structs[sd.Name]
	g.line("type %s struct {", mangle(sd.Name))
	g.ind++
	for _, f := range sd.Fields {
		g.line("%s %s", fieldName(f.Name), goType(st.Fields[f.Name]))
	}
	g.ind--
	g.line("}")
	g.line("")
}

func (g *gen) genMono(t sema.Type) {
	name := sema.MonoName(t)
	switch tt := t.(type) {
	case *sema.OptionT:
		g.line("type %s struct {", name)
		g.ind++
		g.line("some bool")
		g.line("val %s", goType(tt.Elem))
		g.ind--
		g.line("}")
		g.line("")
	case *sema.ResultT:
		g.line("type %s struct {", name)
		g.ind++
		g.line("ok bool")
		g.line("val %s", goType(tt.Ok))
		g.line("err %s", goType(tt.Err))
		g.ind--
		g.line("}")
		g.line("")
	}
}

func (g *gen) funcSig(fn *ast.FuncDecl) (*sema.FuncSig, int) {
	if fn.Recv != nil {
		rt, ok := g.resolveType(fn.Recv.Type)
		if !ok {
			return nil, 0
		}
		base := rt
		if p, isPtr := base.(*sema.Ptr); isPtr {
			base = p.Elem
		}
		st, ok := base.(*sema.StructT)
		if !ok {
			return nil, 0
		}
		return g.info.Methods[st.Name][fn.Name], 1
	}
	return g.info.Funcs[fn.Name], 0
}

func (g *gen) resolveType(te ast.TypeExpr) (sema.Type, bool) {
	switch t := te.(type) {
	case *ast.NamedType:
		switch t.Name {
		case "int":
			return sema.Int, true
		case "float":
			return sema.Float, true
		case "bool":
			return sema.Bool, true
		case "string":
			return sema.String, true
		}
		if st, ok := g.info.Structs[t.Name]; ok {
			return st, true
		}
	case *ast.PtrType:
		if e, ok := g.resolveType(t.Elem); ok {
			return &sema.Ptr{Elem: e, Mut: t.Mut}, true
		}
	case *ast.SliceType:
		if e, ok := g.resolveType(t.Elem); ok {
			return &sema.Slice{Elem: e}, true
		}
	}
	return nil, false
}

func (g *gen) genFunc(fn *ast.FuncDecl) {
	sig, offset := g.funcSig(fn)
	if sig == nil {
		return
	}

	var params []string
	for i, p := range fn.Params {
		params = append(params, mangle(p.Name)+" "+goType(sig.Params[i+offset]))
	}
	ret := ""
	if fn.Ret != nil {
		ret = " " + goType(sig.Ret)
	}

	entry := fn.Recv == nil && fn.Name == "main"
	entryArgs := entry && len(fn.Params) == 1
	if entry && sig.Ret != sema.VoidT {
		g.line("func main() { os.Exit(int(__gors_main() & 255)) }")
		g.line("func __gors_main() int64 {")
	} else if entry {
		g.line("func main() {")
	} else if fn.Recv != nil {
		rt, _ := g.resolveType(fn.Recv.Type)
		g.line("func (%s %s) %s(%s)%s {", mangle(fn.Recv.Name), goType(rt),
			mangle(fn.Name), strings.Join(params, ", "), ret)
	} else {
		g.line("func %s(%s)%s {", mangle(fn.Name), strings.Join(params, ", "), ret)
	}

	g.retType = sig.Ret
	g.ind++
	g.push()
	if fn.Recv != nil {
		g.declare(mangle(fn.Recv.Name))
		g.use(mangle(fn.Recv.Name))
	}
	for _, p := range fn.Params {
		if entryArgs {
			if p.Name == "_" {
				continue
			}
			g.line("%s := append([]string(nil), os.Args[1:]...)", mangle(p.Name))
		}
		g.declare(mangle(p.Name))
		if !entryArgs {
			g.use(mangle(p.Name))
		}
	}
	for _, s := range fn.Body.Stmts {
		g.genStmt(s)
	}
	g.emitUnused()
	g.pop()
	g.ind--
	g.line("}")
	g.line("")
}

func (g *gen) emitUnused() {
	if len(g.scopes) == 0 {
		return
	}
	scope := g.scopes[len(g.scopes)-1]
	var unused []string
	for name, used := range scope {
		if !used {
			unused = append(unused, name)
		}
	}
	if len(unused) == 0 {
		return
	}
	sortStrings(unused)
	g.line("_ = %s", strings.Join(unused, "; _ = "))
	// The names are referenced now; a second call must not repeat them, and a
	// block that ends with a return keeps the return as its last statement.
	for _, name := range unused {
		scope[name] = true
	}
}

// --- statements ---

func (g *gen) genStmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		gt := "int64"
		if t, ok := g.info.LetTypes[st]; ok {
			gt = goType(t)
		}
		name := mangle(st.Name)
		if name == "_" {
			g.line("_ = %s", g.expr(st.Value))
			return
		}
		g.line("var %s %s = %s", name, gt, g.expr(st.Value))
		g.declare(name)
		g.line("_ = %s", name)
		g.use(name)

	case *ast.AssignStmt:
		g.line("%s = %s", g.expr(st.Target), g.expr(st.Value))

	case *ast.ExprStmt:
		if _, void := g.info.ExprTypes[st.X].(*sema.Void); void {
			g.line("%s", g.expr(st.X))
		} else {
			g.line("_ = %s", g.expr(st.X))
		}

	case *ast.ReturnStmt:
		if st.X == nil {
			g.line("return")
		} else {
			g.line("return %s", g.expr(st.X))
		}

	case *ast.IfStmt:
		g.line("if %s {", g.expr(st.Cond))
		g.ind++
		g.push()
		for _, s := range st.Then.Stmts {
			g.genStmt(s)
		}
		g.emitUnused()
		g.pop()
		g.ind--
		g.genElse(st.Else)

	case *ast.MatchStmt:
		g.genMatch(st)
	case *ast.IfLetStmt:
		g.genIfLet(st)

	case *ast.WhileStmt:
		g.line("for {")
		g.ind++
		g.line("if !(%s) { break }", g.expr(st.Cond))
		g.push()
		for _, s := range st.Body.Stmts {
			g.genStmt(s)
		}
		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")

	case *ast.BreakStmt:
		g.line("break")

	case *ast.ContinueStmt:
		g.line("continue")

	case *ast.ForStmt:
		iterT := g.info.ExprTypes[st.Iter]
		isRef := false
		if _, ok := iterT.(*sema.Ptr); ok {
			isRef = true
		}

		g.line("{")
		g.ind++
		g.push()

		tmpPtr := g.temp()
		if isRef {
			g.line("%s := %s", tmpPtr, g.expr(st.Iter))
		} else if sema.IsPlace(st.Iter) {
			g.line("%s := &%s", tmpPtr, g.expr(st.Iter))
		} else {
			iterVal := g.temp()
			g.line("%s := %s", iterVal, g.expr(st.Iter))
			g.line("%s := &%s", tmpPtr, iterVal)
		}

		tmpLen := g.temp()
		g.line("%s := int64(len(*%s))", tmpLen, tmpPtr)

		tmpIdx := g.temp()
		g.line("for %s := int64(0); %s < %s; %s++ {", tmpIdx, tmpIdx, tmpLen, tmpIdx)
		g.ind++
		g.push()

		if st.Key != "" && st.Key != "_" {
			keyName := mangle(st.Key)
			g.line("%s := %s", keyName, tmpIdx)
			g.use(keyName)
		}
		if st.Value != "" && st.Value != "_" {
			vt := g.info.ForTypes[st]
			valName := mangle(st.Value)
			if _, isRefVal := vt.(*sema.Ptr); isRefVal {
				g.line("%s := &(*%s)[%s]", valName, tmpPtr, tmpIdx)
			} else {
				g.line("%s := (*%s)[%s]", valName, tmpPtr, tmpIdx)
			}
			g.use(valName)
		}

		for _, s := range st.Body.Stmts {
			g.genStmt(s)
		}

		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")

		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")

	case *ast.Block:
		g.line("{")
		g.ind++
		g.push()
		for _, s := range st.Stmts {
			g.genStmt(s)
		}
		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")
	}
}

func (g *gen) genElse(e ast.Stmt) {
	if e == nil {
		g.line("}")
		return
	}
	switch el := e.(type) {
	case *ast.IfStmt:
		g.line("} else {")
		g.ind++
		g.genIfInline(el)
		g.ind--
		g.line("}")
	case *ast.IfLetStmt:
		// `else if let` needs a nested if statement.
		g.line("} else {")
		g.ind++
		g.push()
		g.genIfLet(el)
		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")
	case *ast.Block:
		g.line("} else {")
		g.ind++
		g.push()
		for _, s := range el.Stmts {
			g.genStmt(s)
		}
		g.emitUnused()
		g.pop()
		g.ind--
		g.line("}")
	}
}

func (g *gen) genIfInline(st *ast.IfStmt) {
	g.line("if %s {", g.expr(st.Cond))
	g.ind++
	g.push()
	for _, s := range st.Then.Stmts {
		g.genStmt(s)
	}
	g.emitUnused()
	g.pop()
	g.ind--
	g.genElse(st.Else)
}

func (g *gen) genIfLet(st *ast.IfLetStmt) {
	vt, ok := g.info.ExprTypes[st.Value]
	if !ok {
		return
	}
	gt := goType(vt)
	byRef := false
	if ptr, ok := vt.(*sema.Ptr); ok {
		byRef = true
		vt = ptr.Elem
		gt = goType(vt)
	}
	tmp := g.temp()
	if byRef {
		g.line("var %s *%s = %s", tmp, gt, g.expr(st.Value))
	} else {
		g.line("var %s %s = %s", tmp, gt, g.expr(st.Value))
	}
	base := tmp
	if byRef {
		base = "(*" + tmp + ")"
	}

	cond, field := base+".some", "val"
	switch st.Kind {
	case "Some":
		cond, field = base+".some", "val"
	case "Ok":
		cond, field = base+".ok", "val"
	case "Err":
		cond, field = "!"+base+".ok", "err"
	}

	g.line("if %s {", cond)
	g.ind++
	g.push()
	if st.Name == "_" {
		if !byRef {
			g.line("_ = %s.%s", base, field)
		}
	} else if byRef {
		g.line("%s := &%s.%s", mangle(st.Name), base, field)
		g.declare(mangle(st.Name))
		g.line("_ = %s", mangle(st.Name))
		g.use(mangle(st.Name))
	} else {
		g.line("%s := %s.%s", mangle(st.Name), base, field)
		g.declare(mangle(st.Name))
		g.line("_ = %s", mangle(st.Name))
		g.use(mangle(st.Name))
	}
	for _, s := range st.Then.Stmts {
		g.genStmt(s)
	}
	g.emitUnused()
	g.pop()
	g.ind--
	g.genElse(st.Else)
}

// --- expressions ---

func (g *gen) expr(e ast.Expr) string {
	value := g.rawExpr(e)
	if _, call := e.(*ast.Call); call {
		if t := g.info.ExprTypes[e]; t != nil {
			if _, void := t.(*sema.Void); !void {
				tmp := g.temp()
				g.line("var %s %s = %s", tmp, goType(t), value)
				return tmp
			}
		}
	}
	return value
}

func (g *gen) rawExpr(e ast.Expr) string {
	switch ex := e.(type) {
	case *ast.IntLit:
		return strconv.FormatInt(ex.Value, 10)
	case *ast.FloatLit:
		return strconv.FormatFloat(ex.Value, 'g', -1, 64)
	case *ast.StringLit:
		return strconv.Quote(ex.Value)
	case *ast.BoolLit:
		if ex.Value {
			return "true"
		}
		return "false"

	case *ast.Ident:
		if ex.Name == "None" {
			if t, ok := g.info.ExprTypes[ex]; ok {
				return sema.MonoName(t) + "{}"
			}
			return "/* None */"
		}
		name := mangle(ex.Name)
		g.use(name)
		return name

	case *ast.MatchExpr:
		retT := g.info.ExprTypes[ex]
		tmp := g.temp()
		g.line("var %s %s", tmp, goType(retT))
		t := g.info.ExprTypes[ex.Value]
		byRef := false
		if ptr, ok := t.(*sema.Ptr); ok {
			byRef = true
			t = ptr.Elem
		}
		valTmp := g.temp()
		if byRef {
			g.line("var %s *%s = %s", valTmp, goType(t), g.expr(ex.Value))
		} else {
			g.line("var %s %s = %s", valTmp, goType(t), g.expr(ex.Value))
		}
		place := valTmp
		if byRef {
			place = "(*" + valTmp + ")"
		}
		g.genArmChain(ex.Arms, 0, place, t, byRef, func(arm *ast.MatchArm) {
			g.genMatchArmValue(arm, tmp)
		})
		return tmp

	case *ast.Unary:
		return "(" + ex.Op + g.expr(ex.X) + ")"

	case *ast.Binary:
		left := g.expr(ex.X)
		if ex.Op == "&&" || ex.Op == "||" {
			tmp := g.temp()
			g.line("%s := %s", tmp, left)
			cond := tmp
			if ex.Op == "||" {
				cond = "!" + tmp
			}
			g.line("if %s {", cond)
			g.ind++
			right := g.expr(ex.Y)
			g.line("%s = %s", tmp, right)
			g.ind--
			g.line("}")
			return tmp
		}
		return "(" + left + " " + ex.Op + " " + g.expr(ex.Y) + ")"

	case *ast.AddrOf:
		return "&" + g.expr(ex.X)

	case *ast.Field:
		if g.info.MethodSel[ex] {
			return g.expr(ex.X) + "." + mangle(ex.Name)
		}
		return g.expr(ex.X) + "." + fieldName(ex.Name)

	case *ast.Index:
		base := g.expr(ex.X)
		if _, isPtr := g.info.ExprTypes[ex.X].(*sema.Ptr); isPtr {
			base = "(*" + base + ")"
		}
		return base + "[__gors_index(" + base + ", " + g.expr(ex.Idx) + ")]"

	case *ast.SliceExpr:
		xt := g.info.ExprTypes[ex.X]
		var base string
		if _, ok := xt.(*sema.Ptr); ok {
			base = "(*" + g.expr(ex.X) + ")"
		} else {
			base = g.expr(ex.X)
		}
		// Capture the input before evaluating bounds, including calls that may
		// mutate the original slice variable.
		tmp := g.temp()
		g.line("%s := %s", tmp, base)
		base = tmp
		lowStr := "int64(0)"
		if ex.Low != nil {
			lowStr = g.expr(ex.Low)
		}
		highStr := "int64(len(" + base + "))"
		if ex.High != nil {
			highStr = g.expr(ex.High)
		}
		helper := "__gors_slice"
		if xt == sema.String {
			helper = "__gors_string_slice"
		}
		return helper + "(" + base + ", " + lowStr + ", " + highStr + ")"

	case *ast.StructLit:
		var parts []string
		for _, fi := range ex.Fields {
			parts = append(parts, fieldName(fi.Name)+": "+g.expr(fi.Value))
		}
		return mangle(ex.Type) + "{" + strings.Join(parts, ", ") + "}"

	case *ast.SliceLit:
		return g.sliceLit(ex)

	case *ast.TryExpr:
		return g.lowerTry(ex)

	case *ast.Call:
		return g.call(ex)
	}
	return "0"
}

func (g *gen) call(ex *ast.Call) string {
	if id, ok := ex.Fn.(*ast.Ident); ok {
		if _, isUser := g.info.Funcs[id.Name]; isUser {
			return g.expr(ex.Fn) + "(" + g.args(ex.Args) + ")"
		}
		switch id.Name {
		case "Some":
			rt, ok := g.info.ExprTypes[ex].(*sema.OptionT)
			if !ok {
				return "/* Some */"
			}
			return sema.MonoName(rt) + "{some: true, val: " + g.args(ex.Args) + "}"
		case "Ok", "Err":
			rt, ok := g.info.ExprTypes[ex].(*sema.ResultT)
			if !ok {
				return "/* Ok/Err */"
			}
			if id.Name == "Ok" {
				return sema.MonoName(rt) + "{ok: true, val: " + g.args(ex.Args) + "}"
			}
			return sema.MonoName(rt) + "{err: " + g.args(ex.Args) + "}"
		case "println":
			return "fmt.Println(" + g.printArgs(ex.Args) + ")"
		case "print":
			return "fmt.Print(" + g.printArgs(ex.Args) + ")"
		case "eprintln":
			args := g.printArgs(ex.Args)
			if args == "" {
				return "fmt.Fprintln(os.Stderr)"
			}
			return "fmt.Fprintln(os.Stderr, " + args + ")"
		case "assert":
			condition := g.temp()
			g.emitPending("%s := %s", condition, g.expr(ex.Args[0]))
			return "__gors_assert(" + condition + ", " + g.expr(ex.Args[1]) + ")"
		case "read_bytes":
			return "__gors_read_bytes(" + g.expr(ex.Args[0]) + ")"
		case "write_text":
			return "__gors_write_text(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "bytes_to_string":
			return "__gors_bytes_to_string(" + g.expr(ex.Args[0]) + ")"
		case "native_c":
			source := g.expr(ex.Args[0])
			output := g.expr(ex.Args[1])
			cc := g.expr(ex.Args[2])
			opt := g.expr(ex.Args[3])
			args := g.expr(ex.Args[4])
			return "__gors_native_c(" + source + ", " + output + ", " + cc + ", " + opt + ", " + args + ")"
		case "len":
			if len(ex.Args) == 1 {
				if _, isSlice := g.info.ExprTypes[ex.Args[0]].(*sema.Slice); isSlice {
					return "int64(len(" + g.expr(ex.Args[0]) + "))"
				}
			}
			return "int64(len(" + g.args(ex.Args) + "))"
		case "push":
			ptr := g.temp()
			g.line("%s := %s", ptr, g.expr(ex.Args[0]))
			return "*" + ptr + " = append(*" + ptr + ", " + g.expr(ex.Args[1]) + ")"
		case "box":
			bt, ok := g.info.ExprTypes[ex].(*sema.BoxT)
			if !ok {
				return "/* box */"
			}
			return "__gors_box[" + goType(bt.Elem) + "](" + g.expr(ex.Args[0]) + ")"
		case "trim":
			return "strings.TrimSpace(" + g.expr(ex.Args[0]) + ")"
		case "contains":
			return "strings.Contains(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "starts_with":
			return "strings.HasPrefix(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "ends_with":
			return "strings.HasSuffix(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "to_upper":
			return "strings.ToUpper(" + g.expr(ex.Args[0]) + ")"
		case "to_lower":
			return "strings.ToLower(" + g.expr(ex.Args[0]) + ")"
		case "replace":
			return "__gors_replace(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ", " + g.expr(ex.Args[2]) + ")"
		case "split":
			return "__gors_split(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "join":
			return "strings.Join(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "parse_int":
			return "__gors_parse_int(" + g.expr(ex.Args[0]) + ")"
		case "int_to_string":
			return "strconv.FormatInt(" + g.expr(ex.Args[0]) + ", 10)"
		case "abs":
			return "__gors_abs(" + g.expr(ex.Args[0]) + ")"
		case "min":
			return "__gors_min(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "max":
			return "__gors_max(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "sqrt":
			return "math.Sqrt(" + g.expr(ex.Args[0]) + ")"
		case "floor":
			return "math.Floor(" + g.expr(ex.Args[0]) + ")"
		case "ceil":
			return "math.Ceil(" + g.expr(ex.Args[0]) + ")"
		case "pow":
			return "math.Pow(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "file_exists":
			return "__gors_file_exists(" + g.expr(ex.Args[0]) + ")"
		case "read_text":
			return "__gors_read_text(" + g.expr(ex.Args[0]) + ")"
		case "remove_file":
			return "__gors_remove_file(" + g.expr(ex.Args[0]) + ")"
		case "env_var":
			return "__gors_env_var(" + g.expr(ex.Args[0]) + ")"
		case "exit":
			return "func() int64 { os.Exit(int(" + g.expr(ex.Args[0]) + ")); return 0 }()"
		case "sort_ints":
			return "__gors_sort_ints(" + g.expr(ex.Args[0]) + ")"
		case "sort_strings":
			return "__gors_sort_strings(" + g.expr(ex.Args[0]) + ")"
		case "unbox":
			return "*(" + g.expr(ex.Args[0]) + ")"

		}
	}
	return g.expr(ex.Fn) + "(" + g.args(ex.Args) + ")"
}

func (g *gen) sliceLit(ex *ast.SliceLit) string {
	sl, ok := g.info.ExprTypes[ex].(*sema.Slice)
	if !ok {
		return "nil"
	}
	var parts []string
	for _, e := range ex.Elems {
		parts = append(parts, g.expr(e))
	}
	return "[]" + goType(sl.Elem) + "{" + strings.Join(parts, ", ") + "}"
}

// lowerTry turns `expr?` into statements plus a value reference.
func (g *gen) lowerTry(ex *ast.TryExpr) string {
	rt, ok := g.info.ExprTypes[ex.X].(*sema.ResultT)
	if !ok {
		return "0"
	}
	gt := goType(rt)
	inner := g.expr(ex.X)
	tmp := g.temp()
	g.emitPending("var %s %s = %s", tmp, gt, inner)
	g.emitPending("if !%s.ok {", tmp)
	g.emitPendingAt(1, "return %s{err: %s.err}", goType(g.retType), tmp)
	g.emitPending("}")
	return tmp + ".val"
}

func (g *gen) args(args []ast.Expr) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = g.expr(a)
	}
	return strings.Join(parts, ", ")
}

// printArgs renders println/print arguments, dereferencing references so that
// `println(r)` prints the pointed-to value rather than an address.
func (g *gen) printArgs(args []ast.Expr) string {
	parts := make([]string, len(args))
	for i, a := range args {
		s := g.expr(a)
		if t, ok := g.info.ExprTypes[a]; ok {
			if p, isPtr := t.(*sema.Ptr); isPtr {
				s = "*(" + s + ")"
				t = p.Elem
			}
			if b, isBasic := t.(*sema.Basic); isBasic && b.Name == "float" {
				s = "__gors_fmt_float(" + s + ")"
			}
		}
		parts[i] = s
	}
	return strings.Join(parts, ", ")
}

func goType(t sema.Type) string {
	switch tt := t.(type) {
	case *sema.Basic:
		switch tt.Name {
		case "int":
			return "int64"
		case "float":
			return "float64"
		case "bool":
			return "bool"
		case "string":
			return "string"
		}
		return "int64"
	case *sema.StructT:
		return mangle(tt.Name)
	case *sema.Ptr:
		return "*" + goType(tt.Elem)
	case *sema.Slice:
		return "[]" + goType(tt.Elem)
	case *sema.OptionT, *sema.ResultT:
		return sema.MonoName(tt)
	case *sema.BoxT:
		return "*" + goType(tt.Elem)
	}
	return "int64"
}

// --- naming ---

func fieldName(name string) string { return "__gors_field_" + name }
func mangle(name string) string {
	if name == "main" || name == "_" || name == "" {
		return name
	}
	return "__gors_user_" + name
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// goBind is a value a match pattern binds.
type goBind struct {
	name string
	typ  sema.Type
	expr string
}

// patternCond lowers p against the Go place expression subject of type t.
// When byRef is set the place is borrowed, so a binding introduces a pointer.
func (g *gen) patternCond(p ast.Pattern, subject string, t sema.Type, byRef bool, binds *[]goBind) []string {
	switch pt := p.(type) {
	case *ast.WildcardPat:
		if !byRef {
			*binds = append(*binds, goBind{name: "_", typ: t, expr: subject})
		}
		return nil

	case *ast.BindingPat:
		if byRef {
			*binds = append(*binds, goBind{name: pt.Name, typ: &sema.Ptr{Elem: t}, expr: "&(" + subject + ")"})
			return nil
		}
		*binds = append(*binds, goBind{name: pt.Name, typ: t, expr: subject})
		return nil

	case *ast.LiteralPat:
		return []string{"(" + subject + " == " + g.expr(pt.Value) + ")"}

	case *ast.VariantPat:
		payload, hasPayload, ok := sema.VariantPayload(t, pt.Kind)
		if !ok {
			return nil
		}
		var cond, field string
		switch t.(type) {
		case *sema.OptionT:
			if pt.Kind == "Some" {
				cond, field = subject+".some", "val"
			} else {
				cond = "!" + subject + ".some"
			}
		case *sema.ResultT:
			if pt.Kind == "Ok" {
				cond, field = subject+".ok", "val"
			} else {
				cond, field = "!"+subject+".ok", "err"
			}
		}
		conds := []string{cond}
		if hasPayload && pt.Arg != nil {
			conds = append(conds, g.patternCond(pt.Arg, subject+"."+field, payload, byRef, binds)...)
		}
		return conds
	}
	return nil
}

// bindPattern declares the bindings of a match arm in the current scope.
func (g *gen) bindPattern(binds []goBind) {
	for _, b := range binds {
		if b.name == "_" {
			g.line("_ = %s", b.expr)
			continue
		}
		name := mangle(b.name)
		g.line("%s := %s", name, b.expr)
		g.declare(name)
	}
}

// genArmChain emits arms[idx:] as an if/else chain. The last arm becomes the
// unconditional else, so a match whose arms all return is itself a terminating
// statement for the Go compiler. A guarded arm nests the remaining chain in
// its else branch, which is what lets a failed guard fall through.
func (g *gen) genArmChain(arms []*ast.MatchArm, idx int, subject string, t sema.Type, byRef bool, emit func(*ast.MatchArm)) {
	arm := arms[idx]
	var binds []goBind
	conds := g.patternCond(arm.Pat, subject, t, byRef, &binds)
	if idx == len(arms)-1 || len(conds) == 0 {
		g.push()
		g.bindPattern(binds)
		emit(arm)
		g.emitUnused()
		g.pop()
		return
	}
	g.line("if %s {", strings.Join(conds, " && "))
	g.ind++
	g.push()
	g.bindPattern(binds)
	if arm.Guard != nil {
		g.line("if %s {", g.expr(arm.Guard))
		g.ind++
		g.push()
		if arm.Body != nil && ast.Terminates(arm.Body) {
			// Keep the return as the last statement of the block.
			g.emitUnused()
		}
		emit(arm)
		g.emitUnused()
		g.pop()
		g.ind--
		g.line("} else {")
		g.ind++
		g.genArmChain(arms, idx+1, subject, t, byRef, emit)
		g.ind--
		g.line("}")
	} else {
		if arm.Body != nil && ast.Terminates(arm.Body) {
			g.emitUnused()
		}
		emit(arm)
	}
	g.emitUnused()
	g.pop()
	g.ind--
	g.line("} else {")
	g.ind++
	g.genArmChain(arms, idx+1, subject, t, byRef, emit)
	g.ind--
	g.line("}")
}

func (g *gen) genMatch(st *ast.MatchStmt) {
	t := g.info.ExprTypes[st.Value]
	byRef := false
	if ptr, ok := t.(*sema.Ptr); ok {
		byRef = true
		t = ptr.Elem
	}
	tmp := g.temp()
	if byRef {
		g.line("var %s *%s = %s", tmp, goType(t), g.expr(st.Value))
	} else {
		g.line("var %s %s = %s", tmp, goType(t), g.expr(st.Value))
	}
	place := tmp
	if byRef {
		place = "(*" + tmp + ")"
	}
	g.genArmChain(st.Arms, 0, place, t, byRef, func(arm *ast.MatchArm) {
		for _, s := range arm.Body.Stmts {
			g.genStmt(s)
		}
	})
}

// genMatchArmValue emits the value an arm of a match expression produces.
func (g *gen) genMatchArmValue(arm *ast.MatchArm, dst string) {
	if arm.Body != nil {
		for _, s := range arm.Body.Stmts {
			g.genStmt(s)
		}
	}
	if arm.Expr != nil {
		g.line("%s = %s", dst, g.expr(arm.Expr))
	}
}

