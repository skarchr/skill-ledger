package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
)

// Rename changes the ledger identity while preserving the original target name.
// updateLinks runs under the ledger lock and must restore its changes on failure.
func (s Service) Rename(ctx context.Context, oldName, newName string, updateLinks func(string, string) error) error {
	if err := domain.ValidateSkillName(oldName); err != nil {
		return err
	}
	if err := domain.ValidateLedgerName(newName); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if oldName == newName {
		return nil
	}
	return s.withLock(func() (result error) {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		manifest, err := config.LoadManifest(s.LedgerPath)
		if err != nil {
			return err
		}
		if _, exists := manifest.Find(newName); exists {
			return fmt.Errorf("ledger name %q already exists", newName)
		}
		oldPath, newPath := filepath.Join(s.LedgerPath, oldName), filepath.Join(s.LedgerPath, newName)
		oldPath, err = filepath.Abs(oldPath)
		if err != nil {
			return err
		}
		newPath, err = filepath.Abs(newPath)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(newPath); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("ledger name %q already exists or cannot be inspected", newName)
		}
		if _, exists, err := hashIfPackage(oldPath); err != nil || !exists {
			return fmt.Errorf("skill %q is missing or invalid", oldName)
		}
		skill, tracked := manifest.Find(oldName)
		if !tracked {
			skill = domain.Skill{Name: oldName, Ownership: domain.OwnershipNative}
		}
		skill.OriginalName = skill.TargetName()
		skill.Name = newName
		previous, err := os.ReadFile(filepath.Join(s.LedgerPath, config.ManifestName))
		hadManifest := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		backupOld, err := s.overwriteBackupPath(oldName)
		if err != nil {
			return err
		}
		backupNew, err := s.overwriteBackupPath(newName)
		if err != nil {
			return err
		}
		backupData, err := os.ReadFile(filepath.Join(backupOld, "metadata.json"))
		hasBackup := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if hasBackup {
			if _, err := os.Lstat(backupNew); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("name %q has an overwrite backup", newName)
			}
		}
		if err := os.Rename(oldPath, newPath); err != nil {
			return err
		}
		movedBackup := false
		defer func() {
			if result == nil {
				return
			}
			result = errors.Join(result, os.Rename(newPath, oldPath))
			if movedBackup {
				result = errors.Join(result, os.Rename(backupNew, backupOld), os.WriteFile(filepath.Join(backupOld, "metadata.json"), backupData, 0600))
			}
			if hadManifest {
				result = errors.Join(result, os.WriteFile(filepath.Join(s.LedgerPath, config.ManifestName), previous, 0600))
			} else {
				err := os.Remove(filepath.Join(s.LedgerPath, config.ManifestName))
				if !errors.Is(err, os.ErrNotExist) {
					result = errors.Join(result, err)
				}
			}
		}()
		if hasBackup {
			var backup OverwriteBackup
			if err := json.Unmarshal(backupData, &backup); err != nil {
				return err
			}
			backup.Name = newName
			backup.OriginalSkill.OriginalName = backup.OriginalSkill.TargetName()
			backup.OriginalSkill.Name = newName
			data, err := json.MarshalIndent(backup, "", "  ")
			if err != nil {
				return err
			}
			if err := os.Rename(backupOld, backupNew); err != nil {
				return err
			}
			movedBackup = true
			if err := os.WriteFile(filepath.Join(backupNew, "metadata.json"), data, 0600); err != nil {
				return err
			}
		}
		manifest.Remove(oldName)
		manifest.Upsert(skill)
		if err := config.SaveManifest(s.LedgerPath, manifest); err != nil {
			return err
		}
		if updateLinks != nil {
			return updateLinks(oldPath, newPath)
		}
		return nil
	})
}

// CheckRenameName provides early input feedback; Rename rechecks under its lock.
func (s Service) CheckRenameName(oldName, newName string) error {
	if err := domain.ValidateLedgerName(newName); err != nil {
		return err
	}
	if oldName == newName {
		return nil
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return err
	}
	if _, exists := manifest.Find(newName); exists {
		return fmt.Errorf("ledger name %q already exists", newName)
	}
	if _, err := os.Lstat(filepath.Join(s.LedgerPath, newName)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ledger name %q already exists or cannot be inspected", newName)
	}
	return nil
}

func (s Service) SetImportName(plan *ImportPlan, oldName, newName string) error {
	if err := domain.ValidateLedgerName(newName); err != nil {
		return err
	}
	if oldName == newName {
		return nil
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return err
	}
	if _, ok := manifest.Find(newName); ok {
		return fmt.Errorf("ledger name %q already exists", newName)
	}
	if _, err := os.Lstat(filepath.Join(s.LedgerPath, newName)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ledger name %q already exists or cannot be inspected", newName)
	}
	index := -1
	for i, candidate := range plan.Candidates {
		if candidate.Skill.Name == newName {
			return fmt.Errorf("ledger name %q is already selected", newName)
		}
		if candidate.Skill.Name == oldName {
			if candidate.HadExisting || candidate.ExpectedRecord != nil {
				return fmt.Errorf("existing imports must be renamed from the dashboard")
			}
			index = i
		}
	}
	if index < 0 {
		return fmt.Errorf("import %q not found", oldName)
	}
	plan.Candidates[index].Skill.Name = newName
	for i := range plan.Diagnostics {
		if plan.Diagnostics[i].Skill == oldName {
			plan.Diagnostics[i].Skill = newName
		}
	}
	for i := range plan.Actions {
		if plan.Actions[i].Skill == oldName {
			plan.Actions[i].Skill = newName
			plan.Actions[i].Target = filepath.Join(s.LedgerPath, newName)
		}
	}
	return nil
}
