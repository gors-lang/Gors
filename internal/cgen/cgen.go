// Package cgen lowers a checked GoRs program to C23.
//
// This is the "fast" backend: no runtime, no GC, no goroutine scheduler.
// The generated C is compiled with -std=c23 -O2 and produces the same machine
// code a hand-written C program would.
//
// Memory: every owning value (string, slice, struct/option/result containing
// them) is released at the end of its scope and on every return path. GoRs has
// move semantics, so there is exactly one owner at any time and no refcounts
// are needed.
package cgen

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	bootstrapcgen "gors/bootstrap/cgen"
	"gors/internal/ast"
	"gors/internal/sema"
)

const prelude = `#include <math.h>
#include <stdio.h>
#include <stdint.h>
#include <string.h>
#include <stdlib.h>
#include <ctype.h>
#include <errno.h>

typedef char* gors_str;

[[maybe_unused]] static void gors_assert(bool condition, const char* message) {
    if (!condition) {
        fprintf(stderr, "gors: assertion failed: %s\n", message);
        exit(1);
    }
}

[[maybe_unused]] static int64_t gors_div(int64_t a, int64_t b) {
    if (b == 0) {
        fputs("gors: division by zero\n", stderr);
        exit(1);
    }
    if (a == INT64_MIN && b == -1) return INT64_MIN;
    return a / b;
}

[[maybe_unused]] static int64_t gors_rem(int64_t a, int64_t b) {
    if (b == 0) {
        fputs("gors: division by zero\n", stderr);
        exit(1);
    }
    if (a == INT64_MIN && b == -1) return 0;
    return a % b;
}

[[maybe_unused]] static const char* gors_fmt_float(double n, char* buf, size_t cap) {
    if (isnan(n)) return "NaN";
    if (isinf(n)) return n < 0 ? "-Inf" : "+Inf";
    snprintf(buf, cap, "%.15g", n);
    return buf;
}

static inline void gors_oom(void) {
    fputs("gors: out of memory\n", stderr);
    exit(1);
}

// Allocation accounting: set GORS_LEAKCHECK=1 to report leaks at exit.
static int64_t gors_live_allocs = 0;

static void gors_leak_report(void) {
    const char* flag = getenv("GORS_LEAKCHECK");
    if (flag && flag[0] == '1' && gors_live_allocs != 0) {
        fprintf(stderr, "gors: %lld leaked allocation(s)\n",
                (long long)gors_live_allocs);
    }
}

static void* gors_malloc(size_t n) {
    static int registered = 0;
    if (!registered) { atexit(gors_leak_report); registered = 1; }
    void* p = malloc(n);
    if (!p) gors_oom();
    gors_live_allocs++;
    return p;
}

static void gors_free(void* p) {
    if (!p) return;
    gors_live_allocs--;
    free(p);
}

static void* gors_realloc(void* p, size_t n) {
    if (!p) return gors_malloc(n);
    void* q = realloc(p, n);
    if (!q) gors_oom();
    return q;
}

[[maybe_unused]] static gors_str gors_str_new(const char* s) {
    size_t n = strlen(s) + 1;
    char* p = (char*)gors_malloc(n);
    if (!p) gors_oom();
    memcpy(p, s, n);
    return p;
}

[[maybe_unused]] static void gors_str_drop(gors_str s) {
    gors_free(s);
}

[[maybe_unused]] static int gors_str_eq(gors_str a, gors_str b) {
    return strcmp(a, b) == 0;
}

// --- standard library: strings, math, environment ---

[[maybe_unused]] static gors_str gors_str_range(const char* s, size_t n) {
    char* p = (char*)gors_malloc(n + 1);
    memcpy(p, s, n);
    p[n] = '\0';
    return p;
}

[[maybe_unused]] static gors_str gors_trim(gors_str s) {
    size_t n = strlen(s), a = 0, b = n;
    while (a < b && isspace((unsigned char)s[a])) a++;
    while (b > a && isspace((unsigned char)s[b - 1])) b--;
    return gors_str_range(s + a, b - a);
}

[[maybe_unused]] static bool gors_contains(gors_str s, gors_str sub) {
    return strstr(s, sub) != 0;
}

[[maybe_unused]] static bool gors_starts_with(gors_str s, gors_str p) {
    return strncmp(s, p, strlen(p)) == 0;
}

[[maybe_unused]] static bool gors_ends_with(gors_str s, gors_str p) {
    size_t n = strlen(s), m = strlen(p);
    if (m > n) return false;
    return strcmp(s + n - m, p) == 0;
}

[[maybe_unused]] static gors_str gors_case(gors_str s, bool upper) {
    size_t n = strlen(s);
    char* p = (char*)gors_malloc(n + 1);
    for (size_t i = 0; i < n; i++) {
        unsigned char c = (unsigned char)s[i];
        p[i] = (char)(upper ? toupper(c) : tolower(c));
    }
    p[n] = '\0';
    return p;
}

[[maybe_unused]] static gors_str gors_replace(gors_str s, gors_str from, gors_str to) {
    size_t n = strlen(s), fn = strlen(from), tn = strlen(to);
    if (fn == 0) return gors_str_range(s, n);
    size_t count = 0;
    for (const char* p = s; (p = strstr(p, from)) != 0; p += fn) count++;
    char* out = (char*)gors_malloc(n + count * tn - count * fn + 1);
    char* w = out;
    const char* r = s;
    const char* hit;
    while ((hit = strstr(r, from)) != 0) {
        size_t chunk = (size_t)(hit - r);
        memcpy(w, r, chunk);
        w += chunk;
        memcpy(w, to, tn);
        w += tn;
        r = hit + fn;
    }
    size_t tail = strlen(r);
    memcpy(w, r, tail);
    w[tail] = '\0';
    return out;
}

[[maybe_unused]] static gors_str gors_int_to_string(int64_t v) {
    char buf[32];
    snprintf(buf, sizeof buf, "%lld", (long long)v);
    return gors_str_new(buf);
}

[[maybe_unused]] static int64_t gors_abs(int64_t v) { return v < 0 ? -v : v; }
[[maybe_unused]] static int64_t gors_min(int64_t a, int64_t b) { return a < b ? a : b; }
[[maybe_unused]] static int64_t gors_max(int64_t a, int64_t b) { return a > b ? a : b; }

[[maybe_unused]] static bool gors_file_exists(const char* path) {
    FILE* f = fopen(path, "rb");
    if (!f) return false;
    fclose(f);
    return true;
}

[[maybe_unused]] static void gors_sort_ints(int64_t* data, int64_t len) {
    for (int64_t i = 1; i < len; i++) {
        int64_t v = data[i], j = i - 1;
        while (j >= 0 && data[j] > v) { data[j + 1] = data[j]; j--; }
        data[j + 1] = v;
    }
}

[[maybe_unused]] static void gors_sort_strings(gors_str* data, int64_t len) {
    for (int64_t i = 1; i < len; i++) {
        gors_str v = data[i];
        int64_t j = i - 1;
        while (j >= 0 && strcmp(data[j], v) > 0) { data[j + 1] = data[j]; j--; }
        data[j + 1] = v;
    }
}

static inline void gors_bounds(int64_t i, int64_t n) {
    if (i < 0 || i >= n) {
        fprintf(stderr, "gors: index %lld out of bounds (len %lld)\n",
                (long long)i, (long long)n);
        exit(1);
    }
}

#define GORS_AT(s, i) (gors_bounds((i), (s).len), (s).data[(i)])

static inline void gors_slice_bounds(int64_t low, int64_t high, int64_t len) {
    if (low < 0 || high < low || high > len) {
        fprintf(stderr, "gors: slice bounds out of range [%lld:%lld] (len %lld)\n",
                (long long)low, (long long)high, (long long)len);
        exit(1);
    }
}

[[maybe_unused]] static gors_str gors_str_slice(gors_str s, int64_t low, int64_t high) {
    int64_t len = (int64_t)strlen(s);
    gors_slice_bounds(low, high, len);
    int64_t n = high - low;
    char* p = (char*)gors_malloc((size_t)n + 1);
    memcpy(p, s + low, (size_t)n);
    p[n] = '\0';
    return p;
}

static void* gors_dup(const void* src, int64_t n, size_t elem) {
    size_t bytes = (size_t)n * elem;
    void* out = gors_malloc(bytes ? bytes : 1);
    if (!out) gors_oom();
    if (bytes) memcpy(out, src, bytes);
    return out;
}

[[maybe_unused]] static gors_str gors_concat_impl(gors_str a, gors_str b) {
    size_t la = strlen(a), lb = strlen(b);
    char* out = (char*)gors_malloc(la + lb + 1);
    if (!out) gors_oom();
    memcpy(out, a, la);
    memcpy(out + la, b, lb + 1);
    return out;
}

[[maybe_unused]] static gors_str gors_concat(gors_str a, gors_str b) {
    return gors_concat_impl(a, b);
}
`

