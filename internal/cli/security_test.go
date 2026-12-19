package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCachePurgeRequiresConfirmationAndPreservesLedgerAndOtherBackups(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	skill := filepath.Join(ledgerPath, "alpha", "SKILL.md")
	writeCLIFile(t, skill, "# alpha")
	link := filepath.Join(root, "target", "alpha")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(skill), link); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(root, "cache", "skill-ledger", "git", strings.Repeat("a", 64)+".git")
	writeCLIFile(t, filepath.Join(mirror, "config"), "cached source")
	sum := sha256.Sum256([]byte(filepath.Clean(ledgerPath)))
	backup := filepath.Join(root, "state", "skill-ledger", "overwrite-backups", fmt.Sprintf("%x", sum), "alpha", "package", "SKILL.md")
	other := filepath.Join(root, "state", "skill-ledger", "overwrite-backups", "other-ledger", "beta", "package", "SKILL.md")
	writeCLIFile(t, backup, "private edit")
	writeCLIFile(t, other, "other ledger")
	var out, errOut bytes.Buffer
	args := []string{"--ledger", ledgerPath, "cache", "purge"}
	if code := Run(context.Background(), args, &out, &errOut, nil); code != 2 {
		t.Fatalf("unconfirmed code=%d: %s", code, errOut.String())
	}
	for _, path := range []string{backup, mirror} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("unconfirmed purge changed %s: %v", path, err)
		}
	}
	out.Reset()
	errOut.Reset()
	if code := Run(context.Background(), append(args, "--yes"), &out, &errOut, nil); code != 0 {
		t.Fatalf("purge code=%d: %s", code, errOut.String())
	}
	for _, path := range []string{backup, mirror} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("purge retained %s: %v", path, err)
		}
	}
	for _, path := range []string{skill, link, other, mirror + ".lock"} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("purge removed %s: %v", path, err)
		}
	}
}
