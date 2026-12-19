package ledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
)

type Removal struct {
	Name            string `json:"name"`
	ExpectedHash    string `json:"-"`
	ExpectedExists  bool   `json:"-"`
	ExpectedInvalid bool   `json:"-"`
	Tracked         bool   `json:"-"`
}

type RemovePlan struct {
	domain.Plan
	Removals []Removal `json:"-"`
}

const DiagnosticRemoveDiverged = "remove_diverged_skill"

// PlanRemove previews removal from the portable ledger. The higher-level
// removal service coordinates this with cleanup of machine-local managed links.
func (s Service) PlanRemove(ctx context.Context, names []string) (RemovePlan, error) {
	if err := ctx.Err(); err != nil {
		return RemovePlan{}, err
	}
	if len(names) == 0 {
		return RemovePlan{}, domain.NewError(domain.ErrorValidation, "plan removal", "at least one skill name is required", nil)
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return RemovePlan{}, err
	}
	plan := RemovePlan{Plan: domain.Plan{Actions: []domain.Action{}, Diagnostics: []domain.Diagnostic{}}}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		if err := domain.ValidateSkillName(name); err != nil {
			return RemovePlan{}, domain.NewError(domain.ErrorValidation, "plan removal", err.Error(), nil)
		}
		skill, tracked := manifest.Find(name)
		hash, exists, hashErr := hashIfPackage(filepath.Join(s.LedgerPath, name))
		if hashErr != nil && !exists {
			return RemovePlan{}, domain.NewError(domain.ErrorOperational, "plan removal", fmt.Sprintf("inspect skill %q", name), hashErr)
		}
		if !tracked && !exists {
			return RemovePlan{}, domain.NewError(domain.ErrorValidation, "plan removal", fmt.Sprintf("unknown skill %q", name), nil)
		}
		plan.Removals = append(plan.Removals, Removal{Name: name, ExpectedHash: hash, ExpectedExists: exists, ExpectedInvalid: hashErr != nil, Tracked: tracked})
		if !tracked {
			plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
				Code:     "remove_ledger_only_skill",
				Severity: domain.SeverityWarning,
				Skill:    name,
				Message:  "skill has no recorded external source; deleting it removes the only Skill Ledger copy",
			})
		} else if skill.Ownership == domain.OwnershipImported && exists && hashErr == nil && hash != skill.BaselineHash {
			plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
				Code:     DiagnosticRemoveDiverged,
				Severity: domain.SeverityWarning,
				Skill:    name,
				Message:  "skill has diverged from its source; removing it may delete the only available copy of its local changes",
			})
		}
		detail := "remove package and overwrite backup from ledger and local state"
		if !exists {
			detail = "remove missing package record from manifest"
		} else if hashErr != nil {
			plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: "remove_invalid_package", Severity: domain.SeverityWarning, Skill: name, Message: "invalid package will be removed: " + hashErr.Error()})
		}
		plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionRemove, Skill: name, Target: filepath.Join(s.LedgerPath, name), Detail: detail})
	}
	sort.Slice(plan.Removals, func(i, j int) bool { return plan.Removals[i].Name < plan.Removals[j].Name })
	sort.Slice(plan.Actions, func(i, j int) bool { return plan.Actions[i].Skill < plan.Actions[j].Skill })
	return plan, nil
}