// Generate produces a complete C translation unit.
func Generate(prog *ast.Program, info *sema.Info) (string, error) {
	g := &gen{info: info, out: &bytes.Buffer{}}

	g.out.WriteString(prelude)
	g.out.WriteString("\n")

	// 1. Type definitions in dependency order (C needs complete types for
	// struct fields, so a plain forward declaration is not enough).
	mono := sema.MonoTypes(info)
	order := g.topoSort(prog, mono)
	for _, t := range order {
		g.line("typedef struct %s %s;", typeName(t), typeName(t))
	}
	g.out.WriteString("\n")
	for _, t := range order {
		g.genTypeDef(t)
	}
	g.out.WriteString("\n")

	// 2. Drop and push prototypes.
	for _, sd := range prog.Structs {
		if st, ok := info.Structs[sd.Name]; ok && structOwns(st) {
			g.line("[[maybe_unused]] static void %s_drop(%s* p);", mangle(sd.Name), mangle(sd.Name))
		}
	}
	for _, t := range mono {
		if box, ok := t.(*sema.BoxT); ok {
			g.line("[[maybe_unused]] static void %s_drop(%s** p);", sema.MonoName(box), cType(box.Elem))
			continue
		}
		if ownsValue(t) {
			g.line("[[maybe_unused]] static void %s_drop(%s* p);", sema.MonoName(t), sema.MonoName(t))
		}
		if sl, ok := t.(*sema.Slice); ok {
			g.line("[[maybe_unused]] static void %s_push(%s* s, %s v);",
				sema.MonoName(sl), sema.MonoName(sl), cType(sl.Elem))
			g.line("[[maybe_unused]] static %s %s_slice(%s s, int64_t low, int64_t high);",
				sema.MonoName(sl), sema.MonoName(sl), sema.MonoName(sl))
		}
	}
	g.out.WriteString("\n")

	// 3. Drop and push implementations.
	for _, sd := range prog.Structs {
		if st, ok := info.Structs[sd.Name]; ok && structOwns(st) {
			g.genStructDrop(st)
		}
	}
	for _, t := range mono {
		if box, ok := t.(*sema.BoxT); ok {
			g.genBoxHelpers(box)
			continue
		}
		if ownsValue(t) {
			g.genMonoDrop(t)
		}
		if sl, ok := t.(*sema.Slice); ok {
			g.genSlicePush(sl)
		}
	}
	for _, t := range mono {
		if sema.MonoName(t) == "Slice_int64" {
			g.out.WriteString(`[[maybe_unused]] static gors_str gors_bytes_to_string(Slice_int64 bytes) {
    char* text = gors_malloc((size_t)bytes.len + 1);
    for (int64_t i = 0; i < bytes.len; ++i) {
        if (bytes.data[i] < 1 || bytes.data[i] > 255) {
            fputs("gors: bytes_to_string requires bytes in 1..255\n", stderr);
            exit(1);
        }
        text[i] = (char)(unsigned char)bytes.data[i];
    }
    text[bytes.len] = 0;
    return text;
}
`)
		}
		if sema.MonoName(t) == "Result_Slice_int64_str" {
			g.out.WriteString(`[[maybe_unused]] static Result_Slice_int64_str gors_read_bytes(const char* path) {
    FILE* file = fopen(path, "rb");
    if (!file) {
        return (Result_Slice_int64_str){ .err = gors_str_new("could not read file") };
    }
    Slice_int64 bytes = {0};
    unsigned char buffer[4096];
    size_t n;
    while ((n = fread(buffer, 1, sizeof(buffer), file)) != 0) {
        for (size_t i = 0; i < n; i++) {
            Slice_int64_push(&bytes, buffer[i]);
        }
    }
    bool failed = ferror(file) != 0;
    fclose(file);
    if (failed) {
        Slice_int64_drop(&bytes);
        return (Result_Slice_int64_str){ .err = gors_str_new("could not read file") };
    }
    return (Result_Slice_int64_str){ .ok = true, .val = bytes };
}
`)
		}
		if sema.MonoName(t) == "Result_bool_str" {
			g.out.WriteString(fileWriteRuntime)
			g.out.WriteString(removeFileRuntime)
		}
		if sema.MonoName(t) == "Slice_str" {
			g.out.WriteString(stringSliceRuntime)
		}
		if sema.MonoName(t) == "Result_int64_str" {
			g.out.WriteString(parseIntRuntime)
		}
		if sema.MonoName(t) == "Result_str_str" {
			g.out.WriteString(readTextRuntime)
		}
		if sema.MonoName(t) == "Option_str" {
			g.out.WriteString(envRuntime)
		}
	}
	if info.UsesNativeC {
		native, err := bootstrapcgen.NativeRuntime()
		if err != nil {
			return "", err
		}
		g.out.WriteString(native)
		g.out.WriteString(`
static int64_t gors_native_c(gors_str source, gors_str output, gors_str cc, gors_str opt, Slice_str args) {
    return native_c(source, strlen(source), output, cc, opt, args.data, (size_t)args.len);
}
`)
	}
	g.out.WriteString("\n")

	// 4. Function prototypes and bodies.
	for _, fn := range prog.Funcs {
		if fn.Name == "main" && fn.Recv == nil {
			continue
		}
		g.line("%s;", g.signature(fn))
	}
	g.out.WriteString("\n")

	for _, fn := range prog.Funcs {
		g.genFunc(fn)
	}

	g.genEntry(prog)
	return g.out.String(), nil
}

type ownedVar struct {
	name      string
	typ       sema.Type
	owned     bool
	temporary bool
}

type scope struct {
	vars []ownedVar
}

type gen struct {
	out     *bytes.Buffer
	pending bytes.Buffer
	info    *sema.Info
	ind     int
	tmp     int

	transfers  [][]string
	entry      bool
	retType    sema.Type
	scopes     []*scope
	loopScopes []int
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
	g.out.WriteString(strings.Repeat("    ", g.ind))
	fmt.Fprintf(g.out, format, args...)
	g.out.WriteString("\n")
}

func (g *gen) emitPending(format string, args ...any) {
	g.emitPendingAt(0, format, args...)
}

func (g *gen) emitPendingAt(extra int, format string, args ...any) {
	g.pending.WriteString(strings.Repeat("    ", g.ind+extra))
	fmt.Fprintf(&g.pending, format, args...)
	g.pending.WriteString("\n")
}

// --- ownership ---

func (g *gen) pushScope() { g.scopes = append(g.scopes, &scope{}) }
func (g *gen) popScope()  { g.scopes = g.scopes[:len(g.scopes)-1] }

func (g *gen) declareOwned(name string, t sema.Type) {
	if len(g.scopes) == 0 {
		return
	}
	sc := g.scopes[len(g.scopes)-1]
	sc.vars = append(sc.vars, ownedVar{name: name, typ: t, owned: ownsValue(t)})
}

func (g *gen) markMoved(name string) {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		sc := g.scopes[i]
		for j := range sc.vars {
			if sc.vars[j].name == name {
				sc.vars[j].owned = false
				return
			}
		}
	}
}

func (g *gen) emitDrop(name string, t sema.Type) {
	switch tt := t.(type) {
	case *sema.Basic:
		if tt.Name == "string" {
			g.line("gors_str_drop(%s);", name)
		}
	case *sema.Slice:
		g.line("%s_drop(&%s);", sema.MonoName(tt), name)
	case *sema.StructT:
		if structOwns(tt) {
			g.line("%s_drop(&%s);", mangle(tt.Name), name)
		}
	case *sema.OptionT, *sema.ResultT:
		if ownsValue(tt) {
			g.line("%s_drop(&%s);", sema.MonoName(tt), name)
		}
	case *sema.BoxT:
		g.line("%s_drop(&%s);", sema.MonoName(tt), name)
	}
}

func (g *gen) dropScope() {
	if len(g.scopes) == 0 {
		return
	}
	sc := g.scopes[len(g.scopes)-1]
	for i := len(sc.vars) - 1; i >= 0; i-- {
		v := &sc.vars[i]
		if v.owned {
			g.emitDrop(v.name, v.typ)
			v.owned = false
		}
	}
}

func (g *gen) dropToLoop() {
	if len(g.loopScopes) == 0 {
		return
	}
	targetScope := g.loopScopes[len(g.loopScopes)-1]
	for i := len(g.scopes) - 1; i >= targetScope; i-- {
		sc := g.scopes[i]
		for j := len(sc.vars) - 1; j >= 0; j-- {
			v := &sc.vars[j]
			if v.owned {
				g.emitDrop(v.name, v.typ)
				v.owned = false
			}
		}
	}
}

func (g *gen) dropAll() {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		sc := g.scopes[i]
		for j := len(sc.vars) - 1; j >= 0; j-- {
			v := &sc.vars[j]
			if v.owned {
				g.emitDrop(v.name, v.typ)
				v.owned = false
			}
		}
	}
}

