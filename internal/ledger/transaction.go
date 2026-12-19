package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

type journalEntry struct {
	Name        string `json:"name"`
	Destination string `json:"destination"`
	Staged      string `json:"staged"`
	Backup      string `json:"backup"`
	NewHash     string `json:"new_hash"`
	HadExisting bool   `json:"had_existing"`
	Deleted     bool   `json:"deleted,omitempty"`
}

type transactionJournal struct {
	StageDir          string          `json:"stage_dir"`
	ManifestPath      string          `json:"manifest_path"`
	ManifestNext      string          `json:"manifest_next"`
	ManifestBackup    string          `json:"manifest_backup"`
	HadManifest       bool            `json:"had_manifest"`
	Phase             string          `json:"phase"`
	Entries           []journalEntry  `json:"entries"`
	BackupInstalls    []backupInstall `json:"backup_installs,omitempty"`
	ConsumedBackup    string          `json:"consumed_backup,omitempty"`
	ConsumedTombstone string          `json:"consumed_tombstone,omitempty"`
	RemovedBackups    []removedBackup `json:"removed_backups,omitempty"`
}

type removedBackup struct {
	Path      string `json:"path"`
	Tombstone string `json:"tombstone"`
}

func (s Service) applyImportLocked(plan ImportPlan) (returnErr error) {
	if err := os.MkdirAll(s.LedgerPath, 0o755); err != nil {
		return err
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return err
	}
	backupRecords := make(map[string]overwriteBackupRecord)
	for _, candidate := range plan.Candidates {
		record, tracked := manifest.Find(candidate.Skill.Name)
		if (!candidate.HadExisting && tracked) || (candidate.ExpectedRecord != nil && (!tracked || !reflect.DeepEqual(record, *candidate.ExpectedRecord))) {
			return fmt.Errorf("import plan is stale for skill %q", candidate.Skill.Name)
		}
		current, exists, hashErr := hashIfPackage(filepath.Join(s.LedgerPath, candidate.Skill.Name))
		if hashErr != nil {
			return hashErr
		}
		if exists != candidate.HadExisting || (exists && current != candidate.ExpectedExistingHash) {
			return fmt.Errorf("import plan is stale for skill %q", candidate.Skill.Name)
		}
		if plan.undoBackupName == "" && candidate.HadExisting {
			if original, ok := manifest.Find(candidate.Skill.Name); ok && candidate.ExpectedExistingHash != original.BaselineHash {
				contentHash := candidate.ContentHash
				if contentHash == "" {
					contentHash = candidate.Skill.BaselineHash
				}
				backupRecords[candidate.Skill.Name] = overwriteBackupRecord{metadata: OverwriteBackup{
					SchemaVersion: backupSchemaVersion, Name: candidate.Skill.Name, OverwrittenAt: s.now().UTC(),
					OriginalSkill: original, OverwrittenHash: candidate.ExpectedExistingHash, ReplacementHash: contentHash,
				}}
			}
		}
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(s.LedgerPath), ".skill-ledger-stage-")
	if err != nil {
		return err
	}
	j := transactionJournal{
		StageDir:       stageDir,
		ManifestPath:   filepath.Join(s.LedgerPath, config.ManifestName),
		ManifestNext:   filepath.Join(stageDir, "manifest.next"),
		ManifestBackup: filepath.Join(stageDir, "manifest.backup"),
		Phase:          "staged",
	}
	if _, err := os.Lstat(j.ManifestPath); err == nil {
		j.HadManifest = true
	} else if !errors.Is(err, os.ErrNotExist) {
		os.RemoveAll(stageDir)
		return err
	}
	for _, candidate := range plan.Candidates {
		staged := filepath.Join(stageDir, "packages", candidate.Skill.Name)
		if err := packagefs.Copy(candidate.SourcePath, staged); err != nil {
			os.RemoveAll(stageDir)
			return err
		}
		hash, err := packagefs.Hash(staged)
		expectedHash := candidate.ContentHash
		if expectedHash == "" {
			expectedHash = candidate.Skill.BaselineHash
		}
		if err != nil || hash != expectedHash {
			os.RemoveAll(stageDir)
			return fmt.Errorf("staged package %q did not validate", candidate.Skill.Name)
		}
		manifest.Upsert(candidate.Skill)
		j.Entries = append(j.Entries, journalEntry{
			Name: candidate.Skill.Name, Destination: filepath.Join(s.LedgerPath, candidate.Skill.Name),
			Staged: staged, Backup: filepath.Join(stageDir, "backups", candidate.Skill.Name),
			NewHash: expectedHash, HadExisting: candidate.HadExisting,
		})
		if record, ok := backupRecords[candidate.Skill.Name]; ok {
			record.packagePath = filepath.Join(stageDir, "backups", candidate.Skill.Name)
			backupRecords[candidate.Skill.Name] = record
		}
	}
	manifestData, err := config.EncodeManifest(manifest)
	if err != nil {
		os.RemoveAll(stageDir)
		return err
	}
	if err := os.WriteFile(j.ManifestNext, manifestData, 0o600); err != nil {
		os.RemoveAll(stageDir)
		return err
	}
	if err := syncFile(j.ManifestNext); err != nil {
		os.RemoveAll(stageDir)
		return err
	}
	for _, entry := range j.Entries {
		if _, ok := backupRecords[entry.Name]; !ok {
			continue
		}
		final, err := s.overwriteBackupPath(entry.Name)
		if err != nil {
			os.RemoveAll(stageDir)
			return err
		}
		old := final + ".old"
		if err := os.RemoveAll(old); err != nil {
			os.RemoveAll(stageDir)
			return err
		}
		_, statErr := os.Lstat(final)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			os.RemoveAll(stageDir)
			return statErr
		}
		j.BackupInstalls = append(j.BackupInstalls, backupInstall{Name: entry.Name, Final: final, Old: old, HadOld: statErr == nil})
	}
	if plan.undoBackupName != "" {
		j.ConsumedBackup, err = s.overwriteBackupPath(plan.undoBackupName)
		if err != nil {
			os.RemoveAll(stageDir)
			return err
		}
		j.ConsumedTombstone = j.ConsumedBackup + ".consumed"
		if err := os.RemoveAll(j.ConsumedTombstone); err != nil {
			os.RemoveAll(stageDir)
			return err
		}
	}
	journalPath, err := s.journalPath()
	if err != nil {
		os.RemoveAll(stageDir)
		return err
	}
	if err := writeJournal(journalPath, j); err != nil {
		os.RemoveAll(stageDir)
		return err
	}
	defer func() {
		if returnErr != nil {
			if rollbackErr := rollback(j); rollbackErr != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("rollback: %w", rollbackErr))
			}
			os.Remove(journalPath)
		}
	}()
	if err := s.fail("after-journal"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(stageDir, "backups"), 0o700); err != nil {
		return err
	}
	for index, entry := range j.Entries {
		if entry.HadExisting {
			if err := os.Rename(entry.Destination, entry.Backup); err != nil {
				return err
			}
		}
		if err := os.Rename(entry.Staged, entry.Destination); err != nil {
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
	for _, install := range j.BackupInstalls {
		if err := installOverwriteBackup(backupRecords[install.Name], install); err != nil {
			return err
		}
	}
	if len(j.BackupInstalls) > 0 {
		j.Phase = "backups-installed"
		if err := writeJournal(journalPath, j); err != nil {
			return err
		}
	}
	if j.ConsumedBackup != "" {
		if err := os.Rename(j.ConsumedBackup, j.ConsumedTombstone); err != nil {
			return err
		}
		j.Phase = "backup-consumed"
		if err := writeJournal(journalPath, j); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(j.ManifestPath); err == nil {
		if err := os.Rename(j.ManifestPath, j.ManifestBackup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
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
	if err := os.RemoveAll(stageDir); err != nil {
		return err
	}
	if err := os.Remove(journalPath); err != nil {
		return err
	}
	for _, install := range j.BackupInstalls {
		commitBackupInstall(install)
	}
	if j.ConsumedTombstone != "" {
		_ = os.RemoveAll(j.ConsumedTombstone)
	}
	return nil
}

func (s Service) recoverLocked() error {
	path, err := s.journalPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var j transactionJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return fmt.Errorf("decode transaction journal: %w", err)
	}
	// After manifest installation, a valid package set can be kept and cleanup
	// resumed. Earlier phases or invalid contents require restoring the backups.
	if j.Phase == "manifest-installed" && validateCommitted(j) == nil {
		if err := deleteRemovedBackups(j); err != nil {
			return err
		}
		for _, install := range j.BackupInstalls {
			commitBackupInstall(install)
		}
		if j.ConsumedTombstone != "" {
			_ = os.RemoveAll(j.ConsumedTombstone)
		}
		if err := os.RemoveAll(j.StageDir); err != nil {
			return err
		}
		return os.Remove(path)
	}
	if err := rollback(j); err != nil {
		return err
	}
	return os.Remove(path)
}

func validateCommitted(j transactionJournal) error {
	for _, entry := range j.Entries {
		if entry.Deleted {
			if _, err := os.Lstat(entry.Destination); !errors.Is(err, os.ErrNotExist) {
				if err == nil {
					return fmt.Errorf("deleted package %q still exists", entry.Name)
				}
				return err
			}
			continue
		}
		hash, err := packagefs.Hash(entry.Destination)
		if err != nil || hash != entry.NewHash {
			return fmt.Errorf("committed package %q failed validation", entry.Name)
		}
	}
	_, err := config.LoadManifest(filepath.Dir(j.ManifestPath))
	return err
}

func rollback(j transactionJournal) error {
	var result error
	for _, backup := range j.RemovedBackups {
		if _, err := os.Lstat(backup.Tombstone); err == nil {
			result = errors.Join(result, os.Rename(backup.Tombstone, backup.Path))
		} else if !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	if j.ConsumedTombstone != "" {
		if _, err := os.Lstat(j.ConsumedTombstone); err == nil {
			result = errors.Join(result, os.Rename(j.ConsumedTombstone, j.ConsumedBackup))
		} else if !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	for index := len(j.BackupInstalls) - 1; index >= 0; index-- {
		result = errors.Join(result, rollbackBackupInstall(j.BackupInstalls[index]))
	}
	for index := len(j.Entries) - 1; index >= 0; index-- {
		entry := j.Entries[index]
		if _, err := os.Lstat(entry.Backup); err == nil {
			if removeErr := os.RemoveAll(entry.Destination); removeErr != nil {
				result = errors.Join(result, removeErr)
				continue
			}
			if renameErr := os.Rename(entry.Backup, entry.Destination); renameErr != nil {
				result = errors.Join(result, renameErr)
			}
		} else if !entry.HadExisting {
			if hash, exists, _ := hashIfPackage(entry.Destination); exists && hash == entry.NewHash {
				result = errors.Join(result, os.RemoveAll(entry.Destination))
			}
		}
	}
	if _, err := os.Lstat(j.ManifestBackup); err == nil {
		result = errors.Join(result, os.Remove(j.ManifestPath))
		result = errors.Join(result, os.Rename(j.ManifestBackup, j.ManifestPath))
	} else if !j.HadManifest {
		if _, err := os.Lstat(j.ManifestPath); err == nil {
			result = errors.Join(result, os.Remove(j.ManifestPath))
		} else if !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	result = errors.Join(result, os.RemoveAll(j.StageDir))
	return result
}

func deleteRemovedBackups(j transactionJournal) error {
	for _, backup := range j.RemovedBackups {
		if err := os.RemoveAll(backup.Tombstone); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(backup.Path)); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) journalPath() (string, error) {
	key, err := s.ledgerKey()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(s.StateDir, "transactions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, key+".json"), nil
}

func writeJournal(path string, journal transactionJournal) error {
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := syncFile(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
