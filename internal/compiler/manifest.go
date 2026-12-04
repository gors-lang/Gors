package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Manifest is the gors.toml of a project. A project is optional: a single file
// with file-relative imports needs no manifest.
type Manifest struct {
	Path    string
	Dir     string
	Name    string
	Version string
	// Deps maps a dependency alias to the directory or .gors file it names.
	Deps map[string]string
}

const (
	manifestName = "gors.toml"
	lockName     = "gors.lock"
)

// FindManifest walks up from dir looking for gors.toml.
func FindManifest(dir string) (*Manifest, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for {
		candidate := filepath.Join(abs, manifestName)
		if _, err := os.Stat(candidate); err == nil {
			return ParseManifest(candidate)
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return nil, nil
		}
		abs = parent
	}
}

// ParseManifest reads the small TOML subset a manifest uses: [section] headers
// and string values.
func ParseManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	m := &Manifest{Path: abs, Dir: filepath.Dir(abs), Deps: map[string]string{}}
	section := ""
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("%s:%d: malformed section header %q", path, i+1, line)
			}
			section = strings.TrimSpace(strings.Trim(line, "[]"))
			if section != "package" && section != "dependencies" {
				return nil, fmt.Errorf("%s:%d: unknown section %q", path, i+1, section)
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = \"value\"", path, i+1)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
			return nil, fmt.Errorf("%s:%d: %s must be a quoted string", path, i+1, key)
		}
		value = value[1 : len(value)-1]
		switch section {
		case "package":
			switch key {
			case "name":
				m.Name = value
			case "version":
				m.Version = value
			default:
				return nil, fmt.Errorf("%s:%d: unknown package key %q", path, i+1, key)
			}
		case "dependencies":
			if key == "" {
				return nil, fmt.Errorf("%s:%d: dependency alias is empty", path, i+1)
			}
			if _, dup := m.Deps[key]; dup {
				return nil, fmt.Errorf("%s:%d: duplicate dependency %q", path, i+1, key)
			}
			if filepath.IsAbs(value) {
				return nil, fmt.Errorf("%s:%d: dependency %q must be a relative path", path, i+1, key)
			}
			m.Deps[key] = filepath.Join(m.Dir, filepath.FromSlash(value))
		default:
			return nil, fmt.Errorf("%s:%d: %s is outside a section", path, i+1, key)
		}
	}
	return m, nil
}

// WriteManifest writes a manifest for a new project.
func WriteManifest(dir, name, version string) (string, error) {
	path := filepath.Join(dir, manifestName)
	if _, err := os.Stat(path); err == nil {
		return path, fmt.Errorf("%s already exists", path)
	}
	body := fmt.Sprintf(`[package]
name = %q
version = %q

[dependencies]
`, name, version)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return path, err
	}
	return path, nil
}

// DependencyHashes returns the content hash of every declared dependency.
func (m *Manifest) DependencyHashes() (map[string]string, error) {
	hashes := map[string]string{}
	for alias, path := range m.Deps {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("dependency %q must be a directory, got %s", alias, path)
		}
		sum, err := hashTree(path)
		if err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		hashes[alias] = sum
	}
	return hashes, nil
}

// hashTree hashes every .gors file under root in a stable order.
func hashTree(root string) (string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".gors") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, path := range files {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", filepath.ToSlash(rel), len(data))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type lockEntry struct {
	alias, path, sum string
}

func readLock(path string) (map[string]lockEntry, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries := map[string]lockEntry{}
	var cur lockEntry
	flush := func() {
		if cur.alias != "" {
			entries[cur.alias] = cur
		}
		cur = lockEntry{}
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[[") {
			flush()
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), "\"")
		switch key {
		case "alias":
			cur.alias = value
		case "path":
			cur.path = value
		case "sha256":
			cur.sum = value
		}
	}
	flush()
	return entries, nil
}

func writeLock(m *Manifest, hashes map[string]string) error {
	path := filepath.Join(m.Dir, lockName)
	aliases := make([]string, 0, len(hashes))
	for alias := range hashes {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	var b strings.Builder
	b.WriteString("# Generated by gors. Do not edit; run `gors mod update` instead.\n")
	for _, alias := range aliases {
		rel, err := filepath.Rel(m.Dir, m.Deps[alias])
		if err != nil {
			rel = m.Deps[alias]
		}
		b.WriteString("\n[[dependency]]\n")
		fmt.Fprintf(&b, "alias = %q\n", alias)
		fmt.Fprintf(&b, "path = %q\n", filepath.ToSlash(rel))
		fmt.Fprintf(&b, "sha256 = %q\n", hashes[alias])
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// UpdateLock rewrites gors.lock from the current dependency contents.
func UpdateLock(dir string) (string, error) {
	m, err := FindManifest(dir)
	if err != nil {
		return "", err
	}
	if m == nil {
		return "", fmt.Errorf("no %s found in %s or its parents", manifestName, dir)
	}
	hashes, err := m.DependencyHashes()
	if err != nil {
		return "", err
	}
	if err := writeLock(m, hashes); err != nil {
		return "", err
	}
	return filepath.Join(m.Dir, lockName), nil
}

// projectDeps discovers the project of entry and verifies its lock file. It
// returns the absolute dependency directories keyed by alias, or nil when the
// file belongs to no project.
func projectDeps(entry string) (map[string]string, error) {
	m, err := FindManifest(filepath.Dir(entry))
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, nil
	}
	hashes, err := m.DependencyHashes()
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(m.Dir, lockName)
	locked, err := readLock(lockPath)
	if err != nil {
		return nil, err
	}
	if locked == nil {
		// First build of the project records the dependency contents.
		if err := writeLock(m, hashes); err != nil {
			return nil, err
		}
	} else {
		for alias, sum := range hashes {
			old, ok := locked[alias]
			if !ok || old.sum != sum {
				return nil, fmt.Errorf("%s: dependency %q changed since the lock file was written; run `gors mod update`", lockPath, alias)
			}
		}
		for alias := range locked {
			if _, ok := hashes[alias]; !ok {
				return nil, fmt.Errorf("%s: dependency %q is no longer declared; run `gors mod update`", lockPath, alias)
			}
		}
	}
	deps := make(map[string]string, len(m.Deps))
	for alias, path := range m.Deps {
		deps[alias] = path
	}
	return deps, nil
}