// ownsValue reports whether a value of type t must be released.
func ownsValue(t sema.Type) bool {
	switch tt := t.(type) {
	case *sema.Basic:
		return tt.Name == "string"
	case *sema.Slice:
		return true
	case *sema.StructT:
		return structOwns(tt)
	case *sema.OptionT:
		return ownsValue(tt.Elem)
	case *sema.ResultT:
		return ownsValue(tt.Ok) || ownsValue(tt.Err)
	case *sema.BoxT:
		return true
	}
	return false
}

func structOwns(st *sema.StructT) bool {
	return structOwnsVisited(st, map[*sema.StructT]bool{})
}

func structOwnsVisited(st *sema.StructT, seen map[*sema.StructT]bool) bool {
	if seen[st] {
		return false
	}
	seen[st] = true
	for _, name := range st.Order {
		if ownsValue(st.Fields[name]) {
			return true
		}
	}
	return false
}

// --- declarations ---

func typeName(t sema.Type) string {
	if st, ok := t.(*sema.StructT); ok {
		return mangle(st.Name)
	}
	return sema.MonoName(t)
}

// topoSort orders type definitions so that every type is declared after the
// types it contains by value.
func (g *gen) topoSort(prog *ast.Program, mono []sema.Type) []sema.Type {
	var order []sema.Type
	done := map[string]bool{}

	var visit func(t sema.Type)
	visit = func(t sema.Type) {
		if t == nil {
			return
		}
		switch t.(type) {
		case *sema.Basic, *sema.Ptr, *sema.Void, *sema.BoxT:
			return
		}
		key := typeName(t)
		if done[key] {
			return
		}
		done[key] = true

		switch tt := t.(type) {
		case *sema.StructT:
			for _, f := range tt.Order {
				if _, isPtr := tt.Fields[f].(*sema.Ptr); !isPtr {
					visit(tt.Fields[f])
				}
			}
		case *sema.OptionT:
			visit(tt.Elem)
		case *sema.ResultT:
			visit(tt.Ok)
			visit(tt.Err)
		case *sema.Slice:
			visit(tt.Elem)
		}
		order = append(order, t)
	}

	for _, sd := range prog.Structs {
		if st, ok := g.info.Structs[sd.Name]; ok {
			visit(st)
		}
	}
	for _, t := range mono {
		visit(t)
	}
	return order
}

func (g *gen) genTypeDef(t sema.Type) {
	switch tt := t.(type) {
	case *sema.StructT:
		g.genStructDef(tt)
	default:
		g.genMonoTypedef(t)
	}
}

func (g *gen) genStructDef(st *sema.StructT) {
	g.line("struct %s {", mangle(st.Name))
	g.ind++
	for _, f := range st.Order {
		g.line("%s %s;", cType(st.Fields[f]), mangle(f))
	}
	g.ind--
	g.line("};")
	g.line("")
}

func (g *gen) genStructDrop(st *sema.StructT) {
	name := mangle(st.Name)
	g.line("[[maybe_unused]] static void %s_drop(%s* p) {", name, name)
	g.ind++
	for _, f := range st.Order {
		ft := st.Fields[f]
		if ownsValue(ft) {
			field := "p->" + mangle(f)
			switch tt := ft.(type) {
			case *sema.Basic:
				g.line("gors_str_drop(%s);", field)
			case *sema.Slice:
				g.line("%s_drop(&%s);", sema.MonoName(tt), field)
			case *sema.StructT:
				g.line("%s_drop(&%s);", mangle(tt.Name), field)
			case *sema.OptionT, *sema.ResultT:
				g.line("%s_drop(&%s);", sema.MonoName(tt), field)
			}
		}
	}
	g.ind--
	g.line("}")
	g.line("")
}

func (g *gen) genMonoTypedef(t sema.Type) {
	name := sema.MonoName(t)
	switch tt := t.(type) {
	case *sema.OptionT:
		g.line("struct %s { bool some; %s val; };", name, cType(tt.Elem))
	case *sema.ResultT:
		g.line("struct %s { bool ok; %s val; %s err; };", name, cType(tt.Ok), cType(tt.Err))
	case *sema.Slice:
		g.line("struct %s { %s* data; int64_t len; int64_t cap; };", name, cType(tt.Elem))
	}
}

func (g *gen) genMonoDrop(t sema.Type) {
	name := sema.MonoName(t)
	switch tt := t.(type) {
	case *sema.OptionT:
		g.line("[[maybe_unused]] static void %s_drop(%s* p) {", name, name)
		g.ind++
		g.line("if (p->some) {")
		g.ind++
		g.emitFieldDrop("p->val", tt.Elem)
		g.ind--
		g.line("}")
		g.ind--
		g.line("}")
	case *sema.ResultT:
		g.line("[[maybe_unused]] static void %s_drop(%s* p) {", name, name)
		g.ind++
		g.line("if (p->ok) {")
		g.ind++
		g.emitFieldDrop("p->val", tt.Ok)
		g.ind--
		g.line("} else {")
		g.ind++
		g.emitFieldDrop("p->err", tt.Err)
		g.ind--
		g.line("}")
		g.ind--
		g.line("}")
	case *sema.Slice:
		g.line("[[maybe_unused]] static void %s_drop(%s* s) {", name, name)
		g.ind++
		if ownsValue(tt.Elem) {
			g.line("for (int64_t i = 0; i < s->len; i++) {")
			g.ind++
			g.emitFieldDrop("s->data[i]", tt.Elem)
			g.ind--
			g.line("}")
		}
		g.line("gors_free(s->data);")
		g.line("s->data = 0;")
		g.line("s->len = 0;")
		g.line("s->cap = 0;")
		g.ind--
		g.line("}")
	}
	g.line("")
}

// genBoxHelpers emits the drop, allocation, and move-out helpers of Box<T>.
// A Box is a raw T*, so it needs no type definition of its own.
func (g *gen) genBoxHelpers(box *sema.BoxT) {
	name := sema.MonoName(box)
	elem := cType(box.Elem)

	g.line("[[maybe_unused]] static void %s_drop(%s** p) {", name, elem)
	g.ind++
	g.line("if (*p == 0) { return; }")
	if ownsValue(box.Elem) {
		g.dropPointer("*p", box.Elem)
	}
	g.line("gors_free(*p);")
	g.line("*p = 0;")
	g.ind--
	g.line("}")
	g.line("")

	g.line("[[maybe_unused]] static %s* %s_new(%s v) {", elem, name, elem)
	g.ind++
	g.line("%s* p = (%s*)gors_malloc(sizeof(%s));", elem, elem, elem)
	g.line("*p = v;")
	g.line("return p;")
	g.ind--
	g.line("}")
	g.line("")

	g.line("[[maybe_unused]] static %s %s_take(%s* p) {", elem, name, elem)
	g.ind++
	g.line("%s v = *p;", elem)
	g.line("gors_free(p);")
	g.line("return v;")
	g.ind--
	g.line("}")
	g.line("")
}

// dropPointer drops the value a pointer refers to. ptr is an expression of
// type T*.
func (g *gen) dropPointer(ptr string, t sema.Type) {
	switch tt := t.(type) {
	case *sema.Basic:
		if tt.Name == "string" {
			g.line("gors_str_drop(*%s);", ptr)
		}
	case *sema.Slice:
		g.line("%s_drop(%s);", sema.MonoName(tt), ptr)
	case *sema.StructT:
		if structOwns(tt) {
			g.line("%s_drop(%s);", mangle(tt.Name), ptr)
		}
	case *sema.OptionT, *sema.ResultT:
		if ownsValue(tt) {
			g.line("%s_drop(%s);", sema.MonoName(tt), ptr)
		}
	case *sema.BoxT:
		g.line("%s_drop(%s);", sema.MonoName(tt), ptr)
	}
}

func (g *gen) emitFieldDrop(expr string, t sema.Type) {	switch tt := t.(type) {
	case *sema.Basic:
		if tt.Name == "string" {
			g.line("gors_str_drop(%s);", expr)
		}
	case *sema.Slice:
		g.line("%s_drop(&%s);", sema.MonoName(tt), expr)
	case *sema.StructT:
		if structOwns(tt) {
			g.line("%s_drop(&%s);", mangle(tt.Name), expr)
		}
	case *sema.OptionT, *sema.ResultT:
		if ownsValue(tt) {
			g.line("%s_drop(&%s);", sema.MonoName(tt), expr)
		}
	case *sema.BoxT:
		g.line("%s_drop(&%s);", sema.MonoName(tt), expr)
	}
}

