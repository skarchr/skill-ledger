package ledger

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
)

type contextBlockingRunner struct{}

func (contextBlockingRunner) Run(ctx context.Context, _ ...string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCheckTimesOutUnavailableUpstream(t *testing.T) {
	service, _ := testService(t)
	writeSkill(t, service.LedgerPath, "alpha", "# Alpha\n")
	hash, err := packagefs.Hash(filepath.Join(service.LedgerPath, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	source := domain.Source{
		Kind: domain.SourceGit, URL: "https://example.invalid/skills.git", Ref: "main",
		RefKind: domain.RefBranch, Revision: "0123456789012345678901234567890123456789", Subpath: "alpha",
	}
	manifest := domain.NewManifest()
	manifest.Upsert(domain.Skill{Name: "alpha", Ownership: domain.OwnershipImported, BaselineHash: hash, Source: &source})
	if err := config.SaveManifest(service.LedgerPath, manifest); err != nil {
		t.Fatal(err)
	}
	service.Git = &gitsource.Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), Runner: contextBlockingRunner{}}
	service.CheckTimeout = 20 * time.Millisecond

	started := time.Now()
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("upstream check ignored its timeout: %s", elapsed)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnavailable {
		t.Fatalf("timed-out status = %+v", statuses)
	}
	found := false
	for _, diagnostic := range statuses[0].Diagnostics {
		found = found || diagnostic.Code == DiagnosticSourceCheckTimeout
	}
	if !found {
		t.Fatalf("timeout diagnostic missing: %+v", statuses[0].Diagnostics)
	}
}

func TestGitCheckUsesPackageContentAndUpdate(t *testing.T) {
	service, _ := testService(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-b", "main")
	writeFile(t, filepath.Join(repo, "skills", "alpha", "SKILL.md"), "# Alpha\n")
	gitCommit(t, repo, "initial")
	service.Git = &gitsource.Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}

	plan, err := service.PlanGitImport(context.Background(), gitsource.Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "skills/alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, "license_file_missing", "alpha") {
		t.Fatalf("missing Git license warning: %+v", plan.Diagnostics)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(repo, "README.md"), "unrelated\n")
	gitCommit(t, repo, "unrelated")
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateCurrent {
		t.Fatalf("commit-only movement must remain current: %+v", statuses)
	}

	writeFile(t, filepath.Join(repo, "skills", "alpha", "SKILL.md"), "# Alpha changed\n")
	gitCommit(t, repo, "package update")
	statuses, err = service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].State != domain.StateOutdated {
		t.Fatalf("package change should be outdated: %+v", statuses[0])
	}

	update, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(update.Actions) != 1 || update.Actions[0].Kind != domain.ActionUpdate {
		t.Fatalf("unexpected update plan: %+v", update.Actions)
	}
	if err := service.ApplyImport(context.Background(), update, true); err != nil {
		t.Fatal(err)
	}
	statuses, err = service.Check(context.Background())
	if err != nil || statuses[0].State != domain.StateCurrent {
		t.Fatalf("updated status = %+v, err = %v", statuses, err)
	}
}

func TestGitAncestorNoticeChangeMakesSkillOutdated(t *testing.T) {
	service, _ := testService(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-b", "main")
	writeFile(t, filepath.Join(repo, "LICENSE"), "Copyright original\n")
	writeFile(t, filepath.Join(repo, "skills", "NOTICE.md"), "permission original\n")
	writeFile(t, filepath.Join(repo, "skills", "alpha", "SKILL.md"), "# Alpha\n")
	writeFile(t, filepath.Join(repo, "skills", "alpha", "LICENSE"), "package license\n")
	gitCommit(t, repo, "initial")
	service.Git = &gitsource.Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	plan, err := service.PlanGitImport(context.Background(), gitsource.Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "skills/alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, "upstream_notice_included", "alpha") {
		t.Fatalf("missing preview diagnostics: %+v", plan.Diagnostics)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		filepath.Join(packagefs.NoticeDir, "LICENSE"):             "Copyright original\n",
		filepath.Join(packagefs.NoticeDir, "skills", "NOTICE.md"): "permission original\n",
		"LICENSE": "package license\n",
	} {
		data, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha", name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
	writeFile(t, filepath.Join(repo, "LICENSE"), "Copyright revised\n")
	gitCommit(t, repo, "notice change")
	statuses, err := service.Check(context.Background())
	if err != nil || len(statuses) != 1 || statuses[0].State != domain.StateOutdated {
		t.Fatalf("check = %+v, %v", statuses, err)
	}
	update, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), update, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha", packagefs.NoticeDir, "LICENSE"))
	if err != nil || string(data) != "Copyright revised\n" {
		t.Fatalf("updated notice = %q, %v", data, err)
	}
}

func TestGitTagRemainsPinnedWhenTagMoves(t *testing.T) {
	service, _ := testService(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-b", "main")
	writeFile(t, filepath.Join(repo, "alpha", "SKILL.md"), "# Version one\n")
	gitCommit(t, repo, "version one")
	gitRun(t, repo, "tag", "v1")
	service.Git = &gitsource.Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	plan, err := service.PlanGitImport(context.Background(), gitsource.Request{URL: repo, Ref: "v1", RefKind: domain.RefTag, Subpath: "alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "alpha", "SKILL.md"), "# Version two\n")
	gitCommit(t, repo, "version two")
	gitRun(t, repo, "tag", "-f", "v1")
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateCurrent {
		t.Fatalf("moved pinned tag changed status: %+v", statuses)
	}
}

func gitCommit(t *testing.T, repo, message string) {
	t.Helper()
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", message)
}

func gitRun(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func TestSameNamedGitPackagesHaveIndependentProvenance(t *testing.T) {
	service, _ := testService(t)
	ctx := context.Background()
	service.Git = &gitsource.Manager{CacheDir: filepath.Join(t.TempDir(), "cache"), AllowLocal: true}
	repos := []string{t.TempDir(), t.TempDir()}
	for index, repo := range repos {
		gitRun(t, repo, "init", "-b", "main")
		writeFile(t, filepath.Join(repo, "alpha", "SKILL.md"), "# Alpha\n")
		gitCommit(t, repo, "initial")
		request := gitsource.Request{URL: repo, Ref: "main", RefKind: domain.RefBranch, Subpath: "alpha"}
		plan, err := service.PlanGitImport(ctx, request, ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		name := "alpha"
		if index == 1 {
			name = "alpha-2"
		}
		if len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Name != name || plan.Candidates[0].Skill.TargetName() != "alpha" {
			t.Fatalf("Git import: %+v", plan.Candidates)
		}
		if err := service.ApplyImport(ctx, plan, true); err != nil {
			t.Fatal(err)
		}
		again, err := service.PlanGitImport(ctx, request, ImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer again.Close()
		if again.HasChanges() || again.Actions[0].Skill != name {
			t.Fatalf("Git reimport: %+v", again.Actions)
		}
	}
	writeFile(t, filepath.Join(repos[1], "alpha", "SKILL.md"), "# Updated second\n")
	gitCommit(t, repos[1], "update")
	update, err := service.PlanUpdates(ctx, []string{"alpha-2"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, update, true); err != nil {
		t.Fatal(err)
	}
	for index, name := range []string{"alpha", "alpha-2"} {
		data, err := os.ReadFile(filepath.Join(service.LedgerPath, name, "SKILL.md"))
		expected := "# Alpha\n"
		if index == 1 {
			expected = "# Updated second\n"
		}
		if err != nil || string(data) != expected {
			t.Fatalf("independent content: %s %v", data, err)
		}
	}
}
