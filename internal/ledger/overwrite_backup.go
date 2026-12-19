package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

const (
	OverwriteBackupTTL  = 7 * 24 * time.Hour
	backupSchemaVersion = 1
)

// OverwriteBackup describes the most recent divergent ledger copy saved before
// an explicit overwrite.
type OverwriteBackup struct {
	SchemaVersion   int          `json:"schema_version"`
	Name            string       `json:"name"`
	OverwrittenAt   time.Time    `json:"overwritten_at"`
	OriginalSkill   domain.Skill `json:"original_skill"`
	OverwrittenHash string       `json:"overwritten_hash"`
	ReplacementHash string       `json:"replacement_hash"`
}

type UndoOverwritePlan struct {
	domain.Plan
	Import ImportPlan      `json:"-"`
	Backup OverwriteBackup `json:"-"`
}

type overwriteBackupRecord struct {
	metadata    OverwriteBackup
	packagePath string
}

type backupInstall struct {
	Name   string `json:"name"`
	Final  string `json:"final"`
	Old    string `json:"old"`
	HadOld bool   `json:"had_old"`
}

func (s Service) PlanUndoOverwrite(ctx context.Context, name string) (UndoOverwritePlan, error) {
	if err := ctx.Err(); err != nil {
		return UndoOverwritePlan{}, err
	}
	if err := domain.ValidateSkillName(name); err != nil {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorValidation, "plan undo overwrite", err.Error(), nil)
	}
	backup, exists, err := s.loadOverwriteBackup(name)
	if err != nil {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorOperational, "plan undo overwrite", "load overwrite backup", err)
	}
	if !exists {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorValidation, "plan undo overwrite", fmt.Sprintf("skill %q has no overwrite backup", name), nil)
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return UndoOverwritePlan{}, err
	}
	currentSkill, tracked := manifest.Find(name)
	if !tracked || currentSkill.Ownership != domain.OwnershipImported {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorConflict, "plan undo overwrite", fmt.Sprintf("skill %q is no longer tracked as an import", name), nil)
	}
	currentHash, exists, err := hashIfPackage(filepath.Join(s.LedgerPath, name))
	if err != nil || !exists {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorConflict, "plan undo overwrite", fmt.Sprintf("skill %q is missing or invalid", name), err)
	}
	if currentHash != backup.ReplacementHash || currentSkill.BaselineHash != backup.ReplacementHash {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorConflict, "plan undo overwrite", fmt.Sprintf("skill %q changed after it was overwritten", name), nil)
	}
	packagePath, err := s.overwriteBackupPackagePath(name)
	if err != nil {
		return UndoOverwritePlan{}, err
	}
	if hash, hashErr := packagefs.Hash(packagePath); hashErr != nil || hash != backup.OverwrittenHash {
		return UndoOverwritePlan{}, domain.NewError(domain.ErrorOperational, "plan undo overwrite", fmt.Sprintf("backup for skill %q is invalid", name), hashErr)
	}
	action := domain.Action{Kind: domain.ActionUpdate, Skill: name, Target: filepath.Join(s.LedgerPath, name), Detail: "restore divergent copy saved before overwrite"}
	importPlan := ImportPlan{
		Plan: domain.Plan{Actions: []domain.Action{action}},
		Candidates: []ImportCandidate{{
			ExpectedRecord: &currentSkill, Skill: backup.OriginalSkill, SourcePath: packagePath, ContentHash: backup.OverwrittenHash,
			HadExisting: true, ExpectedExistingHash: currentHash,
		}},
		undoBackupName: name,
	}
	return UndoOverwritePlan{Plan: importPlan.Plan, Import: importPlan, Backup: backup}, nil
}

func (s Service) ApplyUndoOverwrite(ctx context.Context, plan UndoOverwritePlan, confirmed bool) error {
	return s.ApplyImport(ctx, plan.Import, confirmed)
}

