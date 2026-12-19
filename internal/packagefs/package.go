package packagefs

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/skarchr/skill-ledger/internal/domain"
)

func ValidateName(name string) error {
	return domain.ValidateSkillName(name)
}

type Entry struct {
	Path       string
	Type       byte
	Executable bool
	Data       []byte
	Mode       fs.FileMode
}

func Validate(root string) error {
	if err := validateRoot(root); err != nil {
		return err
	}
	_, err := collect(root)
	return err
}

func validateRoot(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("read package: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("package root is not a directory")
	}
	skillInfo, err := os.Lstat(filepath.Join(root, "SKILL.md"))
	if err != nil {
		return fmt.Errorf("package requires SKILL.md: %w", err)
	}
	if !skillInfo.Mode().IsRegular() {
		return fmt.Errorf("SKILL.md must be a regular file")
	}
	return nil
}

func Hash(root string) (string, error) {
	hash, _, err := Inspect(root)
	return hash, err
}

// Inspect derives the hash and display metadata from the same snapshot so
// the description cannot reflect a later edit to SKILL.md.
func Inspect(root string) (hash, description string, err error) {
	if err := validateRoot(root); err != nil {
		return "", "", err
	}
	entries, err := collect(root)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	for _, entry := range entries {
		writeField(h, []byte(entry.Path))
		h.Write([]byte{entry.Type})
		if entry.Executable {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
		writeField(h, entry.Data)
		if entry.Path == "SKILL.md" && entry.Type == 'f' {
			description = skillDescription(entry.Data)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), description, nil
}

// skillDescription is a best-effort display preview, not a YAML parser.
// Whitespace and block styles are flattened for the single-line dashboard.
func skillDescription(data []byte) string {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(strings.TrimPrefix(lines[0], "\ufeff")) != "---" {
		return ""
	}
	for index := 1; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			return ""
		}
		if line != strings.TrimLeft(line, " \t") || !strings.HasPrefix(line, "description:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "description:"))
		if strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			var parts []string
			for next := index + 1; next < len(lines); next++ {
				continuation := lines[next]
				if strings.TrimSpace(continuation) == "---" || strings.TrimSpace(continuation) == "..." {
					break
				}
				if continuation != "" && continuation == strings.TrimLeft(continuation, " \t") {
					break
				}
				if part := strings.TrimSpace(continuation); part != "" {
					parts = append(parts, part)
				}
			}
			return strings.Join(parts, " ")
		}
		if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = strings.ReplaceAll(value[1:len(value)-1], "''", "'")
		} else if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			if unquoted, unquoteErr := strconv.Unquote(value); unquoteErr == nil {
				value = unquoted
			}
		}
		return strings.Join(strings.Fields(value), " ")
	}
	return ""
}

func collect(root string) ([]Entry, error) {
	var entries []Entry
	ignoredParents := make(map[string]bool)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if ignored(rel) {
			for parent := filepath.ToSlash(filepath.Dir(rel)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
				ignoredParents[parent] = true
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := Entry{Path: rel, Executable: info.Mode().Perm()&0o111 != 0, Mode: info.Mode().Perm()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				return fmt.Errorf("symlink %q has absolute target %q", rel, target)
			}
			entry.Type = 'l'
			entry.Data = []byte(filepath.ToSlash(target))
		case info.IsDir():
			entry.Type = 'd'
		case info.Mode().IsRegular():
			entry.Type = 'f'
			entry.Data, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported entry type at %q", rel)
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A generated cache may create parent directories that were absent from
	// the imported package. Omit only parents with no other included entries;
	// ordinary and intentionally empty directories keep their old hash behavior.
	includedParents := make(map[string]bool)
	keep := make(map[string]bool, len(entries))
	for index := len(entries) - 1; index >= 0; index-- {
		entry := entries[index]
		if entry.Type == 'd' && ignoredParents[entry.Path] && !includedParents[entry.Path] {
			continue
		}
		keep[entry.Path] = true
		parent := filepath.ToSlash(filepath.Dir(entry.Path))
		if parent != "." {
			includedParents[parent] = true
		}
	}
	filtered := entries[:0]
	for _, entry := range entries {
		if keep[entry.Path] {
			filtered = append(filtered, entry)
		}
	}
	entries = filtered
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	if err := validateSymlinks(entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// validateSymlinks resolves against the included snapshot, not the source disk.
// Expand links before '..': cleaning paths first can hide escapes through links.
// Targets omitted by the import filter must not become dangling links in a copy.
func validateSymlinks(entries []Entry) error {
	tree := make(map[string]Entry, len(entries))
	for _, entry := range entries {
		tree[entry.Path] = entry
	}
	for _, link := range entries {
		if link.Type != 'l' {
			continue
		}
		pending := strings.Split(link.Path, "/")
		var resolved []string
		expansions := 0
		for len(pending) > 0 {
			component := pending[0]
			pending = pending[1:]
			switch component {
			case "", ".":
				continue
			case "..":
				if len(resolved) == 0 {
					return fmt.Errorf("symlink %q escapes package", link.Path)
				}
				resolved = resolved[:len(resolved)-1]
				continue
			}
			candidate := strings.Join(append(append([]string(nil), resolved...), component), "/")
			entry, exists := tree[candidate]
			if !exists {
				return fmt.Errorf("symlink %q has missing or excluded target %q", link.Path, candidate)
			}
			if entry.Type == 'l' {
				expansions++
				if expansions > 40 {
					return fmt.Errorf("symlink %q is cyclic or exceeds 40 links", link.Path)
				}
				pending = append(strings.Split(string(entry.Data), "/"), pending...)
				continue
			}
			if len(pending) > 0 && entry.Type != 'd' {
				return fmt.Errorf("symlink %q traverses a non-directory", link.Path)
			}
			resolved = append(resolved, component)
		}
	}
	return nil
}

func ignored(rel string) bool {
	parts := strings.Split(rel, "/")
	first := parts[0]
	if first == ".git" || first == "skill-ledger.toml" || strings.HasPrefix(first, ".skill-ledger-txn-") {
		return true
	}
	// Exclude recognizable local caches and dependencies at any depth. Keep
	// generic output directories (for example build and dist): skills may ship them.
	for _, part := range parts {
		switch part {
		case "__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".nox", ".venv", "venv",
			"node_modules", ".next", ".nuxt", ".svelte-kit", ".parcel-cache", ".turbo",
			".zig-cache", "zig-cache", ".cache", "coverage":
			return true
		}
	}
	name := parts[len(parts)-1]
	return strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") ||
		strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".test.exe") || name == "coverage.out" ||
		name == ".DS_Store" || name == "Thumbs.db" || name == ".coverage" || strings.HasPrefix(name, ".coverage.")
}

func writeField(w io.Writer, data []byte) {
	// Length prefixes distinguish field boundaries even when paths or contents
	// contain delimiter bytes. This encoding is part of the stored baseline hash.
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(data)))
	w.Write(size[:])
	w.Write(data)
}
