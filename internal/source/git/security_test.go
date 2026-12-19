package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skarchr/skill-ledger/internal/domain"
)

func TestResolveRejectsCredentialsBeforeGitOrCacheWrites(t *testing.T) {
	for _, raw := range []string{
		"https://secret@example.com/repo.git", "https://user:secret@example.com/repo.git",
		"ssh://git:secret@example.com/repo.git", "https://example.com/repo.git?token=secret",
		"https://example.com/repo.git#secret", "ext::secret", "custom://example.com/repo.git",
	} {
		t.Run(raw, func(t *testing.T) {
			runner := &countingRunner{}
			manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), Runner: runner}
			_, err := manager.Resolve(context.Background(), Request{URL: raw})
			if err == nil {
				t.Fatal("unsafe URL accepted")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("URL leaked: %v", err)
			}
			if runner.clones != 0 || runner.fetches != 0 {
				t.Fatal("Git ran before validation")
			}
			if _, err := os.Stat(manager.CacheDir); !os.IsNotExist(err) {
				t.Fatalf("cache written: %v", err)
			}
		})
	}
}

func TestGitImportRejectsSensitiveFilesAndSymlinkEscape(t *testing.T) {
	for _, attack := range []string{"sensitive file", "symlink chain"} {
		t.Run(attack, func(t *testing.T) {
			repo := makeRepository(t)
			if attack == "sensitive file" {
				if err := os.WriteFile(filepath.Join(repo, "alpha", ".env"), []byte("TOKEN=private"), 0600); err != nil {
					t.Fatal(err)
				}
				runGit(t, repo, "add", "-f", "alpha/.env")
			} else {
				for name, target := range map[string]string{"pivot": ".", "escape": "pivot/.."} {
					if err := os.Symlink(target, filepath.Join(repo, "alpha", name)); err != nil {
						t.Fatal(err)
					}
				}
				runGit(t, repo, "add", "alpha")
			}
			runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "malicious package")
			manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
			if _, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"}); err == nil {
				t.Fatal("unsafe Git package accepted")
			}
		})
	}
}

func TestPurgeRemovesSharedMirrorAndCanRefetch(t *testing.T) {
	repo := makeRepository(t)
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	request := Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"}
	result, err := manager.Resolve(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Cleanup()
	if err := manager.Purge(context.Background()); err != nil {
		t.Fatal(err)
	}
	mirrors, err := filepath.Glob(filepath.Join(manager.CacheDir, "git", "*.git"))
	if err != nil || len(mirrors) != 0 {
		t.Fatalf("mirrors remained: %v %v", mirrors, err)
	}
	if _, err := os.Stat(filepath.Join(result.Packages[0].Path, "SKILL.md")); err != nil {
		t.Fatal("purge removed materialized package")
	}
	next, err := manager.Resolve(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	next.Cleanup()
	if err := manager.Purge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Purge(context.Background()); err != nil {
		t.Fatal(err)
	}
}