func (g *gen) genSlicePush(sl *sema.Slice) {
	name := sema.MonoName(sl)
	elem := cType(sl.Elem)
	g.line("[[maybe_unused]] static %s %s_slice(%s s, int64_t low, int64_t high) {", name, name, name)
	g.ind++
	g.line("gors_slice_bounds(low, high, s.len);")
	g.line("int64_t n = high - low;")
	g.line("if (n == 0) return (%s){0};", name)
	g.line("return (%s){ .data = (%s*)gors_dup(s.data + low, n, sizeof(%s)), .len = n, .cap = n };", name, elem, elem)
	g.ind--
	g.line("}")
	g.line("[[maybe_unused]] static void %s_push(%s* s, %s v) {", name, name, elem)
	g.ind++
	g.line("if (s->len == s->cap) {")
	g.ind++
	g.line("int64_t nc = s->cap ? s->cap * 2 : 4;")
	g.line("%s* nd = (%s*)gors_realloc(s->data, (size_t)nc * sizeof(%s));", elem, elem, elem)
	g.line("s->data = nd;")
	g.line("s->cap = nc;")
	g.ind--
	g.line("}")
	g.line("s->data[s->len++] = v;")
	g.ind--
	g.line("}")
	g.line("")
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

func (g *gen) signature(fn *ast.FuncDecl) string {
	sig, offset := g.funcSig(fn)
	name := cFuncName(fn)
	ret := "void"
	if fn.Ret != nil && sig != nil {
		ret = cType(sig.Ret)
	}

	var params []string
	if fn.Recv != nil {
		rt, _ := g.resolveType(fn.Recv.Type)
		params = append(params, cType(rt)+" "+parameterName(fn.Recv.Name, 0))
	}
	if sig != nil {
		for i, p := range fn.Params {
			params = append(params, cType(sig.Params[i+offset])+" "+parameterName(p.Name, i+offset))
		}
	}

	prefix := "[[maybe_unused]] static "
	if fn.Name == "main" && fn.Recv == nil {
		prefix = ""
	}
	return fmt.Sprintf("%s%s %s(%s)", prefix, ret, name, strings.Join(params, ", "))
}

func cFuncName(fn *ast.FuncDecl) string {
	if fn.Recv != nil {
		return methodName(receiverBase(fn.Recv.Type), fn.Name)
	}
	return mangle(fn.Name)
}

func receiverBase(te ast.TypeExpr) string {
	switch t := te.(type) {
	case *ast.NamedType:
		return t.Name
	case *ast.PtrType:
		return receiverBase(t.Elem)
	}
	return ""
}

func (g *gen) genFunc(fn *ast.FuncDecl) {
	g.entry = false
	if fn.Name == "main" && fn.Recv == nil {
		return // emitted by genEntry
	}
	g.line("%s {", g.signature(fn))
	g.ind++
	g.genBody(fn)
	g.ind--
	g.line("}")
	g.line("")
}

// genBody emits a function body with ownership tracking.
func (g *gen) genBody(fn *ast.FuncDecl) {
	sig, offset := g.funcSig(fn)
	g.retType = sig.Ret
	g.pushScope()
	if fn.Recv != nil && sig != nil {
		g.declareOwned(parameterName(fn.Recv.Name, 0), sig.Params[0])
	}
	if sig != nil {
		for i, p := range fn.Params {
			g.declareOwned(parameterName(p.Name, i+offset), sig.Params[i+offset])
		}
	}
	for _, s := range fn.Body.Stmts {
		g.genStmt(s)
	}
	if !blockTerminates(fn.Body.Stmts) {
		g.dropScope()
	}
	g.popScope()
}

func (g *gen) genEntry(prog *ast.Program) {
	var mainFn *ast.FuncDecl
	for _, fn := range prog.Funcs {
		if fn.Name == "main" && fn.Recv == nil {
			mainFn = fn
		}
	}
	if mainFn == nil {
		return
	}
	g.entry = true
	g.retType = g.info.Funcs["main"].Ret
	hasArgs := len(mainFn.Params) == 1 && mainFn.Params[0].Name != "_"
	if hasArgs {
		g.line("int main(int argc, char **argv) {")
	} else {
		g.line("int main() {")
	}
	g.ind++
	g.pushScope()
	if hasArgs {
		name := parameterName(mainFn.Params[0].Name, 0)
		typ := g.info.Funcs["main"].Params[0]
		slice := sema.MonoName(typ)
		g.line("%s %s = {0};", slice, name)
		g.line("for (int i = 1; i < argc; i++) {")
		g.ind++
		g.line("%s_push(&%s, gors_str_new(argv[i]));", slice, name)
		g.ind--
		g.line("}")
		g.declareOwned(name, typ)
	}
	for _, s := range mainFn.Body.Stmts {
		g.genStmt(s)
	}
	if !blockTerminates(mainFn.Body.Stmts) {
		g.dropScope()
		g.line("return 0;")
	}
	g.popScope()
	g.ind--
	g.line("}")
}

// --- statements ---

func (g *gen) genStmt(s ast.Stmt) {
	defer g.dropTemps()
	switch st := s.(type) {
	case *ast.LetStmt:
		t, ok := g.info.LetTypes[st]
		if !ok {
			t = sema.Int
		}
		name := mangle(st.Name)
		if name == "_" {
			name = g.temp()
		}
		g.line("%s %s = %s;", cType(t), name, g.take(st.Value))
		g.declareOwned(name, t)

	case *ast.AssignStmt:
		// Evaluate the new value before releasing the old one (x = x + "!").
		target := g.place(st.Target)
		value := g.take(st.Value)
		tmp := g.temp()
		g.line("%s %s = %s;", cType(g.info.ExprTypes[st.Value]), tmp, value)
		g.flush()
		if t := g.info.ExprTypes[st.Target]; ownsValue(t) {
			g.emitDrop(target, t)
		}
		g.line("%s = %s;", target, tmp)

	case *ast.ExprStmt:
		if g.isVoidCall(st.X) {
			g.line("%s;", g.expr(st.X))
		} else {
			g.line("(void)(%s);", g.expr(st.X))
		}

	case *ast.ReturnStmt:
		g.genReturn(st)

	case *ast.IfStmt:
		g.line("if (%s) {", g.condition(st.Cond))
		g.ind++
		g.pushScope()
		for _, s := range st.Then.Stmts {
			g.genStmt(s)
		}
		if !blockTerminates(st.Then.Stmts) {
			g.dropScope()
		}
		g.popScope()
		g.ind--
		g.genElse(st.Else)

	case *ast.MatchStmt:
		g.genMatch(st)
	case *ast.IfLetStmt:
		g.genIfLet(st)

	case *ast.WhileStmt:
		g.line("while (true) {")
		g.ind++
		g.line("if (!(%s)) break;", g.condition(st.Cond))
		g.ind--
		g.ind++
		g.pushScope()
		g.loopScopes = append(g.loopScopes, len(g.scopes)-1)
		for _, s := range st.Body.Stmts {
			g.genStmt(s)
		}
		g.loopScopes = g.loopScopes[:len(g.loopScopes)-1]
		if !blockTerminates(st.Body.Stmts) {
			g.dropScope()
		}
		g.popScope()
		g.ind--
		g.line("}")

	case *ast.BreakStmt:
		snap := g.snapshotOwned()
		g.dropToLoop()
		g.restoreOwned(snap)
		g.line("break;")

	case *ast.ContinueStmt:
		snap := g.snapshotOwned()
		g.dropToLoop()
		g.restoreOwned(snap)
		g.line("continue;")

	case *ast.ForStmt:
		iterT := g.info.ExprTypes[st.Iter]
		var sl *sema.Slice
		if s, ok := iterT.(*sema.Slice); ok {
			sl = s
		} else if p, ok := iterT.(*sema.Ptr); ok {
			if s, ok := p.Elem.(*sema.Slice); ok {
				sl = s
			}
		}

		g.line("{")
		g.ind++
		g.pushScope()

		tmpPtr := g.temp()
		if _, isRef := iterT.(*sema.Ptr); isRef {
			iterVal := g.expr(st.Iter)
			g.line("%s* %s = %s;", sema.MonoName(sl), tmpPtr, iterVal)
		} else if sema.IsPlace(st.Iter) {
			iterVal := g.place(st.Iter)
			g.line("%s* %s = &%s;", sema.MonoName(sl), tmpPtr, iterVal)
		} else {
			iterVal := g.expr(st.Iter)
			g.line("%s* %s = &%s;", sema.MonoName(sl), tmpPtr, iterVal)
		}

		tmpLen := g.temp()
		g.line("int64_t %s = %s->len;", tmpLen, tmpPtr)

		tmpIdx := g.temp()
		g.line("for (int64_t %s = 0; %s < %s; %s++) {", tmpIdx, tmpIdx, tmpLen, tmpIdx)
		g.ind++
		g.pushScope()
		g.loopScopes = append(g.loopScopes, len(g.scopes)-1)

		if st.Key != "" && st.Key != "_" {
			keyName := mangle(st.Key)
			g.line("int64_t %s = %s;", keyName, tmpIdx)
		}
		if st.Value != "" && st.Value != "_" {
			vt := g.info.ForTypes[st]
			valName := mangle(st.Value)
			if _, isRef := vt.(*sema.Ptr); isRef {
				g.line("%s* %s = &%s->data[%s];", cType(sl.Elem), valName, tmpPtr, tmpIdx)
			} else {
				g.line("%s %s = %s->data[%s];", cType(sl.Elem), valName, tmpPtr, tmpIdx)
			}
		}

		for _, s := range st.Body.Stmts {
			g.genStmt(s)
		}

		g.loopScopes = g.loopScopes[:len(g.loopScopes)-1]
		if !blockTerminates(st.Body.Stmts) {
			g.dropScope()
		}
		g.popScope()
		g.ind--
		g.line("}")

		g.dropScope()
		g.popScope()
		g.ind--
		g.line("}")

	case *ast.Block:
		g.line("{")
		g.ind++
		g.pushScope()
		for _, s := range st.Stmts {
			g.genStmt(s)
		}
		g.dropScope()
		g.popScope()
		g.ind--
		g.line("}")
	}
}

// genReturn releases every live owner on the way out, keeping the returned
// value alive in a temporary.
func (g *gen) genReturn(st *ast.ReturnStmt) {
	// Drops are emitted for this exit path only; the ownership state of the
	// enclosing flow must stay intact because more statements may follow.
	emit := func(ret string) {
		snap := g.snapshotOwned()
		g.dropAll()
		g.restoreOwned(snap)
		if ret == "" {
			if g.entry {
				g.line("return 0;")
			} else {
				g.line("return;")
			}
		} else if g.entry {
			g.line("return (int)((uint64_t)%s & 255);", ret)
		} else {
			g.line("return %s;", ret)
		}
	}

	if st.X == nil {
		emit("")
		return
	}
	retT := g.info.ExprTypes[st.X]
	value := g.take(st.X)
	tmp := g.temp()
	g.line("%s %s = %s;", cType(retT), tmp, value)
	emit(tmp)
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
		g.line("} else {")
		g.ind++
		g.pushScope()
		g.genIfLet(el)
		g.dropScope()
		g.popScope()
		g.ind--
		g.line("}")
	case *ast.Block:
		g.line("} else {")
		g.ind++
		g.pushScope()
		for _, s := range el.Stmts {
			g.genStmt(s)
		}
		if !blockTerminates(el.Stmts) {
			g.dropScope()
		}
		g.popScope()
		g.ind--
		g.line("}")
	}
}

