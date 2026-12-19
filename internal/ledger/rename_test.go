package ledger

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

func TestRenameImportPreservesSourceAndReimportIdentity(t *testing.T) {
	ctx := context.Background()
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	plan, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	before, _ := packagefs.Hash(filepath.Join(service.LedgerPath, "alpha"))
	if err := service.Rename(ctx, "alpha", "team-alpha", nil); err != nil {
		t.Fatal(err)
	}
	manifest, err := config.LoadManifest(service.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	skill, ok := manifest.Find("team-alpha")
	if !ok || skill.TargetName() != "alpha" || skill.Source == nil {
		t.Fatalf("renamed record: %+v", skill)
	}
	after, _ := packagefs.Hash(filepath.Join(service.LedgerPath, "team-alpha"))
	if before != after {
		t.Fatal("contents changed")
	}
	again, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil || again.HasChanges() || again.Actions[0].Skill != "team-alpha" {
		t.Fatalf("reimport: %+v %v", again, err)
	}
	if err := service.Rename(ctx, "team-alpha", "other-alpha", func(string, string) error { return errors.New("link failure") }); err == nil {
		t.Fatal("expected failure")
	}
	manifest, _ = config.LoadManifest(service.LedgerPath)
	if _, ok := manifest.Find("team-alpha"); !ok {
		t.Fatal("rollback lost record")
	}
	if _, err := packagefs.Hash(filepath.Join(service.LedgerPath, "team-alpha")); err != nil {
		t.Fatal(err)
	}
}

func TestEditableImportNameValidationAndApply(t *testing.T) {
	ctx := context.Background()
	service, source := testService(t)
	writeSkill(t, service.LedgerPath, "alpha", "# Existing\n")
	writeSkill(t, source, "alpha", "# Imported\n")
	plan, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", strings.Repeat("a", 65), "../alpha", "has space", "alpha"} {
		if err := service.SetImportName(&plan, "alpha-2", name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	name := strings.Repeat("a", 64)
	if err := service.SetImportName(&plan, "alpha-2", name); err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, "license_file_missing", name) {
		t.Fatalf("warning does not use edited name: %+v", plan.Diagnostics)
	}
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Skill == "alpha-2" {
			t.Fatalf("diagnostic retains suggested name: %+v", diagnostic)
		}
	}
	if err := service.ApplyImport(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	manifest, _ := config.LoadManifest(service.LedgerPath)
	skill, ok := manifest.Find(name)
	if !ok || skill.TargetName() != "alpha" {
		t.Fatalf("record: %+v", skill)
	}
	if err := domain.ValidateLedgerName("ab"); err != nil {
		t.Fatal(err)
	}
}

func TestRenamePreservesOverwriteUndo(t *testing.T) {
	ctx := context.Background()
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Upstream\n")
	plan, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, service.LedgerPath, "alpha", "# My changes\n")
	overwrite, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, overwrite, true); err != nil {
		t.Fatal(err)
	}
	if err := service.Rename(ctx, "alpha", "renamed-alpha", nil); err != nil {
		t.Fatal(err)
	}
	undo, err := service.PlanUndoOverwrite(ctx, "renamed-alpha")
	if err != nil {
		t.Fatal(err)
	}
	if undo.Backup.OriginalSkill.Name != "renamed-alpha" || undo.Backup.OriginalSkill.TargetName() != "alpha" {
		t.Fatalf("backup identity: %+v", undo.Backup)
	}
	if err := service.ApplyUndoOverwrite(ctx, undo, true); err != nil {
		t.Fatal(err)
	}
}
