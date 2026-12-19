package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverStandaloneSkillFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "alpha")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(path, []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	packages, err := Discover(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 1 || packages[0].Name != "alpha" {
		t.Fatalf("packages = %+v", packages)
	}
}
