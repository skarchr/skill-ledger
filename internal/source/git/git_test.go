package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

type countingRunner struct {
	clones  int
	fetches int
}

func (r *countingRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	if len(args) > 0 && args[0] == "clone" {
		r.clones++
	}
	if len(args) > 2 && args[2] == "fetch" {
		r.fetches++
	}
	return ExecRunner{}.Run(ctx, args...)
}

func TestResolveManyFetchesRepositoryOnce(t *testing.T) {
	repo := makeRepository(t)
	runner := &countingRunner{}
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true, Runner: runner}
	requests := []Request{
		{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"},
		{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "beta"},
	}
	results, itemErrors, err := manager.ResolveMany(context.Background(), requests)
	if err != nil {
		t.Fatal(err)
	}
	for _, itemErr := range itemErrors {
		if itemErr != nil {
			t.Fatal(itemErr)
		}
	}
	for i, result := range results {
		defer result.Cleanup()
		if len(result.Packages) != 1 || result.Packages[0].Name != strings.TrimSpace(requests[i].Subpath) {
			t.Fatalf("result %d = %+v", i, result.Packages)
		}
	}
	if runner.clones != 1 || runner.fetches != 0 {
		t.Fatalf("first batch clone/fetch = %d/%d", runner.clones, runner.fetches)
	}
	results, itemErrors, err = manager.ResolveMany(context.Background(), requests)
	if err != nil {
		t.Fatal(err)
	}
	for _, itemErr := range itemErrors {
		if itemErr != nil {
			t.Fatal(itemErr)
		}
	}
	for _, result := range results {
		result.Cleanup()
	}
	if runner.clones != 1 || runner.fetches != 1 {
		t.Fatalf("second batch clone/fetch = %d/%d", runner.clones, runner.fetches)
	}
}

func TestResolveManyKeepsOtherPackagesWhenOneSubpathFails(t *testing.T) {
	repo := makeRepository(t)
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	results, itemErrors, err := manager.ResolveMany(context.Background(), []Request{
		{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "missing"},
		{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "beta"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if itemErrors[0] == nil || itemErrors[1] != nil || len(results[1].Packages) != 1 || results[1].Packages[0].Name != "beta" {
		t.Fatalf("batch results = %+v, errors = %v", results, itemErrors)
	}
	results[1].Cleanup()
}

func TestResolveMultiplePackagesUsesOneMirror(t *testing.T) {
	repo := makeRepository(t)
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	result, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "."})
	if err != nil {
		t.Fatal(err)
	}
	defer result.Cleanup()
	if len(result.Packages) != 2 || result.Packages[0].Name != "alpha" || result.Packages[1].Name != "beta" {
		t.Fatalf("unexpected packages: %+v", result.Packages)
	}
	for _, pkg := range result.Packages {
		if _, err := packagefs.Hash(pkg.Path); err != nil {
			t.Fatal(err)
		}
	}
	mirrors, err := filepath.Glob(filepath.Join(manager.CacheDir, "git", "*.git"))
	if err != nil || len(mirrors) != 1 {
		t.Fatalf("mirrors = %v, err = %v", mirrors, err)
	}
}

func TestResolveCopiesAncestorNotices(t *testing.T) {
	repo := makeRepository(t)
	for name, content := range map[string]string{
		"LICENSE": "root permission\n", "NOTICE.md": "root attribution\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "notices")
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	result, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	defer result.Cleanup()
	if len(result.Packages) != 1 {
		t.Fatalf("packages = %+v", result.Packages)
	}
	for name, want := range map[string]string{"LICENSE": "root permission\n", "NOTICE.md": "root attribution\n"} {
		data, err := os.ReadFile(filepath.Join(result.Packages[0].Path, packagefs.NoticeDir, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
}

func TestResolveRejectsAncestorNoticeSymlink(t *testing.T) {
	repo := makeRepository(t)
	if err := os.Symlink("missing-license", filepath.Join(repo, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "linked notice")
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	if _, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"}); err == nil {
		t.Fatal("expected ancestor notice symlink error")
	}
}

func TestResolveRepositoryRootSkillAndRejectLFS(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("# Root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "root skill")
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	result, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "."})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Packages) != 1 || result.Packages[0].Name != filepath.Base(repo) {
		t.Fatalf("root packages = %+v", result.Packages)
	}
	result.Cleanup()

	if err := os.WriteFile(filepath.Join(repo, "asset.bin"), []byte("version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "lfs pointer")
	if _, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "."}); err == nil {
		t.Fatal("expected Git LFS rejection")
	}
}

func TestConcurrentResolutionKeepsOneMirror(t *testing.T) {
	repo := makeRepository(t)
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	var wait sync.WaitGroup
	errorsFound := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := manager.Resolve(context.Background(), Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"})
			if err == nil {
				result.Cleanup()
			}
			errorsFound <- err
		}()
	}
	wait.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	mirrors, err := filepath.Glob(filepath.Join(manager.CacheDir, "git", "*.git"))
	if err != nil || len(mirrors) != 1 {
		t.Fatalf("mirrors = %v, err = %v", mirrors, err)
	}
}

func TestResolveRejectsSubmoduleInsidePackage(t *testing.T) {
	child := t.TempDir()
	runGit(t, child, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(child, "README.md"), []byte("child\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, child, "add", ".")
	runGit(t, child, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "child")

	parent := t.TempDir()
	runGit(t, parent, "init", "-b", "main")
	if err := os.MkdirAll(filepath.Join(parent, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", child, "alpha/vendor")
	runGit(t, parent, "add", ".")
	runGit(t, parent, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "submodule")
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	if _, err := manager.Resolve(context.Background(), Request{URL: parent, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"}); err == nil {
		t.Fatal("expected submodule rejection")
	}
}

func TestNormalizeIdentityRedactsCredentials(t *testing.T) {
	got, err := NormalizeIdentity("HTTPS://user:secret@Example.COM:443/org/Repo.git/")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://example.com/org/Repo.git" {
		t.Fatalf("identity = %q", got)
	}
}

func TestPortableRemoteURLPreservesSSHUser(t *testing.T) {
	tests := map[string]string{
		"HTTPS://Example.COM:443/org/Repo.git/":  "https://example.com/org/Repo.git",
		"git@Example.COM:org/Repo.git":           "ssh://git@example.com/org/Repo.git",
		"ssh://git@Example.COM:22/org/Repo.git/": "ssh://git@example.com/org/Repo.git",
	}
	for input, want := range tests {
		got, err := PortableRemoteURL(input)
		if err != nil {
			t.Fatalf("PortableRemoteURL(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("PortableRemoteURL(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestResolveRejectsLocalRepositoryByDefault(t *testing.T) {
	manager := Manager{CacheDir: filepath.Join(t.TempDir(), "cache")}
	if _, err := manager.Resolve(context.Background(), Request{URL: t.TempDir(), Ref: "main", RefKind: domain.RefBranch, Subpath: "."}); err == nil {
		t.Fatal("expected local Git path rejection")
	}
	if _, err := manager.Resolve(context.Background(), Request{URL: "file:///tmp/skills", Ref: "main", RefKind: domain.RefBranch, Subpath: "."}); err == nil {
		t.Fatal("expected file URL rejection")
	}
}

func makeRepository(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	for _, name := range []string{"alpha", "beta"} {
		path := filepath.Join(repo, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "initial")
	return repo
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}
