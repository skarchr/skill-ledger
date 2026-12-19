package removal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
)

func TestRemovalDeletesLedgerPackageAndManagedLink(t *testing.T) {
	service, ledgerPath, targetPath := adoptedSkill(t)
	plan, err := service.Plan(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	var removedLedger, removedLink bool
	for _, action := range plan.Actions {
		if action.Kind != domain.ActionRemove || action.Skill != "alpha" {
			continue
		}
		switch action.Target {
		case filepath.Join(ledgerPath, "alpha"):
			removedLedger = true
		case filepath.Join(targetPath, "alpha"):
			removedLink = true
		}
	}
	if !removedLedger || !removedLink {
		t.Fatalf("combined plan does not show both removals: %+v", plan.Actions)
	}
	if err := service.Apply(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(ledgerPath, "alpha"), filepath.Join(targetPath, "alpha")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("removed path still exists at %s: %v", path, err)
		}
	}
	selections, err := service.Publisher.Selections()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := selections["alpha"]; exists {
		t.Fatalf("removed skill retained an adoption choice: %+v", selections)
	}
}

func TestRemovalRestoresAdoptionWhenLedgerRemovalFails(t *testing.T) {
	service, ledgerPath, targetPath := adoptedSkill(t)
	service.Ledger.Failure = func(point string) error {
		if point == "after-manifest" {
			return errors.New("injected ledger failure")
		}
		return nil
	}
	plan, err := service.Plan(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Apply(context.Background(), plan, true); err == nil {
		t.Fatal("expected removal failure")
	}
	if _, err := os.Stat(filepath.Join(ledgerPath, "alpha", "SKILL.md")); err != nil {
		t.Fatalf("ledger package was not rolled back: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(targetPath, "alpha")); err != nil {
		t.Fatalf("managed link was not restored: %v", err)
	}
	selections, err := service.Publisher.Selections()
	if err != nil {
		t.Fatal(err)
	}
	if got := selections["alpha"]; len(got) != 1 || got[0] != "codex" {
		t.Fatalf("adoption choice was not restored: %+v", selections)
	}
}

func TestRemovalDoesNotDeleteLedgerSkillWhenManagedLinkWasReplaced(t *testing.T) {
	service, ledgerPath, targetPath := adoptedSkill(t)
	linkPath := filepath.Join(targetPath, "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linkPath, []byte("user content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := service.Plan(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.HasErrors() {
		t.Fatalf("replaced managed link did not block removal: %+v", plan)
	}
	if err := service.Apply(context.Background(), plan, true); err == nil {
		t.Fatal("blocked removal unexpectedly applied")
	}
	if _, err := os.Stat(filepath.Join(ledgerPath, "alpha", "SKILL.md")); err != nil {
		t.Fatalf("blocked removal deleted ledger skill: %v", err)
	}
	data, err := os.ReadFile(linkPath)
	if err != nil || string(data) != "user content\n" {
		t.Fatalf("blocked removal changed replacement file: %q, %v", data, err)
	}
}

func adoptedSkill(t *testing.T) (Service, string, string) {
	t.Helper()
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	ledgerService := ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir}
	publisher := publish.Service{LedgerPath: ledgerPath, StateDir: stateDir}
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}
	adoptPlan, err := publisher.Plan(context.Background(), targets, publish.Options{
		AdoptExact: true, OnlySkills: []string{"alpha"}, SkillTargets: map[string][]string{"alpha": {"codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Apply(context.Background(), adoptPlan, true); err != nil {
		t.Fatal(err)
	}
	return Service{Ledger: ledgerService, Publisher: publisher, Targets: targets}, ledgerPath, targetPath
}
