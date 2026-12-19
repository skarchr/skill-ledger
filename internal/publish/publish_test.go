package publish

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
)

func TestApplyIsIdempotentAndRemovesOnlyOwnedLinks(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "alpha")
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}

	plan, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != domain.ActionCreate {
		t.Fatalf("unexpected plan: %+v", plan.Actions)
	}
	if err := service.Apply(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	second, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second.HasChanges() {
		t.Fatalf("second plan changed: %+v", second.Actions)
	}
	remove, err := service.Plan(context.Background(), nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), remove, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(targetPath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("owned link not removed: %v", err)
	}
}

func TestUnmanagedCollisionBlocksAndExactAdoptionIsExplicit(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "alpha")
	if err := os.MkdirAll(targetPath, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(targetPath, "alpha")
	if err := os.Symlink(filepath.Join(ledgerPath, "alpha"), link); err != nil {
		t.Fatal(err)
	}
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}
	blocked, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !blocked.HasErrors() {
		t.Fatal("expected unmanaged collision")
	}
	adopt, err := service.Plan(context.Background(), targets, Options{AdoptExact: true})
	if err != nil {
		t.Fatal(err)
	}
	if adopt.HasErrors() || !adopt.HasChanges() {
		t.Fatalf("unexpected adoption plan: %+v", adopt)
	}
	if err := service.Apply(context.Background(), adopt, true); err != nil {
		t.Fatal(err)
	}
}

func TestRegularFileCollisionIsNeverOverwritten(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "alpha")
	if err := os.MkdirAll(targetPath, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(targetPath, "alpha")
	if err := os.WriteFile(path, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	plan, err := service.Plan(context.Background(), []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}, Options{AdoptExact: true})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.HasErrors() {
		t.Fatal("expected collision")
	}
	if err := service.Apply(context.Background(), plan, true); err == nil {
		t.Fatal("expected blocked apply")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "mine" {
		t.Fatalf("unmanaged file changed: %q, %v", data, err)
	}
}

func TestPerSkillTargetSelectionAndAdoptionStatus(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	codexPath := filepath.Join(root, "codex")
	claudePath := filepath.Join(root, "claude")
	writePackage(t, ledgerPath, "alpha")
	writePackage(t, ledgerPath, "beta")
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{
		{Name: "codex", Path: codexPath, Enabled: true},
		{Name: "claude", Path: claudePath, Enabled: true},
	}

	plan, err := service.Plan(context.Background(), targets, Options{
		AdoptExact: true, OnlySkills: []string{"alpha"}, SkillTargets: map[string][]string{"alpha": {"codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(codexPath, "alpha")); err != nil {
		t.Fatalf("selected target was not linked: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(claudePath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("unselected target was linked: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(codexPath, "beta")); !os.IsNotExist(err) {
		t.Fatalf("out-of-scope skill was linked: %v", err)
	}
	adoptions, err := service.Adoptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(adoptions["alpha"]) != 1 || adoptions["alpha"][0].TargetName != "codex" {
		t.Fatalf("unexpected adoptions: %+v", adoptions)
	}

	global, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), global, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(claudePath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("global publish ignored alpha selection: %v", err)
	}
	for _, path := range []string{filepath.Join(codexPath, "beta"), filepath.Join(claudePath, "beta")} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("default selection was not published at %s: %v", path, err)
		}
	}

	remove, err := service.Plan(context.Background(), targets, Options{
		OnlySkills: []string{"alpha"}, SkillTargets: map[string][]string{"alpha": {}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), remove, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(codexPath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("deselected link survived: %v", err)
	}
}

func TestMissingAdoptionsOnlyReportsRemovedOwnedLinks(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "adopted")
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}

	plan, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	writePackage(t, ledgerPath, "newly-imported")
	if err := os.Remove(filepath.Join(targetPath, "adopted")); err != nil {
		t.Fatal(err)
	}

	missing, err := service.MissingAdoptions(targets)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing["adopted"]) != 1 || missing["adopted"][0].TargetName != "codex" {
		t.Fatalf("removed owned link was not reported missing: %+v", missing)
	}
	if len(missing["newly-imported"]) != 0 {
		t.Fatalf("never-adopted skill was reported missing: %+v", missing)
	}
	repair, err := service.Plan(context.Background(), targets, Options{RepairOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range repair.Actions {
		if action.Skill == "newly-imported" {
			t.Fatalf("repair included a never-adopted skill: %+v", repair.Actions)
		}
	}
	if len(repair.Actions) != 1 || repair.Actions[0].Skill != "adopted" || repair.Actions[0].Kind != domain.ActionCreate {
		t.Fatalf("repair did not recreate only the removed owned link: %+v", repair.Actions)
	}
}

func TestScopedAdoptionIgnoresUnrelatedBrokenManagedLink(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "alpha")
	writePackage(t, ledgerPath, "beta")
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}
	initial, err := service.Plan(context.Background(), targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(targetPath, "beta")
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("unmanaged"), 0o644); err != nil {
		t.Fatal(err)
	}

	plan, err := service.Plan(context.Background(), targets, Options{
		OnlySkills: []string{"alpha"}, SkillTargets: map[string][]string{"alpha": {}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasErrors() {
		t.Fatalf("unrelated broken link blocked scoped adoption: %+v", plan.Diagnostics)
	}
}

func writePackage(t *testing.T, ledgerPath, name string) {
	t.Helper()
	path := filepath.Join(ledgerPath, name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
