package packagefs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSymlinkContainment(t *testing.T) {
	for _, test := range []struct {
		name  string
		links map[string]string
		valid bool
	}{
		{"chain escapes", map[string]string{"pivot": ".", "escape": "pivot/.."}, false},
		{"nested chain escapes", map[string]string{"dir/pivot": "..", "dir/escape": "pivot/.."}, false},
		{"cycle", map[string]string{"a": "b", "b": "a"}, false},
		{"missing", map[string]string{"a": "missing"}, false},
		{"excluded", map[string]string{"a": ".git/config"}, false},
		{"safe chain", map[string]string{"a": "dir", "b": "a/file"}, true},
		{"safe parent", map[string]string{"dir/a": "../SKILL.md"}, true},
		{"safe expanded parents", map[string]string{"pivot": "dir/nested", "a": "pivot/../..", "b": "a/SKILL.md"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "SKILL.md"), "# test", 0644)
			mustWrite(t, filepath.Join(root, "dir", "file"), "data", 0644)
			if err := os.Mkdir(filepath.Join(root, "dir", "nested"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(root, ".git", "config"), "ignored", 0644)
			for name, target := range test.links {
				if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(name))); err != nil {
					t.Fatal(err)
				}
			}
			err := Validate(root)
			if (err == nil) != test.valid {
				t.Fatalf("Validate = %v; valid=%v", err, test.valid)
			}
			destination := filepath.Join(t.TempDir(), "copy")
			err = Copy(root, destination)
			if (err == nil) != test.valid {
				t.Fatalf("Copy = %v; valid=%v", err, test.valid)
			}
			if test.valid {
				before, _ := Hash(root)
				after, err := Hash(destination)
				if err != nil || before != after {
					t.Fatalf("copied hash mismatch: %v", err)
				}
			} else if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatalf("invalid copy left destination: %v", err)
			}
		})
	}
}

func TestImportsRejectSensitiveFilesWithoutExposingContents(t *testing.T) {
	for _, name := range []string{".env", "nested/.env.production", "credentials.json", ".aws/config", ".ssh/id_ed25519", "cert.key", "account.pfx", "secrets/customer.json", ".npmrc", "innocent.txt"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "SKILL.md"), "# test", 0644)
			content := "super-secret-value"
			if name == "innocent.txt" {
				content = "-----BEGIN OPENSSH PRIVATE KEY-----\n" + content
			}
			mustWrite(t, filepath.Join(root, filepath.FromSlash(name)), content, 0600)
			err := ValidateImport(root)
			if err == nil {
				t.Fatal("sensitive import accepted")
			}
			if strings.Contains(err.Error(), "super-secret-value") {
				t.Fatal("error leaked secret")
			}
			if _, err := Hash(root); err != nil {
				t.Fatalf("local sensitive edit prevented ledger inspection: %v", err)
			}
		})
	}
}

func TestImportAllowsTemplatesAndListsIncludedFiles(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "SKILL.md"), "# test", 0644)
	mustWrite(t, filepath.Join(root, ".env.example"), "TOKEN=", 0644)
	mustWrite(t, filepath.Join(root, "data.csv"), "synthetic data", 0644)
	if err := ValidateImport(root); err != nil {
		t.Fatal(err)
	}
	paths, err := FilePaths(root)
	if err != nil || strings.Join(paths, ",") != ".env.example,SKILL.md,data.csv" {
		t.Fatalf("inventory=%v: %v", paths, err)
	}
}