func (s Service) ApplyRemove(ctx context.Context, plan RemovePlan, confirmed bool) error {
	if plan.HasErrors() {
		return domain.NewError(domain.ErrorConflict, "apply removal", "plan contains blocking diagnostics", nil)
	}
	if !plan.HasChanges() {
		return nil
	}
	if !confirmed {
		return domain.NewError(domain.ErrorValidation, "apply removal", "confirmation is required", nil)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.withLock(func() error {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		return s.applyRemoveLocked(plan)
	})
}

func (s Service) applyRemoveLocked(plan RemovePlan) (returnErr error) {
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return err
	}
	for _, removal := range plan.Removals {
		current, exists, hashErr := hashIfPackage(filepath.Join(s.LedgerPath, removal.Name))
		_, tracked := manifest.Find(removal.Name)
		staleContent := removal.ExpectedInvalid != (hashErr != nil)
		if !removal.ExpectedInvalid && hashErr != nil {
			staleContent = true
		}
		if !removal.ExpectedInvalid && exists && current != removal.ExpectedHash {
			staleContent = true
		}
		if exists != removal.ExpectedExists || tracked != removal.Tracked || staleContent {
			return domain.NewError(domain.ErrorConflict, "apply removal", fmt.Sprintf("removal plan is stale for skill %q", removal.Name), nil)
		}
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(s.LedgerPath), ".skill-ledger-stage-")
	if err != nil {
		return err
	}
	j := transactionJournal{
		StageDir: stageDir, ManifestPath: filepath.Join(s.LedgerPath, config.ManifestName),
		ManifestNext: filepath.Join(stageDir, "manifest.next"), ManifestBackup: filepath.Join(stageDir, "manifest.backup"),
		Phase: "staged",
	}
	if _, err := os.Lstat(j.ManifestPath); err == nil {
		j.HadManifest = true
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(stageDir)
		return err
	}
	for _, removal := range plan.Removals {
		manifest.Remove(removal.Name)
		backupPath, err := s.overwriteBackupPath(removal.Name)
		if err != nil {
			_ = os.RemoveAll(stageDir)
			return err
		}
		if _, err := os.Lstat(backupPath); err == nil {
			if _, err := os.Lstat(backupPath + ".removed"); !errors.Is(err, os.ErrNotExist) {
				_ = os.RemoveAll(stageDir)
				return fmt.Errorf("overwrite backup removal tombstone already exists or cannot be inspected")
			}
			j.RemovedBackups = append(j.RemovedBackups, removedBackup{Path: backupPath, Tombstone: backupPath + ".removed"})
		} else if !errors.Is(err, os.ErrNotExist) {
			_ = os.RemoveAll(stageDir)
			return err
		}
		if removal.ExpectedExists {
			j.Entries = append(j.Entries, journalEntry{
				Name: removal.Name, Destination: filepath.Join(s.LedgerPath, removal.Name),
				Backup: filepath.Join(stageDir, "backups", removal.Name), HadExisting: true, Deleted: true,
			})
		}
	}
	manifestData, err := config.EncodeManifest(manifest)
	if err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	if err := os.WriteFile(j.ManifestNext, manifestData, 0o600); err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	if err := syncFile(j.ManifestNext); err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	journalPath, err := s.journalPath()
	if err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	if err := writeJournal(journalPath, j); err != nil {
		_ = os.RemoveAll(stageDir)
		return err
	}
	committed := false
	defer func() {
		if returnErr != nil && !committed {
			if rollbackErr := rollback(j); rollbackErr != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("rollback: %w", rollbackErr))
			}
			_ = os.Remove(journalPath)
		}
	}()
	if err := s.fail("after-journal"); err != nil {
		return err
	}
	for _, backup := range j.RemovedBackups {
		if err := os.Rename(backup.Path, backup.Tombstone); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(backup.Path)); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(stageDir, "backups"), 0o700); err != nil {
		return err
	}
	for index, entry := range j.Entries {
		if err := os.Rename(entry.Destination, entry.Backup); err != nil {
			return err
		}
		j.Phase = fmt.Sprintf("package-%d", index+1)
		if err := writeJournal(journalPath, j); err != nil {
			return err
		}
		if err := s.fail("after-package"); err != nil {
			return err
		}
	}
	if j.HadManifest {
		if err := os.Rename(j.ManifestPath, j.ManifestBackup); err != nil {
			return err
		}
	}
	if err := os.Rename(j.ManifestNext, j.ManifestPath); err != nil {
		return err
	}
	j.Phase = "manifest-installed"
	if err := writeJournal(journalPath, j); err != nil {
		return err
	}
	if err := syncDir(s.LedgerPath); err != nil {
		return err
	}
	if err := s.fail("after-manifest"); err != nil {
		return err
	}
	if err := validateCommitted(j); err != nil {
		return err
	}
	committed = true
	if err := deleteRemovedBackups(j); err != nil {
		return err
	}
	if err := os.RemoveAll(stageDir); err != nil {
		return err
	}
	return os.Remove(journalPath)
}
