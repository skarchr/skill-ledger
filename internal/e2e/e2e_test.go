package e2e

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
)

func TestClonedLedgerPublishesWhileSourceIsOffline(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	ledgerPath := filepath.Join(root, "ledger")
	write(t, filepath.Join(source, "alpha", "SKILL.md"), "# Alpha\n")
	service := ledger.Service{
		LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state-one"),
		LocalSources: []config.LocalSource{{ID: "skills", Path: source}},
	}
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}

	clone := filepath.Join(root, "clone")
	copyTree(t, ledgerPath, clone)
	secondSource := filepath.Join(root, "second-machine", "skills")
	write(t, filepath.Join(secondSource, "alpha", "SKILL.md"), "# Alpha\n")
	cloneService := ledger.Service{
		LedgerPath: clone, StateDir: filepath.Join(root, "state-two"),
		LocalSources: []config.LocalSource{{ID: "skills", Path: secondSource}},
	}
	statuses, err := cloneService.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateCurrent {
		t.Fatalf("rebound status = %+v", statuses)
	}

	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	cloneService.LocalSources = nil
	statuses, err = cloneService.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnbound {
		t.Fatalf("offline status = %+v", statuses)
	}

	target := filepath.Join(root, "target")
	publisher := publish.Service{LedgerPath: clone, StateDir: filepath.Join(root, "state-two")}
	publishPlan, err := publisher.Plan(context.Background(), []config.Target{{Name: "codex", Path: target, Enabled: true}}, publish.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Apply(context.Background(), publishPlan, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, "alpha", "SKILL.md"))
	if err != nil || string(data) != "# Alpha\n" {
		t.Fatalf("published clone content = %q, err = %v", data, err)
	}
}

func TestPublicationFailureRollsBackLinks(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	write(t, filepath.Join(ledgerPath, "alpha", "SKILL.md"), "# Alpha\n")
	write(t, filepath.Join(ledgerPath, "beta", "SKILL.md"), "# Beta\n")
	target := filepath.Join(root, "target")
	publisher := publish.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	plan, err := publisher.Plan(context.Background(), []config.Target{{Name: "codex", Path: target, Enabled: true}}, publish.Options{})
	if err != nil {
		t.Fatal(err)
	}
	publisher.Failure = func(string) error { return errors.New("injected publication failure") }
	if err := publisher.Apply(context.Background(), plan, true); err == nil {
		t.Fatal("expected injected failure")
	}
	for _, name := range []string{"alpha", "beta"} {
		if _, err := os.Lstat(filepath.Join(target, name)); !os.IsNotExist(err) {
			t.Fatalf("link %s survived rollback: %v", name, err)
		}
	}
}

func copyTree(t *testing.T, source, destination string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