func (s Service) cleanupOverwriteBackupsLocked() error {
	root, err := s.overwriteBackupLedgerRoot()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cutoff := s.now().Add(-OverwriteBackupTTL)
	for _, entry := range entries {
		if entry.Name()[0] == '.' {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				return err
			}
			continue
		}
		if !entry.IsDir() {
			continue
		}
		metadata, readErr := readOverwriteBackup(filepath.Join(root, entry.Name(), "metadata.json"))
		if readErr != nil {
			return readErr
		}
		if !metadata.OverwrittenAt.After(cutoff) {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s Service) loadOverwriteBackupsLocked() (map[string]*OverwriteBackup, error) {
	root, err := s.overwriteBackupLedgerRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]*OverwriteBackup{}, nil
	}
	if err != nil {
		return nil, err
	}
	backups := make(map[string]*OverwriteBackup)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name()[0] == '.' {
			continue
		}
		backup, err := readOverwriteBackup(filepath.Join(root, entry.Name(), "metadata.json"))
		if err != nil {
			return nil, err
		}
		copy := backup
		backups[backup.Name] = &copy
	}
	return backups, nil
}

func (s Service) loadOverwriteBackup(name string) (OverwriteBackup, bool, error) {
	path, err := s.overwriteBackupPath(name)
	if err != nil {
		return OverwriteBackup{}, false, err
	}
	backup, err := readOverwriteBackup(filepath.Join(path, "metadata.json"))
	if errors.Is(err, os.ErrNotExist) {
		return OverwriteBackup{}, false, nil
	}
	if err == nil && !backup.OverwrittenAt.After(s.now().Add(-OverwriteBackupTTL)) {
		return OverwriteBackup{}, false, nil
	}
	return backup, err == nil, err
}

func readOverwriteBackup(path string) (OverwriteBackup, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return OverwriteBackup{}, err
	}
	var backup OverwriteBackup
	if err := json.Unmarshal(data, &backup); err != nil {
		return OverwriteBackup{}, fmt.Errorf("decode overwrite backup: %w", err)
	}
	if backup.SchemaVersion != backupSchemaVersion || backup.Name == "" || backup.OriginalSkill.Name != backup.Name || backup.OverwrittenAt.IsZero() {
		return OverwriteBackup{}, fmt.Errorf("invalid overwrite backup metadata at %s", path)
	}
	if err := domain.ValidateSkillName(backup.Name); err != nil {
		return OverwriteBackup{}, err
	}
	return backup, nil
}

func installOverwriteBackup(record overwriteBackupRecord, install backupInstall) error {
	root := filepath.Dir(install.Final)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(root, ".new-")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(temporary)
		}
	}()
	if err := packagefs.Copy(record.packagePath, filepath.Join(temporary, "package")); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record.metadata, "", "  ")
	if err != nil {
		return err
	}
	metadataPath := filepath.Join(temporary, "metadata.json")
	if err := os.WriteFile(metadataPath, data, 0o600); err != nil {
		return err
	}
	if err := syncFile(metadataPath); err != nil {
		return err
	}
	if install.HadOld {
		if err := os.Rename(install.Final, install.Old); err != nil {
			return err
		}
	}
	if err := os.Rename(temporary, install.Final); err != nil {
		_ = os.Rename(install.Old, install.Final)
		return err
	}
	cleanup = false
	if err := syncDir(root); err != nil {
		return errors.Join(err, rollbackBackupInstall(install))
	}
	return nil
}

func rollbackBackupInstall(install backupInstall) error {
	if install.HadOld {
		if _, err := os.Lstat(install.Old); err == nil {
			if err := os.RemoveAll(install.Final); err != nil {
				return err
			}
			return os.Rename(install.Old, install.Final)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.RemoveAll(install.Final)
}

func commitBackupInstall(install backupInstall) {
	_ = os.RemoveAll(install.Old)
}

func (s Service) overwriteBackupLedgerRoot() (string, error) {
	key, err := s.ledgerKey()
	if err != nil {
		return "", err
	}
	return filepath.Join(s.StateDir, "overwrite-backups", key), nil
}

func (s Service) overwriteBackupPath(name string) (string, error) {
	if err := domain.ValidateSkillName(name); err != nil {
		return "", err
	}
	root, err := s.overwriteBackupLedgerRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, name), nil
}

func (s Service) overwriteBackupPackagePath(name string) (string, error) {
	path, err := s.overwriteBackupPath(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(path, "package"), nil
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
