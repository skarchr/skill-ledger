package packagefs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHashDeterministicAndSensitive(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "SKILL.md"), "# Test\n", 0o644)
	mustWrite(t, filepath.Join(root, "bin", "run"), "#!/bin/sh\n", 0o755)
	first, err := Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("hash not deterministic: %s != %s", first, second)
	}
	if err := os.Chmod(filepath.Join(root, "bin", "run"), 0o644); err != nil {
		t.Fatal(err)
	}
	third, err := Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("executable bit did not affect hash")
	}
}

func TestGeneratedArtifactsDoNotAffectHashOrCopy(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "SKILL.md"), "# Test\n", 0o644)
	mustWrite(t, filepath.Join(root, "scripts", "run.py"), "print('hello')\n", 0o644)
	mustWrite(t, filepath.Join(root, ".skill-ledger-notices", "LICENSE"), "license\n", 0o644)
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	baseline, err := Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	generated := []string{
		"scripts/__pycache__/run.cpython-313.pyc", "scripts/run.pyc", "scripts/run.pyo",
		"scripts/.pytest_cache/v/cache/lastfailed", "scripts/.mypy_cache/cache.json", "scripts/.ruff_cache/cache",
		"scripts/.venv/bin/python", "scripts/venv/bin/python", "node_modules/pkg/index.js",
		"web/.next/server/page.js", "web/.nuxt/cache", "web/.svelte-kit/output", "web/.parcel-cache/data", "web/.turbo/state",
		"zig/.zig-cache/o/artifact", "zig/zig-cache/o/artifact", "nested/.cache/data", "only/nested/__pycache__/module.pyc", "coverage/report.json",
		".coverage", ".coverage.123", "scripts/.DS_Store", "Thumbs.db", "run.test", "run.test.exe", "coverage.out",
	}
	for _, path := range generated {
		mustWrite(t, filepath.Join(root, filepath.FromSlash(path)), "generated\n", 0o644)
	}
	got, err := Hash(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != baseline {
		t.Fatalf("generated artifacts changed hash: %s != %s", got, baseline)
	}
	destination := filepath.Join(t.TempDir(), "copy")
	if err := Copy(root, destination); err != nil {
		t.Fatal(err)
	}
	for _, path := range generated {
		if _, err := os.Lstat(filepath.Join(destination, filepath.FromSlash(path))); !os.IsNotExist(err) {
			t.Fatalf("generated artifact %q was copied: %v", path, err)
		}
	}
	for _, path := range []string{"SKILL.md", "scripts/run.py", ".skill-ledger-notices/LICENSE", "empty"} {
		if _, err := os.Stat(filepath.Join(destination, filepath.FromSlash(path))); err != nil {
			t.Fatalf("source file %q was not copied: %v", path, err)
		}
	}
	for _, path := range []string{"SKILL.md", "scripts/run.py", ".skill-ledger-notices/LICENSE", "dist/run.js", "build/generated.go"} {
		before, err := Hash(root)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(root, filepath.FromSlash(path)), "changed\n", 0o644)
		changed, err := Hash(root)
		if err != nil {
			t.Fatal(err)
		}
		if changed == before {
			t.Fatalf("source file %q did not change hash", path)
		}
	}
}

func TestInspectExtractsDescriptionFromFrontmatter(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "plain",
			content: "---\nname: alpha\ndescription: Does useful work.\n---\n# Alpha\n",
			want:    "Does useful work.",
		},
		{
			name:    "quoted",
			content: "---\ndescription: \"Handles \\\"quoted\\\" text.\"\n---\n",
			want:    "Handles \"quoted\" text.",
		},
		{
			name:    "folded",
			content: "---\ndescription: >-\n  Handles longer descriptions\n  across several lines.\nupdated: 2026-09-18\n---\n",
			want:    "Handles longer descriptions across several lines.",
		},
		{name: "no frontmatter", content: "# Alpha\n", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			mustWrite(t, filepath.Join(root, "SKILL.md"), test.content, 0o644)
			hash, description, err := Inspect(root)
			if err != nil {
				t.Fatal(err)
			}
			if hash == "" {
				t.Fatal("Inspect returned an empty package hash")
			}
			if description != test.want {
				t.Fatalf("description = %q, want %q", description, test.want)
			}
		})
	}
}

func TestValidateRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "SKILL.md"), "# Test\n", 0o644)
	if err := os.Symlink("../../outside", filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := Validate(root); err == nil {
		t.Fatal("expected escaping symlink error")
	}
}

func TestAncestorNoticeSelectionAndCollision(t *testing.T) {
	for _, name := range []string{"LICENSE", "licence.md", "COPYING-MIT", "NOTICE.txt", "copyright_holder"} {
		if !IsNoticeName(name) {
			t.Fatalf("%q was not recognized", name)
		}
	}
	for _, name := range []string{"LICENSED", "NOTICES", "README.md"} {
		if IsNoticeName(name) {
			t.Fatalf("%q was recognized", name)
		}
	}
	for _, name := range []string{"LICENSE", "licence.md", "COPYING-MIT"} {
		if !IsLicenseName(name) {
			t.Fatalf("%q was not recognized as a license", name)
		}
	}
	for _, name := range []string{"NOTICE.txt", "COPYRIGHT", "LICENSED"} {
		if IsLicenseName(name) {
			t.Fatalf("%q was recognized as a license", name)
		}
	}
	if !IsAncestorNotice("LICENSE", "skills/alpha") || !IsAncestorNotice("skills/NOTICE.md", "skills/alpha") || IsAncestorNotice("skills/alpha/LICENSE", "skills/alpha") {
		t.Fatal("ancestor selection is incorrect")
	}
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "SKILL.md"), "# Alpha\n", 0o644)
	paths, err := AttachNotices(root, []Notice{{Path: "LICENSE", Data: []byte("upstream\n"), Mode: 0o644}})
	if err != nil || len(paths) != 1 || paths[0] != ".skill-ledger-notices/LICENSE" {
		t.Fatalf("attached paths = %v, error = %v", paths, err)
	}
	if _, err := AttachNotices(root, nil); err == nil {
		t.Fatal("expected reserved namespace collision")
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
