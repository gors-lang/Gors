package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gors/internal/compiler"
)

// writeProject creates a manifest, a vendored dependency, and an entry file.
func writeProject(t *testing.T, depBody string) (dir, entry string) {
	t.Helper()
	dir = t.TempDir()
	files := map[string]string{
		"gors.toml": `[package]
name = "demo"
version = "0.1.0"

[dependencies]
math = "vendor/math"
`,
		"vendor/math/math.gors": depBody,
		"src/main.gors": `import m "math/math.gors"
fn main() { println(m::double(21)) }
`,
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, filepath.Join(dir, "src", "main.gors")
}

func TestManifestDependency(t *testing.T) {
	dir, entry := writeProject(t, "pub fn double(x: int) -> int { return x * 2 }\n")
	for _, backend := range []compiler.Backend{compiler.BackendC, compiler.BackendGo} {
		out, errs := compiler.CompileFile(entry, backend)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", backend, errs)
		}
		if !strings.Contains(out, "double") {
			t.Fatalf("%s: dependency function is missing from the output", backend)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "gors.lock")); err != nil {
		t.Fatalf("lock file was not written: %v", err)
	}
}

func TestManifestLockRejectsChangedDependency(t *testing.T) {
	dir, entry := writeProject(t, "pub fn double(x: int) -> int { return x * 2 }\n")
	if _, errs := compiler.CompileFile(entry, compiler.BackendGo); len(errs) > 0 {
		t.Fatalf("first build: %v", errs)
	}

	dep := filepath.Join(dir, "vendor", "math", "math.gors")
	if err := os.WriteFile(dep, []byte("pub fn double(x: int) -> int { return x * 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errs := compiler.CompileFile(entry, compiler.BackendGo)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "gors mod update") {
		t.Fatalf("expected a stale lock error, got %v", errs)
	}

	if _, err := compiler.UpdateLock(dir); err != nil {
		t.Fatal(err)
	}
	if _, errs := compiler.CompileFile(entry, compiler.BackendGo); len(errs) > 0 {
		t.Fatalf("after update: %v", errs)
	}
}

func TestManifestRejectsMissingDependency(t *testing.T) {
	dir, entry := writeProject(t, "pub fn double(x: int) -> int { return x * 2 }\n")
	if err := os.RemoveAll(filepath.Join(dir, "vendor")); err != nil {
		t.Fatal(err)
	}
	if _, errs := compiler.CompileFile(entry, compiler.BackendGo); len(errs) == 0 {
		t.Fatal("expected a missing dependency error")
	}
}

func TestManifestImportOutsideDependency(t *testing.T) {
	dir, entry := writeProject(t, "pub fn double(x: int) -> int { return x * 2 }\n")
	// "other/..." is not a dependency alias, so it stays file-relative.
	body := `import m "other/x.gors"
fn main() {}
`
	if err := os.WriteFile(entry, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errs := compiler.CompileFile(entry, compiler.BackendGo)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "import") {
		t.Fatalf("expected a failed import, got %v", errs)
	}
	_ = dir
}
