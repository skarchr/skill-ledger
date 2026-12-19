package local

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/skarchr/skill-ledger/internal/packagefs"
)

type Package struct {
	Name string
	Path string
}

func Discover(input string) ([]Package, error) {
	abs, err := filepath.Abs(input)
	if err != nil {
		return nil, fmt.Errorf("resolve source path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("read source %q: %w", input, err)
	}
	if !info.IsDir() {
		if filepath.Base(abs) != "SKILL.md" {
			return nil, fmt.Errorf("standalone source must be named SKILL.md")
		}
		return one(filepath.Dir(abs))
	}
	if regularFile(filepath.Join(abs, "SKILL.md")) {
		return one(abs)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	packages := make([]Package, 0)
	for _, entry := range entries {
		if !entry.IsDir() || !regularFile(filepath.Join(abs, entry.Name(), "SKILL.md")) {
			continue
		}
		name := entry.Name()
		if err := packagefs.ValidateName(name); err != nil {
			return nil, err
		}
		path := filepath.Join(abs, name)
		if err := packagefs.ValidateImport(path); err != nil {
			return nil, fmt.Errorf("validate %q: %w", name, err)
		}
		packages = append(packages, Package{Name: name, Path: path})
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("no skill packages found in %q", input)
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].Name < packages[j].Name })
	return packages, nil
}

func one(path string) ([]Package, error) {
	name := filepath.Base(path)
	if err := packagefs.ValidateName(name); err != nil {
		return nil, err
	}
	if err := packagefs.ValidateImport(path); err != nil {
		return nil, err
	}
	return []Package{{
		Name: name,
		Path: path,
	}}, nil
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
