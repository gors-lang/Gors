# Changelog

## Unreleased

- `match` and `if let` borrow their subject when it is a reference, so a
  function can inspect an `Option` or `Result` it does not own. Bindings become
  references into the subject (`match o { Some(s) => *s }` with `o: &Option<string>`).
- A `match` statement whose arms all leave the block now counts as leaving the
  block, regardless of how many arms it has. Three-arm matches used to report
  `E118: not all paths return a value`.

## 1.0.0-alpha.5

- The bootstrap compiler accepts returned references with lifetime elision and
  local mutable reference bindings, so the self-hosting seed covers the
  reference subset the README used to exclude. A test pins the behaviour.
- Standard library builtins, identical on both backends: `trim`, `contains`,
  `starts_with`, `ends_with`, `to_upper`, `to_lower`, `replace`, `split`,
  `join`, `parse_int`, `int_to_string`, `abs`, `min`, `max`, `sqrt`, `floor`,
  `ceil`, `pow`, `file_exists`, `read_text`, `remove_file`, `env_var`, `exit`,
  `sort_ints`, and `sort_strings`. They borrow their arguments, and a user
  declaration with the same name takes precedence over the builtin.
- Projects: a `gors.toml` manifest declares vendored dependencies, and
  `gors.lock` pins a SHA-256 of each dependency's `.gors` files. An import whose
  first path segment is a dependency alias resolves inside it, so a project no
  longer has to spell out paths relative to every importing file. `gors mod
  init` and `gors mod update` write the manifest and the lock.
- Added `Box<T>`, a single-owner heap cell, so a type can refer to itself:
  `struct Node { value: int, next: Option<Box<Node>> }`. `box(value)` allocates,
  `unbox(cell)` consumes the cell and returns the value, and `*cell` names the
  stored value. The C backend emits drop glue that frees a cell after its
  contents, so recursive values release their whole tree.
- Ownership tracking now records which fields were moved instead of treating the
  whole value as moved, so `tree.left` and `tree.right` can both be consumed.
- `match` takes arbitrary patterns: nested destructuring (`Some(Some(x))`),
  a catch-all `_`, whole-value bindings (`value =>`), and literal patterns on
  `int`, `float`, `bool`, and `string`. Guards (`Some(x) if x > 0 =>`) refine an
  arm and fall through to the next one when they fail. Exhaustiveness is checked
  per variant and per nested payload, and literal matches require a `_` arm.
- Added `assert(condition, message)` to both compilers. A failed assertion
  prints a diagnostic to stderr and exits with status 1.
- Both compilers merge ownership states from branches that can reach the next
  statement. Returning or leaving the current loop iteration no longer makes a
  value appear moved on paths that continue.
- Slice iteration keeps a shared borrow until the loop finishes, including
  when the loop variable holds a copy of a scalar element.
- Bootstrap checks moves of owning values, restores a mutable binding on
  reassignment, and checks conflicts with shared references and call arguments.
- The main compiler also permits reinitializing a moved mutable binding
  through whole-value assignment.
- The bootstrap C23 emitter supports decimal `float` literals, float arithmetic
  and comparisons, printing, and slices of floats.

## 1.0.0-alpha.4

- The self-hosted bootstrap CLI supports `build <file> -o <executable>` and
  `run <file> [-- arguments...]`. It invokes GCC, forwards arguments as
  separate values, and propagates the program's exit status.
- CI builds the compiler from the Linux archive with a GCC-only PATH and
  checks self-hosting, compilation, argument forwarding, and file error status.

## 1.0.0-alpha.3

- Release archives include a verified, self-generated `gors-bootstrap.c` and
  the bootstrap GoRs sources. The packager requires identical C output from
  two consecutive stages before writing the archives.

- The bootstrap compiler can compile its own sources. The self-hosting test
  builds the next two stages with GCC, compares their generated C byte for byte,
  and uses the last stage to build and run the module example.
- Bootstrap supports slices of structs, struct and slice payloads in variants,
  shared local references, scalar and slice references, and `?`.
- Fixed unary minus emission and removed top-level C qualifiers when copying
  values out of shared references.