func (g *gen) genIfInline(st *ast.IfStmt) {
	g.line("if (%s) {", g.condition(st.Cond))
	g.ind++
	g.pushScope()
	for _, s := range st.Then.Stmts {
		g.genStmt(s)
	}
	if !blockTerminates(st.Then.Stmts) {
		g.dropScope()
	}
	g.popScope()
	g.ind--
	g.genElse(st.Else)
}

func (g *gen) genIfLet(st *ast.IfLetStmt) {
	vt, ok := g.info.ExprTypes[st.Value]
	if !ok {
		return
	}
	ct := cType(vt)
	byRef := false
	if ptr, ok := vt.(*sema.Ptr); ok {
		byRef = true
		vt = ptr.Elem
		ct = cType(vt)
	}
	tmp := g.temp()
	if byRef {
		g.line("%s* %s = %s;", ct, tmp, g.expr(st.Value))
	} else {
		g.line("%s %s = %s;", ct, tmp, g.take(st.Value))
		// The temporary owns the payload until it is moved into the binding.
		g.declareOwned(tmp, vt)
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

	bound, _ := g.info.IfLetTypes[st]
	snap := g.snapshotOwned()

	g.line("if (%s) {", cond)
	g.ind++
	g.pushScope()
	if st.Name == "_" {
		if !byRef {
			g.line("%s %s = %s.%s;", cType(bound), mangle(st.Name), base, field)
			g.declareOwned(mangle(st.Name), bound)
		}
	} else if byRef {
		g.line("%s %s = &%s.%s;", cType(bound), mangle(st.Name), base, field)
	} else {
		g.line("%s %s = %s.%s;", cType(bound), mangle(st.Name), base, field)
		g.declareOwned(mangle(st.Name), bound)
	}
	if !byRef {
		// The binding took the payload out of the temporary.
		g.markMoved(tmp)
	}
	for _, s := range st.Then.Stmts {
		g.genStmt(s)
	}
	g.dropScope()
	g.popScope()
	g.ind--
	g.restoreOwned(snap)

	// If the pattern did not match, the temporary still owns the value.
	g.line("} else {")
	g.ind++
	g.pushScope()
	if !byRef {
		g.dropScopeIfOwned(tmp, vt)
	}
	if st.Else != nil {
		switch el := st.Else.(type) {
		case *ast.Block:
			for _, s := range el.Stmts {
				g.genStmt(s)
			}
		case *ast.IfStmt:
			g.genIfInline(el)
		case *ast.IfLetStmt:
			g.genIfLet(el)
		}
	}
	g.dropScope()
	g.popScope()
	g.ind--
	g.line("}")
}

// dropScopeIfOwned releases a single temporary if it is still owned.
func (g *gen) dropScopeIfOwned(name string, t sema.Type) {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		sc := g.scopes[i]
		for j := range sc.vars {
			if sc.vars[j].name == name {
				if sc.vars[j].owned {
					g.emitDrop(name, t)
					sc.vars[j].owned = false
				}
				return
			}
		}
	}
}

// blockTerminates reports whether control always leaves the block via return.
func blockTerminates(stmts []ast.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch stmts[len(stmts)-1].(type) {
	case *ast.ReturnStmt, *ast.BreakStmt, *ast.ContinueStmt:
		return true
	}
	return ast.Terminates(&ast.Block{Stmts: stmts})
}

// patternBind is a value a match pattern binds, ready to be declared in C.
type patternBind struct {
	name string
	typ  sema.Type
	expr string
}

