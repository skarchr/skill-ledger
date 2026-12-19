package publish

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/ledger"
)

func TestRenameNativePreservesTargetAndSelections(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	writePackage(t, ledgerPath, "review")
	service := Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	ls := ledger.Service{LedgerPath: ledgerPath, StateDir: service.StateDir}
	targets := []config.Target{{Name: "codex", Path: filepath.Join(root, "codex"), Enabled: true}}
	plan, err := service.Plan(ctx, targets, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	if err := service.Rename(ctx, ls, "review", "team-review"); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(targets[0].Path, "review")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(ledgerPath, "team-review") {
		t.Fatalf("link: %s %v", target, err)
	}
	receipt, err := service.loadReceipt()
	if err != nil || receipt.Links[0].Skill != "team-review" {
		t.Fatalf("receipt: %+v %v", receipt, err)
	}
	if _, ok := receipt.Selections["review"]; ok {
		t.Fatal("old selection retained")
	}
	plan, err = service.Plan(ctx, targets, Options{})
	if err != nil || plan.HasErrors() || plan.HasChanges() {
		t.Fatalf("sync after rename: %+v %v", plan, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "foreign"), link); err != nil {
		t.Fatal(err)
	}
	if err := service.Rename(ctx, ls, "team-review", "another-review"); err == nil {
		t.Fatal("changed link allowed")
	}
	if _, err := os.Stat(filepath.Join(ledgerPath, "team-review")); err != nil {
		t.Fatal("rename did not roll back", err)
	}
	manifest, _ := config.LoadManifest(ledgerPath)
	if _, ok := manifest.Find("team-review"); !ok {
		t.Fatal("manifest did not roll back")
	}
}
