package ledger

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
)

func serviceWithOverwriteBackup(t *testing.T) Service {
	t.Helper()
	service, source := testService(t)
	ctx := context.Background()
	writeSkill(t, source, "alpha", "# original")
	initial, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, initial, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "private local edit")
	update, err := service.PlanUpdates(ctx, []string{"alpha"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, update, true); err != nil {
		t.Fatal(err)
	}
	return service
}

func TestRecoveryRestoresOrDeletesRemovalBackup(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "uncommitted"
		if committed {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			service := serviceWithOverwriteBackup(t)
			backup, _ := service.overwriteBackupPath("alpha")
			tombstone := backup + ".removed"
			if err := os.Rename(backup, tombstone); err != nil {
				t.Fatal(err)
			}
			stage, err := os.MkdirTemp(filepath.Dir(service.LedgerPath), ".skill-ledger-stage-")
			if err != nil {
				t.Fatal(err)
			}
			phase := "staged"
			if committed {
				phase = "manifest-installed"
			}
			j := transactionJournal{StageDir: stage, ManifestPath: filepath.Join(service.LedgerPath, config.ManifestName), ManifestBackup: filepath.Join(stage, "manifest.backup"), HadManifest: true, Phase: phase, RemovedBackups: []removedBackup{{Path: backup, Tombstone: tombstone}}}
			journalPath, err := service.journalPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := writeJournal(journalPath, j); err != nil {
				t.Fatal(err)
			}
			if err := service.withLock(service.recoverLocked); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(backup); committed && !os.IsNotExist(err) || !committed && err != nil {
				t.Fatalf("backup after recovery: %v", err)
			}
			for _, path := range []string{tombstone, stage, journalPath} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("recovery retained %s: %v", path, err)
				}
			}
		})
	}
}

func TestRemovalDeletesOverwriteBackupAndRollsBackOnFailure(t *testing.T) {
	for _, failure := range []string{"", "after-journal", "after-package", "after-manifest"} {
		t.Run("failure="+failure, func(t *testing.T) {
			service := serviceWithOverwriteBackup(t)
			ctx := context.Background()
			plan, err := service.PlanRemove(ctx, []string{"alpha"})
			if err != nil {
				t.Fatal(err)
			}
			service.Failure = func(point string) error {
				if failure != "" && point == failure {
					return errors.New("injected failure")
				}
				return nil
			}
			err = service.ApplyRemove(ctx, plan, true)
			backup, _ := service.overwriteBackupPath("alpha")
			if failure == "" {
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{backup, backup + ".removed", filepath.Join(service.LedgerPath, "alpha")} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("removed data remained at %s: %v", path, err)
					}
				}
			} else {
				if err == nil {
					t.Fatal("expected failure")
				}
				data, err := os.ReadFile(filepath.Join(backup, "package", "SKILL.md"))
				if err != nil || string(data) != "private local edit" {
					t.Fatalf("backup not restored: %q %v", data, err)
				}
				if _, err := os.Stat(filepath.Join(service.LedgerPath, "alpha", "SKILL.md")); err != nil {
					t.Fatal("ledger not restored")
				}
			}
		})
	}
}

func TestPurgeOverwriteBackupsPreservesLedger(t *testing.T) {
	service := serviceWithOverwriteBackup(t)
	ctx := context.Background()
	if err := service.PurgeOverwriteBackups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.PurgeOverwriteBackups(ctx); err != nil {
		t.Fatal(err)
	}
	backup, _ := service.overwriteBackupPath("alpha")
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, "alpha", "SKILL.md")); err != nil {
		t.Fatal("ledger removed")
	}
}

func TestImportPreviewListsPackageFiles(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# skill")
	writeFile(t, filepath.Join(source, "alpha", "customers.csv"), "synthetic data")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	found := false
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == "package_file_included" && diagnostic.Message == `include package file "customers.csv"` {
			found = true
		}
	}
	if !found {
		t.Fatalf("file absent from preview: %v", plan.Diagnostics)
	}
	writeFile(t, filepath.Join(source, "alpha", ".env"), "TOKEN=private")
	if _, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{}); err == nil {
		t.Fatal("local import accepted sensitive file")
	}
}