// patternCond lowers p against the C place expression subject of type t.
// It returns the conditions that must all hold and appends the bindings the
// pattern introduces to binds. When byRef is set the place is borrowed, so a
// binding introduces a pointer instead of a copy.
func (g *gen) patternCond(p ast.Pattern, subject string, t sema.Type, byRef bool, binds *[]patternBind) []string {
	switch pt := p.(type) {
	case *ast.WildcardPat:
		if !byRef {
			*binds = append(*binds, patternBind{name: "_", typ: t, expr: subject})
		}
		return nil

	case *ast.BindingPat:
		if byRef {
			*binds = append(*binds, patternBind{name: pt.Name, typ: &sema.Ptr{Elem: t}, expr: "&(" + subject + ")"})
			return nil
		}
		*binds = append(*binds, patternBind{name: pt.Name, typ: t, expr: subject})
		return nil

	case *ast.LiteralPat:
		return []string{g.literalCond(pt.Value, subject, t)}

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

// literalCond compares subject to a literal pattern value.
func (g *gen) literalCond(v ast.Expr, subject string, t sema.Type) string {
	if lit, ok := v.(*ast.StringLit); ok && isStringType(t) {
		return "gors_str_eq(" + subject + ", " + cQuote(lit.Value) + ")"
	}
	return "(" + subject + " == " + g.expr(v) + ")"
}

// bindPattern declares the bindings of a match arm in the current scope.
func (g *gen) bindPattern(binds []patternBind) {
	for _, b := range binds {
		name := mangle(b.name)
		g.line("%s %s = %s;", cType(b.typ), name, b.expr)
		g.declareOwned(name, b.typ)
	}
}

// genMatchArms emits one guarded if-block per arm. done is set once an arm
// has taken the value, so later arms are skipped.
func (g *gen) genMatchArms(arms []*ast.MatchArm, subject string, t sema.Type, byRef bool, done string, snap []bool, body func(*ast.MatchArm)) {
	for _, arm := range arms {
		g.restoreOwned(snap)
		var binds []patternBind
		conds := g.patternCond(arm.Pat, subject, t, byRef, &binds)
		g.line("if (!%s) {", done)
		g.ind++
		if len(conds) > 0 {
			g.line("if (%s) {", strings.Join(conds, " && "))
			g.ind++
		}
		g.pushScope()
		g.bindPattern(binds)
		if len(binds) > 0 && !byRef {
			g.markMoved(subject)
		}
		end := ""
		if arm.Guard != nil {
			end = g.temp() + "_end"
			g.line("if (!(%s)) goto %s;", g.expr(arm.Guard), end)
		}
		g.line("%s = true;", done)
		body(arm)
		if len(binds) == 0 && !byRef {
			// The arm only inspected the value, so the subject still owns it.
			g.dropScopeIfOwned(subject, t)
		}
		if arm.Body == nil || !ast.Terminates(arm.Body) {
			g.dropScope()
		}
		if end != "" {
			// A failed guard leaves the subject owning the payload, so the
			// bindings above must not be dropped on that path.
			g.line("%s: ;", end)
		}
		g.popScope()
		if len(conds) > 0 {
			g.ind--
			g.line("}")
		}
		g.ind--
		g.line("}")
	}
}

func (g *gen) genMatch(st *ast.MatchStmt) {
	t := g.info.ExprTypes[st.Value]
	byRef := false
	if ptr, ok := t.(*sema.Ptr); ok {
		byRef = true
		t = ptr.Elem
	}
	value := g.take(st.Value)
	tmp := g.temp()
	if byRef {
		g.line("%s* %s = %s;", cType(t), tmp, value)
	} else {
		g.line("%s %s = %s;", cType(t), tmp, value)
		g.declareOwned(tmp, t)
	}
	snap := g.snapshotOwned()
	done := g.temp()
	g.line("bool %s = false;", done)
	place := tmp
	if byRef {
		place = "(*" + tmp + ")"
	}
	g.genMatchArms(st.Arms, place, t, byRef, done, snap, func(arm *ast.MatchArm) {
		for _, s := range arm.Body.Stmts {
			g.genStmt(s)
		}
	})
	if !byRef {
		g.markMoved(tmp)
	}
}


// dropTemps releases borrowed expression results after their full statement.
func (g *gen) dropTemps() {
	if len(g.scopes) == 0 {
		return
	}
	sc := g.scopes[len(g.scopes)-1]
	for i := len(sc.vars) - 1; i >= 0; i-- {
		v := &sc.vars[i]
		if v.temporary && v.owned {
			g.emitDrop(v.name, v.typ)
			v.owned = false
		}
	}
}

// place renders a storage location without moving it or evaluating it twice.
func (g *gen) place(e ast.Expr) string {
	switch ex := e.(type) {
	case *ast.Ident:
		return mangle(ex.Name)
	case *ast.Field:
		sep := "."
		if indirect(g.info.ExprTypes[ex.X]) {
			sep = "->"
		}
		return "(" + g.place(ex.X) + ")" + sep + mangle(ex.Name)
	case *ast.Index:
		base := g.place(ex.X)
		idx := g.temp()
		g.line("int64_t %s = %s;", idx, g.expr(ex.Idx))
		dot := "."
		if indirect(g.info.ExprTypes[ex.X]) {
			dot = "->"
		}
		g.line("gors_bounds(%s, (%s)%slen);", idx, base, dot)
		return "(" + base + ")" + dot + "data[" + idx + "]"
	case *ast.Unary:
		if ex.Op == "*" {
			return "(*" + g.expr(ex.X) + ")"
		}
	}
	return g.expr(e)
}

// take transfers a value. Zeroing only the moved place leaves sibling fields
// available for their owner's eventual drop, including on conditional paths.
func (g *gen) take(e ast.Expr) string {
	t := g.info.ExprTypes[e]
	if id, ok := e.(*ast.Ident); ok && id.Name == "None" {
		return g.expr(e)
	}
	if ownsValue(t) {
		switch e.(type) {
		case *ast.Ident, *ast.Field, *ast.Index:
			name := g.place(e)
			tmp := g.temp()
			g.line("%s %s = %s;", cType(t), tmp, name)
			g.line("%s = (%s){0};", name, cType(t))
			g.declareOwned(tmp, t)
			sc := g.scopes[len(g.scopes)-1]
			sc.vars[len(sc.vars)-1].temporary = true
			g.transfer(tmp)
			return tmp
		}
	}
	value := g.expr(e)
	if ownsValue(t) {
		g.transfer(value)
	}
	return value
}

func (g *gen) condition(e ast.Expr) string {
	g.pushScope()
	value := g.expr(e)
	tmp := g.temp()
	g.line("bool %s = %s;", tmp, value)
	g.dropScope()
	g.popScope()
	return tmp
}

func (g *gen) transfer(name string) {
	if len(g.transfers) == 0 {
		g.markMoved(name)
		return
	}
	i := len(g.transfers) - 1
	g.transfers[i] = append(g.transfers[i], name)
}

func (g *gen) expr(e ast.Expr) string {
	// Keep operands owned until this operation is evaluated. A later operand
	// may return early via ?, in which case earlier operands must still drop.
	g.transfers = append(g.transfers, nil)
	value := g.rawExpr(e)
	transfers := g.transfers[len(g.transfers)-1]
	g.transfers = g.transfers[:len(g.transfers)-1]
	defer func() {
		for _, name := range transfers {
			g.markMoved(name)
		}
	}()
	t := g.info.ExprTypes[e]
	fresh := false
	switch ex := e.(type) {
	case *ast.Ident, *ast.Field, *ast.Index, *ast.MatchExpr:
		return value
	case *ast.Unary:
		if ex.Op == "*" {
			return value
		}
		fresh = ownsValue(t)
	case *ast.Call:
		fresh = !g.isVoidCall(e)
	default:
		fresh = ownsValue(t)
	}
	if !fresh {
		return value
	}
	tmp := g.temp()
	g.line("%s %s = %s;", cType(t), tmp, value)
	if ownsValue(t) {
		g.declareOwned(tmp, t)
		sc := g.scopes[len(g.scopes)-1]
		sc.vars[len(sc.vars)-1].temporary = true
	}
	return tmp
}

// --- expressions ---

func (g *gen) rawExpr(e ast.Expr) string {
	switch ex := e.(type) {
	case *ast.IntLit:
		return strconv.FormatInt(ex.Value, 10) + "LL"
	case *ast.FloatLit:
		return strconv.FormatFloat(ex.Value, 'g', -1, 64)
	case *ast.StringLit:
		return "gors_str_new(" + cQuote(ex.Value) + ")"
	case *ast.BoolLit:
		if ex.Value {
			return "true"
		}
		return "false"

	case *ast.Ident:
		if ex.Name == "None" {
			if t, ok := g.info.ExprTypes[ex]; ok {
				return "(" + sema.MonoName(t) + "){0}"
			}
			return "0"
		}
		name := mangle(ex.Name)
		return name

	case *ast.Unary:
		if ex.Op == "-" && isIntType(g.info.ExprTypes[ex]) {
			return "((int64_t)(UINT64_C(0) - (uint64_t)(" + g.expr(ex.X) + ")))"
		}
		return "(" + ex.Op + g.expr(ex.X) + ")"

	case *ast.Binary:
		if (ex.Op == "==" || ex.Op == "!=") && isStringType(g.info.ExprTypes[ex.X]) {
			cmp := "gors_str_eq(" + g.strOperand(ex.X) + ", " + g.strOperand(ex.Y) + ")"
			if ex.Op == "!=" {
				return "(!(" + cmp + "))"
			}
			return cmp
		}
		if ex.Op == "+" && isStringType(g.info.ExprTypes[ex.X]) {
			return "gors_concat(" + g.strOperand(ex.X) + ", " + g.strOperand(ex.Y) + ")"
		}
		if ex.Op == "&&" || ex.Op == "||" {
			left := g.expr(ex.X)
			tmp := g.temp()
			g.line("bool %s = %s;", tmp, left)
			cond := tmp
			if ex.Op == "||" {
				cond = "!" + tmp
			}
			g.line("if (%s) {", cond)
			g.ind++
			g.pushScope()
			right := g.expr(ex.Y)
			g.line("%s = %s;", tmp, right)
			g.dropScope()
			g.popScope()
			g.ind--
			g.line("}")
			return tmp
		}
		left := g.expr(ex.X)
		right := g.expr(ex.Y)
		if isIntType(g.info.ExprTypes[ex.X]) {
			switch ex.Op {
			case "+", "-", "*":
				return "((int64_t)((uint64_t)(" + left + ") " + ex.Op + " (uint64_t)(" + right + ")))"
			case "/":
				return "gors_div(" + left + ", " + right + ")"
			case "%":
				return "gors_rem(" + left + ", " + right + ")"
			}
		}
		return "(" + left + " " + ex.Op + " " + right + ")"

	case *ast.AddrOf:
		return "&(" + g.place(ex.X) + ")"

	case *ast.Field:
		sep := "."
		if indirect(g.info.ExprTypes[ex.X]) {
			sep = "->"
		}
		return g.expr(ex.X) + sep + mangle(ex.Name)

	case *ast.Index:
		if _, isSlice := g.info.ExprTypes[ex.X].(*sema.Slice); isSlice {
			return "GORS_AT(" + g.expr(ex.X) + ", " + g.expr(ex.Idx) + ")"
		}
		if p, isPtr := g.info.ExprTypes[ex.X].(*sema.Ptr); isPtr {
			if _, isSlice := p.Elem.(*sema.Slice); isSlice {
				return "GORS_AT((*" + g.expr(ex.X) + "), " + g.expr(ex.Idx) + ")"
			}
		}
		return g.expr(ex.X) + "[" + g.expr(ex.Idx) + "]"

	case *ast.StructLit:
		var parts []string
		for _, fi := range ex.Fields {
			parts = append(parts, "."+mangle(fi.Name)+" = "+g.take(fi.Value))
		}
		return "(" + mangle(ex.Type) + "){ " + strings.Join(parts, ", ") + " }"

	case *ast.SliceLit:
		return g.sliceLit(ex)

	case *ast.SliceExpr:
		xt := g.info.ExprTypes[ex.X]
		var base string
		var lenExpr string
		isStr := false
		var slName string

		if p, ok := xt.(*sema.Ptr); ok {
			base = "(*" + g.expr(ex.X) + ")"
			sl := p.Elem.(*sema.Slice)
			slName = sema.MonoName(sl)
			lenExpr = base + ".len"
		} else if sl, ok := xt.(*sema.Slice); ok {
			base = g.expr(ex.X)
			slName = sema.MonoName(sl)
			lenExpr = base + ".len"
		} else {
			base = g.expr(ex.X)
			isStr = true
			lenExpr = "(int64_t)strlen(" + base + ")"
		}

		lowStr := "0LL"
		if ex.Low != nil {
			lowStr = g.expr(ex.Low)
		}
		highStr := lenExpr
		if ex.High != nil {
			highStr = g.expr(ex.High)
		}

		if isStr {
			return fmt.Sprintf("gors_str_slice(%s, %s, %s)", base, lowStr, highStr)
		}
		return fmt.Sprintf("%s_slice(%s, %s, %s)", slName, base, lowStr, highStr)

	case *ast.TryExpr:
		return g.lowerTry(ex)

	case *ast.MatchExpr:
		retT := g.info.ExprTypes[ex]
		resTmp := g.temp()
		g.line("%s %s = {0};", cType(retT), resTmp)
		t := g.info.ExprTypes[ex.Value]
		byRef := false
		if ptr, ok := t.(*sema.Ptr); ok {
			byRef = true
			t = ptr.Elem
		}
		valTmp := g.temp()
		if byRef {
			g.line("%s* %s = %s;", cType(t), valTmp, g.take(ex.Value))
		} else {
			g.line("%s %s = %s;", cType(t), valTmp, g.take(ex.Value))
			g.declareOwned(valTmp, t)
		}
		snap := g.snapshotOwned()
		done := g.temp()
		g.line("bool %s = false;", done)
		place := valTmp
		if byRef {
			place = "(*" + valTmp + ")"
		}
		g.genMatchArms(ex.Arms, place, t, byRef, done, snap, func(arm *ast.MatchArm) {
			if arm.Body != nil {
				for _, s := range arm.Body.Stmts {
					g.genStmt(s)
				}
			}
			if arm.Expr != nil {
				val := g.take(arm.Expr)
				g.line("%s = %s;", resTmp, val)
				if ownsValue(retT) {
					g.markMoved(val)
				}
			}
		})
		if !byRef {
			g.markMoved(valTmp)
		}
		if ownsValue(retT) {
			g.declareOwned(resTmp, retT)
			sc := g.scopes[len(g.scopes)-1]
			sc.vars[len(sc.vars)-1].temporary = true
		}
		return resTmp

	case *ast.Call:
		return g.call(ex)
	}
	return "0"
}

// strOperand renders a string operand without heap-allocating literals.
func (g *gen) strOperand(e ast.Expr) string {
	if lit, ok := e.(*ast.StringLit); ok {
		return cQuote(lit.Value)
	}
	return g.expr(e)
}

func (g *gen) call(ex *ast.Call) string {
	if id, ok := ex.Fn.(*ast.Ident); ok {
		if _, isUser := g.info.Funcs[id.Name]; isUser {
			return mangle(callName(ex.Fn)) + "(" + g.args(ex.Args) + ")"
		}
		switch id.Name {
		case "Some":
			rt, ok := g.info.ExprTypes[ex].(*sema.OptionT)
			if !ok {
				return "0"
			}
			return "(" + sema.MonoName(rt) + "){ .some = true, .val = " + g.args(ex.Args) + " }"
		case "Ok", "Err":
			rt, ok := g.info.ExprTypes[ex].(*sema.ResultT)
			if !ok {
				return "0"
			}
			if id.Name == "Ok" {
				return "(" + sema.MonoName(rt) + "){ .ok = true, .val = " + g.args(ex.Args) + " }"
			}
			return "(" + sema.MonoName(rt) + "){ .err = " + g.args(ex.Args) + " }"
		case "println":
			return g.printCall(ex.Args, true, false)
		case "print":
			return g.printCall(ex.Args, false, false)
		case "eprintln":
			return g.printCall(ex.Args, true, true)
		case "assert":
			condition := g.temp()
			g.line("bool %s = %s;", condition, g.expr(ex.Args[0]))
			return "gors_assert(" + condition + ", " + g.strOperand(ex.Args[1]) + ")"
		case "read_bytes":
			return "gors_read_bytes(" + g.strOperand(ex.Args[0]) + ")"
		case "write_text":
			path := g.strOperand(ex.Args[0])
			data := g.strOperand(ex.Args[1])
			size := "SIZE_MAX"
			if lit, ok := ex.Args[1].(*ast.StringLit); ok {
				size = strconv.Itoa(len(lit.Value))
			}
			return "gors_write_text(" + path + ", " + data + ", " + size + ")"
		case "bytes_to_string":
			return "gors_bytes_to_string(" + g.expr(ex.Args[0]) + ")"
		case "native_c":
			source := g.strOperand(ex.Args[0])
			output := g.strOperand(ex.Args[1])
			cc := g.strOperand(ex.Args[2])
			opt := g.strOperand(ex.Args[3])
			args := g.expr(ex.Args[4])
			return "gors_native_c(" + source + ", " + output + ", " + cc + ", " + opt + ", " + args + ")"
		case "len":
			if len(ex.Args) == 1 {
				if _, isSlice := g.info.ExprTypes[ex.Args[0]].(*sema.Slice); isSlice {
					return "(" + g.expr(ex.Args[0]) + ").len"
				}
			}
			return "strlen(" + g.expr(ex.Args[0]) + ")"
		case "push":
			ptr := g.temp()
			g.line("%s %s = %s;", cType(g.info.ExprTypes[ex.Args[0]]), ptr, g.expr(ex.Args[0]))
			sl := g.info.ExprTypes[ex.Args[0]].(*sema.Ptr).Elem.(*sema.Slice)
			return sema.MonoName(sl) + "_push(" + ptr + ", " + g.take(ex.Args[1]) + ")"
		case "box":
			bt, ok := g.info.ExprTypes[ex].(*sema.BoxT)
			if !ok {
				return "0"
			}
			return sema.MonoName(bt) + "_new(" + g.take(ex.Args[0]) + ")"
		case "unbox":
			bt, ok := g.info.ExprTypes[ex.Args[0]].(*sema.BoxT)
			if !ok {
				return "0"
			}
			return sema.MonoName(bt) + "_take(" + g.take(ex.Args[0]) + ")"
		case "trim":
			return "gors_trim(" + g.strOperand(ex.Args[0]) + ")"
		case "contains":
			return "gors_contains(" + g.strOperand(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ")"
		case "starts_with":
			return "gors_starts_with(" + g.strOperand(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ")"
		case "ends_with":
			return "gors_ends_with(" + g.strOperand(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ")"
		case "to_upper":
			return "gors_case(" + g.strOperand(ex.Args[0]) + ", true)"
		case "to_lower":
			return "gors_case(" + g.strOperand(ex.Args[0]) + ", false)"
		case "replace":
			return "gors_replace(" + g.strOperand(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ", " + g.strOperand(ex.Args[2]) + ")"
		case "split":
			return "gors_split(" + g.strOperand(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ")"
		case "join":
			return "gors_join(" + g.expr(ex.Args[0]) + ", " + g.strOperand(ex.Args[1]) + ")"
		case "parse_int":
			return "gors_parse_int(" + g.strOperand(ex.Args[0]) + ")"
		case "int_to_string":
			return "gors_int_to_string(" + g.expr(ex.Args[0]) + ")"
		case "abs":
			return "gors_abs(" + g.expr(ex.Args[0]) + ")"
		case "min":
			return "gors_min(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "max":
			return "gors_max(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "sqrt":
			return "sqrt(" + g.expr(ex.Args[0]) + ")"
		case "floor":
			return "floor(" + g.expr(ex.Args[0]) + ")"
		case "ceil":
			return "ceil(" + g.expr(ex.Args[0]) + ")"
		case "pow":
			return "pow(" + g.expr(ex.Args[0]) + ", " + g.expr(ex.Args[1]) + ")"
		case "file_exists":
			return "gors_file_exists(" + g.strOperand(ex.Args[0]) + ")"
		case "read_text":
			return "gors_read_text(" + g.strOperand(ex.Args[0]) + ")"
		case "remove_file":
			return "gors_remove_file(" + g.strOperand(ex.Args[0]) + ")"
		case "env_var":
			return "gors_env_var(" + g.strOperand(ex.Args[0]) + ")"
		case "exit":
			return "exit((int)" + g.expr(ex.Args[0]) + ")"
		case "sort_ints", "sort_strings":
			base := g.place(ex.Args[0])
			if addr, ok := ex.Args[0].(*ast.AddrOf); ok {
				base = g.place(addr.X)
			}
			fn := "gors_sort_ints"
			if id.Name == "sort_strings" {
				fn = "gors_sort_strings"
			}
			return fn + "(" + base + ".data, " + base + ".len)"

		}
	}
	if field, ok := ex.Fn.(*ast.Field); ok && g.info.MethodSel[field] {
		return g.methodCall(ex, field)
	}
	return mangle(callName(ex.Fn)) + "(" + g.args(ex.Args) + ")"
}

func (g *gen) sliceLit(ex *ast.SliceLit) string {
	sl, ok := g.info.ExprTypes[ex].(*sema.Slice)
	if !ok {
		return "0"
	}
	name := sema.MonoName(sl)
	if len(ex.Elems) == 0 {
		return "(" + name + "){0}"
	}
	var parts []string
	for _, e := range ex.Elems {
		parts = append(parts, g.take(e))
	}
	n := strconv.Itoa(len(ex.Elems))
	elem := cType(sl.Elem)
	return "(" + name + "){ .data = (" + elem + "*)gors_dup((" + elem + "[]){" +
		strings.Join(parts, ", ") + "}, " + n + ", sizeof(" + elem + ")), .len = " + n + ", .cap = " + n + " }"
}

func (g *gen) lowerTry(ex *ast.TryExpr) string {
	rt, ok := g.info.ExprTypes[ex.X].(*sema.ResultT)
	if !ok {
		return "0"
	}
	ct := cType(rt)
	inner := g.take(ex.X)
	if ownsValue(g.info.ExprTypes[ex.X]) {
		g.markMoved(inner)
	}
	tmp := g.temp()
	g.emitPending("%s %s = %s;", ct, tmp, inner)
	g.emitPending("if (!%s.ok) {", tmp)

	// Emit the early-return branch separately so it can release every live
	// owner without disturbing the ownership state of the happy path.
	g.flush()
	snap := g.snapshotOwned()
	var buf bytes.Buffer
	oldOut, oldInd := g.out, g.ind
	g.out = &buf
	g.ind = oldInd + 1
	g.line("%s __gors_ret = { .err = %s.err };", cType(g.retType), tmp)
	g.dropAll()
	g.line("return __gors_ret;")
	g.out = oldOut
	g.ind = oldInd
	g.restoreOwned(snap)

	g.pending.Write(buf.Bytes())
	g.emitPending("}")
	return tmp + ".val"
}

func (g *gen) snapshotOwned() []bool {
	var out []bool
	for _, sc := range g.scopes {
		for _, v := range sc.vars {
			out = append(out, v.owned)
		}
	}
	return out
}

func (g *gen) restoreOwned(snap []bool) {
	i := 0
	for _, sc := range g.scopes {
		for j := range sc.vars {
			if i < len(snap) {
				sc.vars[j].owned = snap[i]
			}
			i++
		}
	}
}

func (g *gen) methodCall(c *ast.Call, field *ast.Field) string {
	recvType := g.info.ExprTypes[field.X]
	base := recvType
	if p, ok := base.(*sema.Ptr); ok {
		base = p.Elem
	}
	st, ok := base.(*sema.StructT)
	if !ok {
		return "0"
	}
	name := methodName(st.Name, field.Name)
	var recv string
	_, havePtr := recvType.(*sema.Ptr)
	wantPtr := false
	if sig := g.info.Methods[st.Name][field.Name]; sig != nil && len(sig.Params) > 0 {
		if _, ok := sig.Params[0].(*sema.Ptr); ok {
			wantPtr = true
		}
	}
	if !wantPtr && ownsValue(recvType) {
		recv = g.take(field.X)
	} else {
		recv = g.expr(field.X)
	}
	switch {
	case wantPtr && !havePtr:
		recv = "&(" + recv + ")"
	case !wantPtr && havePtr:
		recv = "*(" + recv + ")"
	}
	if args := g.args(c.Args); args != "" {
		return name + "(" + recv + ", " + args + ")"
	}
	return name + "(" + recv + ")"
}

func callName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "?"
}

func (g *gen) args(args []ast.Expr) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = g.take(a)
	}
	return strings.Join(parts, ", ")
}

func (g *gen) printCall(args []ast.Expr, newline, stderr bool) string {
	var fmts []string
	var vals []string
	for _, a := range args {
		t := g.info.ExprTypes[a]
		// String literals passed to println are not allocated.
		if lit, ok := a.(*ast.StringLit); ok {
			fmts = append(fmts, "%s")
			vals = append(vals, cQuote(lit.Value))
			continue
		}
		expr := g.expr(a)
		if p, ok := t.(*sema.Ptr); ok {
			expr = "*(" + expr + ")"
			t = p.Elem
		}
		switch tt := t.(type) {
		case *sema.Basic:
			switch tt.Name {
			case "int":
				fmts = append(fmts, "%lld")
				vals = append(vals, "(long long)("+expr+")")
			case "float":
				fmts = append(fmts, "%s")
				vals = append(vals, "gors_fmt_float((double)("+expr+"), (char[32]){0}, 32)")
			case "bool":
				fmts = append(fmts, "%s")
				vals = append(vals, "(("+expr+") ? \"true\" : \"false\")")
			case "string":
				fmts = append(fmts, "%s")
				vals = append(vals, expr)
			}
		default:
			fmts = append(fmts, "%p")
			vals = append(vals, "(void*)&("+expr+")")
		}
	}
	format := strings.Join(fmts, " ")
	if newline {
		format += "\n"
	}
	call := "printf(" + cQuote(format)
	if stderr {
		call = "fprintf(stderr, " + cQuote(format)
	}
	if len(vals) != 0 {
		call += ", " + strings.Join(vals, ", ")
	}
	return call + ")"
}

func (g *gen) isVoidCall(e ast.Expr) bool {
	call, ok := e.(*ast.Call)
	if !ok {
		return false
	}
	if field, ok := call.Fn.(*ast.Field); ok && g.info.MethodSel[field] {
		recvType := g.info.ExprTypes[field.X]
		base := recvType
		if p, ok := base.(*sema.Ptr); ok {
			base = p.Elem
		}
		if st, ok := base.(*sema.StructT); ok {
			if sig := g.info.Methods[st.Name][field.Name]; sig != nil {
				if _, isVoid := sig.Ret.(*sema.Void); isVoid {
					return true
				}
			}
		}
		return false
	}
	if id, ok := call.Fn.(*ast.Ident); ok {
		switch id.Name {
		case "println", "print", "eprintln", "assert", "push", "exit", "sort_ints", "sort_strings":
			return true
		}
		if sig, ok := g.info.Funcs[id.Name]; ok {
			if _, isVoid := sig.Ret.(*sema.Void); isVoid {
				return true
			}
		}
	}
	return false
}

func (g *gen) typeOf(te ast.TypeExpr) string {
	if te == nil {
		return "void"
	}
	if t, ok := g.resolveType(te); ok {
		return cType(t)
	}
	switch t := te.(type) {
	case *ast.NamedType:
		switch t.Name {
		case "int":
			return "int64_t"
		case "float":
			return "double"
		case "bool":
			return "bool"
		case "string":
			return "gors_str"
		}
		return mangle(t.Name)
	case *ast.PtrType:
		return g.typeOf(t.Elem) + "*"
	case *ast.SliceType:
		return "Slice_int64"
	}
	return "void"
}

func cType(t sema.Type) string {
	switch tt := t.(type) {
	case *sema.Basic:
		switch tt.Name {
		case "int":
			return "int64_t"
		case "float":
			return "double"
		case "bool":
			return "bool"
		case "string":
			return "gors_str"
		}
	case *sema.StructT:
		return mangle(tt.Name)
	case *sema.Ptr:
		return cType(tt.Elem) + "*"
	case *sema.BoxT:
		return cType(tt.Elem) + "*"
	case *sema.Slice:
		return sema.MonoName(tt)
	case *sema.OptionT, *sema.ResultT:
		return sema.MonoName(tt)
	}
	return "int64_t"
}

func isStringType(t sema.Type) bool {
	b, ok := t.(*sema.Basic)
	return ok && b.Name == "string"
}

// indirect reports whether values of t are accessed through a pointer.
func indirect(t sema.Type) bool {
	switch t.(type) {
	case *sema.Ptr, *sema.BoxT:
		return true
	}
	return false
}

func isIntType(t sema.Type) bool {
	b, ok := t.(*sema.Basic)
	return ok && b.Name == "int"
}

// --- naming ---

func cQuote(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString("\\\"")
		case '\\':
			sb.WriteString("\\\\")
		case '\n':
			sb.WriteString("\\n")
		case '\t':
			sb.WriteString("\\t")
		case '\r':
			sb.WriteString("\\r")
		default:
			if r < 0x20 {
				sb.WriteString(fmt.Sprintf("\\%03o", r))
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// Keep user names in a separate, injective namespace from C and runtime names.
func mangle(name string) string {
	if name == "_" || name == "" {
		return name
	}
	return "__gors_user_" + name
}
func parameterName(name string, index int) string {
	if name == "_" {
		return fmt.Sprintf("__gors_arg_%d", index)
	}
	return mangle(name)
}
func methodName(base, name string) string {
	return fmt.Sprintf("__gors_method_%d_%s_%s", len(base), base, name)
}
