package publish

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
)

func TestDuplicateNamesAcrossTargetsAndScopedConflict(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	writePackage(t, ledgerPath, "review")
	writePackage(t, ledgerPath, "review-2")
	manifest := domain.NewManifest()
	manifest.Skills = []domain.Skill{
		{Name: "review", OriginalName: "review", Ownership: domain.OwnershipNative},
		{Name: "review-2", OriginalName: "review", Ownership: domain.OwnershipNative},
	}
	if err := config.SaveManifest(ledgerPath, manifest); err != nil {
		t.Fatal(err)
	}
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{
		{Name: "codex", Path: filepath.Join(root, "codex"), Enabled: true},
		{Name: "claude", Path: filepath.Join(root, "claude"), Enabled: true},
	}
	blocked, err := service.Plan(ctx, targets, Options{})
	if err != nil || !blocked.HasErrors() {
		t.Fatalf("full sync should block: %+v %v", blocked, err)
	}
	if err := service.Apply(ctx, blocked, true); err == nil {
		t.Fatal("conflict applied")
	}
	if _, err := os.Stat(targets[0].Path); !os.IsNotExist(err) {
		t.Fatalf("blocked apply changed target: %v", err)
	}
	plan, err := service.Plan(ctx, targets, Options{SkillTargets: map[string][]string{"review": {"codex"}, "review-2": {"claude"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	for index, name := range []string{"review", "review-2"} {
		link, err := os.Readlink(filepath.Join(targets[index].Path, "review"))
		if err != nil || link != filepath.Join(ledgerPath, name) {
			t.Fatalf("original link name: %s %v", link, err)
		}
	}
	scoped, err := service.Plan(ctx, targets, Options{OnlySkills: []string{"review-2"}, SkillTargets: map[string][]string{"review-2": {"codex"}}})
	if err != nil || !scoped.HasErrors() {
		t.Fatalf("scoped conflict lost retained link: %+v %v", scoped, err)
	}
	if err := service.Apply(ctx, scoped, true); err == nil {
		t.Fatal("scoped conflict applied")
	}
	selections, err := service.Selections()
	if err != nil || len(selections["review-2"]) != 1 || selections["review-2"][0] != "claude" {
		t.Fatalf("conflict changed choices: %+v %v", selections, err)
	}
	if err := os.Remove(filepath.Join(targets[1].Path, "review")); err != nil {
		t.Fatal(err)
	}
	missing, err := service.MissingAdoptions(targets)
	if err != nil || len(missing["review-2"]) != 1 {
		t.Fatalf("missing: %+v %v", missing, err)
	}
	repair, err := service.Plan(ctx, targets, Options{RepairOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, repair, true); err != nil {
		t.Fatal(err)
	}
	// Both copies use the original folder name, so only one can occupy the target.
	deselect, err := service.Plan(ctx, targets, Options{OnlySkills: []string{"review"}, SkillTargets: map[string][]string{"review": {}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, deselect, true); err != nil {
		t.Fatal(err)
	}
	adopt, err := service.Plan(ctx, targets, Options{OnlySkills: []string{"review-2"}, SkillTargets: map[string][]string{"review-2": {"codex"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, adopt, true); err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(filepath.Join(targets[0].Path, "review"))
	if err != nil || link != filepath.Join(ledgerPath, "review-2") {
		t.Fatalf("switch: %s %v", link, err)
	}
	forget, err := service.Plan(ctx, targets, Options{ForgetSkills: []string{"review-2"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, forget, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(targets[0].Path, "review")); !os.IsNotExist(err) {
		t.Fatalf("remove original name: %v", err)
	}
}

func TestExactAdoptionUsesOriginalName(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writePackage(t, ledgerPath, "review-2")
	manifest := domain.NewManifest()
	manifest.Skills = []domain.Skill{{Name: "review-2", OriginalName: "review", Ownership: domain.OwnershipNative}}
	if err := config.SaveManifest(ledgerPath, manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(targetPath, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ledgerPath, "review-2"), filepath.Join(targetPath, "review")); err != nil {
		t.Fatal(err)
	}
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}
	blocked, err := service.Plan(context.Background(), targets, Options{})
	if err != nil || !blocked.HasErrors() {
		t.Fatalf("unmanaged exact link: %+v %v", blocked, err)
	}
	plan, err := service.Plan(context.Background(), targets, Options{AdoptExact: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	adopted, err := service.Adoptions()
	if err != nil || len(adopted["review-2"]) != 1 {
		t.Fatalf("adoption: %+v %v", adopted, err)
	}
}