- The bootstrap compiler supports relative file modules, qualified names,
  and public functions, structs, and methods.
- Added `Option<T>`, `Some`, `None`, and exhaustive `match` in bootstrap.
- Added `bytes_to_string` to convert nonzero bytes to a string.

- The bootstrap compiler supports methods and call-scoped references to structs.
  Tests cover value, shared, and mutable receivers, reference arguments, and
  diagnostics for conflicting borrows in one call.
- The bootstrap compiler supports structs by value, including literals, nested
  fields, field reads and writes, and function arguments and returns.
- The main C backend can iterate over a slice field of an indexed element.

## 1.0.0-alpha.2

- Added `write_text(path, text)` to both main backends and the bootstrap compiler. `gors-bootstrap emit <file> -o <output.c>` writes generated C directly to a file.
- The bootstrap type checker and C emitter support `Result<T, E>`, the `Ok` and `Err` constructors, and exhaustive `match`.
- `read_bytes` reads files in binary mode. The bootstrap compiler builds `wc.gors`, with tests covering empty, binary, and missing files.

## 1.0.0-alpha.1

- The bootstrap compiler supports `[]int`, `[]bool`, and `[]string`, including literals, iteration, element assignment, and `push`. Slicing `[]int` and `[]bool` produces an independent copy.
- Linux and Windows archives include standalone `gors-bootstrap.c` and example programs. The release workflow publishes tags with version suffixes as prereleases.
- The GoRs C emitter supports strings with explicit lengths and `main(args: []string)`, including indexing and `for` iteration.
- Added the first C23 emitter written in GoRs. The `emit` command compiles a subset with `int`, `bool`, functions, and `while`. End-to-end tests compile the generated C and compare it with the main C backend.
- Added an experimental single-file semantic checker written in GoRs to check local names, calls, primitive types, slices, and function returns.
- The GoRs parser builds syntax trees for function and method bodies. Tests cover tree shape, syntax errors, and the source corpus on both backends.
- Fixed name resolution in `for` expressions and slice bounds in file modules.
- The Go backend stores a temporary slice in a local variable before iterating over it with `for`.
- The GoRs parser gained support for struct declarations, function signatures, and method signatures, with byte ranges for function bodies.
- The Go backend uses checked types for struct fields, including `Option` and `Result`.
- The GoRs lexer exposes source bytes and structured tokens through `scan`. The import parser uses it to parse leading `import` declarations.
- Added a GoRs lexer in `bootstrap/lexer` that prints token kinds, positions, and byte ranges. Tests compare it with the main lexer on both backends.
- Fixed the C backend's handling of borrowed values read through dereferencing. Moving an owning value through `*` is rejected.
- Added binary file input through `read_bytes(path)`, stderr output through `eprintln`, and exit codes through `main -> int`. The `examples/wc.gors` example uses all three.
- Both backends accept command-line arguments through `fn main(args: []string)`. `gors run` passes everything after `--` to the program.
- Slicing copyable elements creates independent storage in both backends.
- The C and Go backends report the same bounds diagnostics for string and slice ranges.
- Rejects slicing non-copyable elements with `E183` to prevent double frees from shallow copies in C.
- The source value is protected from modification and moves while evaluating slice bounds. Empty slices avoid null-pointer arithmetic in C.
- Clarified lifetime elision for returned references.

## 0.1.0

- Added local file modules with `import alias "file.gors"`, `alias::name`, and `pub`.
- Added exhaustive `match` for `Option` and `Result`, with ownership transferred into the selected arm.
- Added cleanup for temporaries, remaining fields of partially moved structs, replaced values, and arguments evaluated before early return through `?`.
- Checked references and aliases, call arguments, methods, loops, and branches. Documented the v0.1 lifetime restrictions.
- Added diagnostics with source text, highlights, related locations, and hints.
- Fixed short-circuit evaluation, loop conditions, and `?` with differing success types in both backends. Unified bounds errors.
- Added `gors --version`, the language reference, Linux and Windows CI, and release archives with SHA-256 checksums.
