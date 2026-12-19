package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestLocalImportApplyAndIdempotence(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "---\nname: alpha\ndescription: Performs alpha work.\n---\n# Alpha\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != domain.ActionCreate {
		t.Fatalf("unexpected plan: %+v", plan.Actions)
	}
	if !hasDiagnostic(plan.Diagnostics, "license_file_missing", "alpha") {
		t.Fatalf("missing license warning: %+v", plan.Diagnostics)
	}
	if err := service.ApplyImport(context.Background(), plan, false); err == nil {
		t.Fatal("expected confirmation error")
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnchecked {
		t.Fatalf("unexpected statuses: %+v", statuses)
	}
	if statuses[0].Description != "Performs alpha work." {
		t.Fatalf("derived description = %q", statuses[0].Description)
	}
	if statuses[0].Source == nil || statuses[0].Source.SourceID != "test-source" || statuses[0].Source.PackagePath != "alpha" {
		t.Fatalf("portable source provenance = %+v", statuses[0].Source)
	}
	manifestData, err := os.ReadFile(filepath.Join(service.LedgerPath, config.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifestData), source) || !strings.Contains(string(manifestData), "source_id = 'test-source'") {
		t.Fatalf("manifest contains machine path or lacks source id: %s", manifestData)
	}
	encoded, err := json.Marshal(statuses[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "description") || strings.Contains(string(encoded), "Performs alpha work.") || strings.Contains(string(encoded), source) {
		t.Fatalf("machine-local data leaked into serialized status: %s", encoded)
	}
	second, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if second.HasChanges() || second.Actions[0].Kind != domain.ActionNoop {
		t.Fatalf("second plan should be idempotent: %+v", second.Actions)
	}
}

func TestLocalImportCopiesAncestorNoticesAndTracksChanges(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	writeFile(t, filepath.Join(source, "LICENSE-MIT"), "Copyright first\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{filepath.Join(source, "alpha")}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, "upstream_notice_included", "alpha") {
		t.Fatalf("missing preview diagnostic: %+v", plan.Diagnostics)
	}
	if hasDiagnostic(plan.Diagnostics, "license_file_missing", "alpha") {
		t.Fatalf("license was present but warning was shown: %+v", plan.Diagnostics)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	noticePath := filepath.Join(service.LedgerPath, "alpha", packagefs.NoticeDir, "LICENSE-MIT")
	data, err := os.ReadFile(noticePath)
	if err != nil || string(data) != "Copyright first\n" {
		t.Fatalf("imported notice = %q, %v", data, err)
	}
	writeFile(t, filepath.Join(source, "LICENSE-MIT"), "Copyright second\n")
	statuses, err := service.Check(context.Background())
	if err != nil || len(statuses) != 1 || statuses[0].State != domain.StateOutdated {
		t.Fatalf("check = %+v, %v", statuses, err)
	}
	update, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), update, true); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(noticePath)
	if err != nil || string(data) != "Copyright second\n" {
		t.Fatalf("updated notice = %q, %v", data, err)
	}
}

func TestNoticeWithoutLicenseStillWarns(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	writeFile(t, filepath.Join(source, "NOTICE.md"), "# Attribution\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{filepath.Join(source, "alpha")}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	if !hasDiagnostic(plan.Diagnostics, "upstream_notice_included", "alpha") || !hasDiagnostic(plan.Diagnostics, "license_file_missing", "alpha") {
		t.Fatalf("notice-only source diagnostics = %+v", plan.Diagnostics)
	}
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == "license_file_missing" && (diagnostic.Severity != domain.SeverityWarning || diagnostic.Message != packagefs.MissingLicenseMessage) {
			t.Fatalf("license warning = %+v", diagnostic)
		}
	}
}

func TestLocalImportRejectsAncestorNoticeSymlinkAndReservedDirectory(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	if err := os.Symlink("missing-license", filepath.Join(source, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink error = %v", err)
	}
	if err := os.Remove(filepath.Join(source, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "alpha", packagefs.NoticeDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{}); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("reserved directory error = %v", err)
	}
}

func TestLocalSourceBindingDistinguishesUnconfiguredFromMissing(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}

	unconfigured := service
	unconfigured.LocalSources = nil
	statuses, err := unconfigured.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnbound || !hasDiagnostic(statuses[0].Diagnostics, "local_source_unconfigured", "alpha") {
		t.Fatalf("unconfigured source status = %+v", statuses)
	}
	update, err := unconfigured.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if update.HasChanges() || !hasDiagnostic(update.Diagnostics, "local_source_unconfigured", "alpha") {
		t.Fatalf("unconfigured update plan = %+v", update.Plan)
	}

	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	statuses, err = service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnavailable || !hasDiagnostic(statuses[0].Diagnostics, "source_unavailable", "alpha") {
		t.Fatalf("missing source status = %+v", statuses)
	}
}

func TestLocalImportProposesUnconfiguredSourceRoot(t *testing.T) {
	service, source := testService(t)
	service.LocalSources = nil
	writeSkill(t, source, "alpha", "# Alpha\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.LocalSources) != 1 || !uuidV4Pattern.MatchString(plan.LocalSources[0].ID) || plan.LocalSources[0].Path != source {
		t.Fatalf("proposed local sources = %+v", plan.LocalSources)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Source == nil || plan.Candidates[0].Skill.Source.SourceID != plan.LocalSources[0].ID || plan.Candidates[0].Skill.Source.PackagePath != "alpha" {
		t.Fatalf("portable provenance = %+v", plan.Candidates)
	}
	if applyErr := service.ApplyImport(context.Background(), plan, true); applyErr == nil || !strings.Contains(applyErr.Error(), "bindings must be saved") {
		t.Fatalf("direct apply without saving the binding = %v", applyErr)
	}
	if _, statErr := os.Stat(filepath.Join(service.LedgerPath, config.ManifestName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("planning changed the ledger: %v", statErr)
	}
}

func TestLocalImportUsesGitRootForAncestorLicense(t *testing.T) {
	for _, gitMarker := range []string{"directory", "worktree file"} {
		t.Run(gitMarker, func(t *testing.T) {
			repo := t.TempDir()
			marker := filepath.Join(repo, ".git")
			if gitMarker == "directory" {
				if err := os.Mkdir(marker, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(marker, []byte("gitdir: /tmp/worktree\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			skills := filepath.Join(repo, "agents", "skills")
			writeSkill(t, skills, "sidecar-comments", "# Sidecar comments\n")
			writeFile(t, filepath.Join(repo, "LICENSE"), "MIT License\n")
			service := Service{LedgerPath: filepath.Join(t.TempDir(), "ledger")}
			plan, err := service.PlanLocalImport(context.Background(), []string{skills}, ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer plan.Close()
			if len(plan.LocalSources) != 1 || plan.LocalSources[0].Path != repo {
				t.Fatalf("proposed local sources = %+v", plan.LocalSources)
			}
			if len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Source.PackagePath != "agents/skills/sidecar-comments" {
				t.Fatalf("package provenance = %+v", plan.Candidates)
			}
			if !hasDiagnostic(plan.Diagnostics, "upstream_notice_included", "sidecar-comments") || hasDiagnostic(plan.Diagnostics, "license_file_missing", "sidecar-comments") {
				t.Fatalf("license diagnostics = %+v", plan.Diagnostics)
			}
			licensePath := filepath.Join(plan.Candidates[0].SourcePath, packagefs.NoticeDir, "LICENSE")
			data, err := os.ReadFile(licensePath)
			if err != nil || string(data) != "MIT License\n" {
				t.Fatalf("attached license = %q, %v", data, err)
			}
		})
	}
}

func TestLocalImportProposesUUIDSourceID(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "My Local Skills!")
	writeSkill(t, source, "alpha", "# Alpha\n")
	service := Service{
		LedgerPath: filepath.Join(root, "ledger"),
		StateDir:   filepath.Join(root, "state"),
		LocalSources: []config.LocalSource{{
			ID: "my-local-skills", Path: filepath.Join(root, "other"),
		}},
	}
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.LocalSources) != 1 || !uuidV4Pattern.MatchString(plan.LocalSources[0].ID) || plan.LocalSources[0].ID == "my-local-skills" || plan.LocalSources[0].Path != source {
		t.Fatalf("proposed local source = %+v", plan.LocalSources)
	}
}

func TestLocalImportDoesNotDeriveSourceIDFromPath(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "selvbetjening-tricks", "skills")
	writeSkill(t, source, "alpha", "# Alpha\n")
	service := Service{LedgerPath: filepath.Join(root, "ledger"), StateDir: filepath.Join(root, "state")}
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.LocalSources) != 1 || !uuidV4Pattern.MatchString(plan.LocalSources[0].ID) || strings.Contains(plan.LocalSources[0].ID, "selvbetjening") || plan.LocalSources[0].Path != source {
		t.Fatalf("proposed local source = %+v", plan.LocalSources)
	}
}

func TestLocalImportAcceptsEditedProposedSourceID(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "skills")
	writeSkill(t, source, "alpha", "# Alpha\n")
	service := Service{LedgerPath: filepath.Join(root, "ledger"), StateDir: filepath.Join(root, "state")}
	custom := config.LocalSource{ID: "team-library", Path: source}
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{ProposedLocalSources: []config.LocalSource{custom}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.LocalSources) != 1 || plan.LocalSources[0] != custom {
		t.Fatalf("proposed local source = %+v", plan.LocalSources)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Source == nil || plan.Candidates[0].Skill.Source.SourceID != "team-library" {
		t.Fatalf("edited source ID was not used: %+v", plan.Candidates)
	}

	invalid := custom
	invalid.ID = "../private"
	if _, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{ProposedLocalSources: []config.LocalSource{invalid}}); err == nil || !strings.Contains(err.Error(), "invalid local source id") {
		t.Fatalf("invalid edited source ID error = %v", err)
	}
}

func TestCopyImportedSkillMakesLedgerOwnedCopy(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# External alpha\n")
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}

	ledgerFile := filepath.Join(service.LedgerPath, "alpha", "SKILL.md")
	if err := os.WriteFile(ledgerFile, []byte("# My alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := service.PlanCopy(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != domain.ActionUpdate {
		t.Fatalf("unexpected copy plan: %+v", plan.Actions)
	}
	if err := service.ApplyCopy(context.Background(), plan, false); err == nil {
		t.Fatal("expected confirmation error")
	}
	if err := service.ApplyCopy(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(ledgerFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "# My alpha\n" {
		t.Fatalf("ledger copy changed: %q", content)
	}
	manifest, err := config.LoadManifest(service.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, tracked := manifest.Find("alpha"); tracked {
		t.Fatal("copied skill still tracks its external source")
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Name != "alpha" || statuses[0].State != domain.StateNative || statuses[0].Source != nil {
		t.Fatalf("copied skill is not ledger-owned: %+v", statuses)
	}
}

func TestFolderImportRenamesExistingNameAndImportsNewSkills(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, service.LedgerPath, "alpha", "# Existing native alpha\n")
	writeSkill(t, source, "alpha", "# Conflicting alpha\n")
	writeSkill(t, source, "beta", "# New beta\n")

	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatalf("folder import was blocked by one existing name: %v", err)
	}
	if len(plan.Candidates) != 2 || plan.Candidates[0].Skill.Name != "alpha-2" || plan.Candidates[0].Skill.TargetName() != "alpha" {
		t.Fatalf("duplicate was not renamed: %+v", plan.Candidates)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}

	alpha, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(alpha) != "# Existing native alpha\n" {
		t.Fatalf("existing alpha was changed: %q", alpha)
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, "beta", "SKILL.md")); err != nil {
		t.Fatalf("new beta was not imported: %v", err)
	}

	if again, err := service.PlanLocalImport(context.Background(), []string{filepath.Join(source, "alpha")}, ImportOptions{}); err != nil || again.HasChanges() {
		t.Fatalf("reimport should be current: %+v %v", again, err)
	}
}

func TestDivergedImportRequiresExplicitOverwrite(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	plan, _ := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Edited\n")
	writeSkill(t, source, "alpha", "# Upstream\n")
	if _, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{}); err == nil {
		t.Fatal("expected divergence conflict")
	}
	overwrite, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(overwrite.Diagnostics, "overwrite_diverged", "alpha") {
		t.Fatalf("missing overwrite warning: %+v", overwrite.Diagnostics)
	}
	if err := service.ApplyImport(context.Background(), overwrite, true); err != nil {
		t.Fatal(err)
	}
}

func TestOverwriteBackupCanRestoreDivergedSkill(t *testing.T) {
	service, source := testService(t)
	overwrittenAt := time.Date(2026, time.September, 21, 12, 30, 0, 0, time.UTC)
	service.Now = func() time.Time { return overwrittenAt }
	writeSkill(t, source, "alpha", "# Alpha\n")
	initial, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Divergent ledger edit\n")
	writeSkill(t, source, "alpha", "# Upstream replacement\n")
	overwrite, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), overwrite, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Backup == nil {
		t.Fatalf("overwrite backup is absent from status: %+v", statuses)
	}
	if !statuses[0].Backup.OverwrittenAt.Equal(overwrittenAt) {
		t.Fatalf("backup time = %v, want %v", statuses[0].Backup.OverwrittenAt, overwrittenAt)
	}

	undo, err := service.PlanUndoOverwrite(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyUndoOverwrite(context.Background(), undo, false); err == nil {
		t.Fatal("undo overwrite did not require confirmation")
	}
	if err := service.ApplyUndoOverwrite(context.Background(), undo, true); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Divergent ledger edit\n" {
		t.Fatalf("restored content = %q", contents)
	}
	statuses, err = service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].State != domain.StateDiverged || statuses[0].Backup != nil {
		t.Fatalf("restored status = %+v, want divergent without backup", statuses[0])
	}
	if _, err := service.PlanUndoOverwrite(context.Background(), "alpha"); err == nil {
		t.Fatal("consumed overwrite backup remained available")
	}
}

func TestOverwriteAndUndoFailuresRollBackBackupState(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	initial, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Diverged\n")
	writeSkill(t, source, "alpha", "# Replacement\n")
	overwrite, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	service.Failure = func(point string) error {
		if point == "after-manifest" {
			return errors.New("injected failure")
		}
		return nil
	}
	if err := service.ApplyImport(context.Background(), overwrite, true); err == nil {
		t.Fatal("expected overwrite failure")
	}
	service.Failure = nil
	contents, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Diverged\n" {
		t.Fatalf("failed overwrite left replacement content: %q", contents)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Backup != nil {
		t.Fatal("failed overwrite left an undo backup")
	}

	overwrite, err = service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), overwrite, true); err != nil {
		t.Fatal(err)
	}
	undo, err := service.PlanUndoOverwrite(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	service.Failure = func(point string) error {
		if point == "after-manifest" {
			return errors.New("injected failure")
		}
		return nil
	}
	if err := service.ApplyUndoOverwrite(context.Background(), undo, true); err == nil {
		t.Fatal("expected undo failure")
	}
	service.Failure = nil
	contents, err = os.ReadFile(filepath.Join(service.LedgerPath, "alpha", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Replacement\n" {
		t.Fatalf("failed undo left restored content: %q", contents)
	}
	statuses, err = service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Backup == nil {
		t.Fatal("failed undo consumed the overwrite backup")
	}
}

func TestOverwriteBackupExpiresAfterSevenDays(t *testing.T) {
	service, source := testService(t)
	now := time.Date(2026, time.September, 1, 9, 0, 0, 0, time.UTC)
	service.Now = func() time.Time { return now }
	writeSkill(t, source, "alpha", "# Alpha\n")
	initial, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Diverged\n")
	writeSkill(t, source, "alpha", "# Updated\n")
	overwrite, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), overwrite, true); err != nil {
		t.Fatal(err)
	}
	backupPath, err := service.overwriteBackupPath("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("overwrite backup was not stored: %v", err)
	}

	now = now.Add(OverwriteBackupTTL + time.Second)
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Backup != nil {
		t.Fatalf("expired backup remains in status: %+v", statuses)
	}
	if _, err := os.Stat(backupPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired backup remains on disk: %v", err)
	}
}

func TestRegularUpdateDoesNotCreateOverwriteBackup(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	initial, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, source, "alpha", "# Updated\n")
	update, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), update, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Backup != nil {
		t.Fatalf("regular update created an overwrite backup: %+v", statuses)
	}
}

func TestGeneratedArtifactsDoNotDivergeImportedSkill(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	initial, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	packagePath := filepath.Join(service.LedgerPath, "alpha")
	writeFile(t, filepath.Join(packagePath, "scripts", "__pycache__", "run.cpython-313.pyc"), "bytecode")
	writeFile(t, filepath.Join(packagePath, "node_modules", "pkg", "index.js"), "dependency")
	writeFile(t, filepath.Join(packagePath, ".zig-cache", "artifact"), "cache")
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateCurrent {
		t.Fatalf("generated artifacts changed imported skill state: %+v", statuses)
	}
	writeSkill(t, source, "alpha", "# Updated\n")
	update, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{})
	if err != nil {
		t.Fatalf("generated artifacts blocked update: %v", err)
	}
	if len(update.Actions) != 1 || update.Actions[0].Kind != domain.ActionUpdate {
		t.Fatalf("unexpected update plan: %+v", update.Actions)
	}
}

func TestUpdateAllSkipsDivergedSkillsAndUpdatesTheRest(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	writeSkill(t, source, "beta", "# Beta\n")
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Alpha edited locally\n")
	writeSkill(t, source, "beta", "# Beta upstream update\n")

	plan, err := service.PlanUpdates(context.Background(), nil, ImportOptions{})
	if err != nil {
		t.Fatalf("update all was blocked by a diverged skill: %v", err)
	}
	if !hasDiagnostic(plan.Diagnostics, DiagnosticUpdateSkippedDiverged, "alpha") {
		t.Fatalf("diverged skill was not reported as skipped: %+v", plan.Diagnostics)
	}
	for _, action := range plan.Actions {
		if action.Skill == "alpha" {
			t.Fatalf("diverged skill was included in update actions: %+v", plan.Actions)
		}
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Skill != "beta" || plan.Actions[0].Kind != domain.ActionUpdate {
		t.Fatalf("eligible skill was not updated: %+v", plan.Actions)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(service.LedgerPath, "beta", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Beta upstream update\n" {
		t.Fatalf("beta was not updated: %q", contents)
	}

	if _, err := service.PlanUpdates(context.Background(), []string{"alpha"}, ImportOptions{}); err == nil {
		t.Fatal("explicit update of a diverged skill should still require overwrite")
	}
}

func TestRemoveImportedAndNativeSkills(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "imported", "# Imported\n")
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, service.LedgerPath, "native", "# Native\n")

	plan, err := service.PlanRemove(context.Background(), []string{"native", "imported"})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 2 || plan.Actions[0].Kind != domain.ActionRemove {
		t.Fatalf("unexpected removal plan: %+v", plan.Actions)
	}
	if !hasDiagnostic(plan.Diagnostics, "remove_ledger_only_skill", "native") {
		t.Fatalf("native skill removal is missing ledger-only warning: %+v", plan.Diagnostics)
	}
	if hasDiagnostic(plan.Diagnostics, "remove_ledger_only_skill", "imported") {
		t.Fatalf("imported skill received ledger-only warning: %+v", plan.Diagnostics)
	}
	if err := service.ApplyRemove(context.Background(), plan, false); err == nil {
		t.Fatal("expected confirmation error")
	}
	if err := service.ApplyRemove(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 0 {
		t.Fatalf("removed skills remain: %+v", statuses)
	}
}

func TestRemoveDivergedSkillWarnsAboutLocalChanges(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, service.LedgerPath, "alpha", "# Locally changed\n")

	plan, err := service.PlanRemove(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, DiagnosticRemoveDiverged, "alpha") {
		t.Fatalf("diverged skill removal is missing local-change warning: %+v", plan.Diagnostics)
	}
}

func TestRemoveRejectsStalePlan(t *testing.T) {
	service, _ := testService(t)
	writeSkill(t, service.LedgerPath, "alpha", "# Alpha\n")
	plan, err := service.PlanRemove(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(service.LedgerPath, "alpha", "SKILL.md"), "# Changed\n")
	if err := service.ApplyRemove(context.Background(), plan, true); err == nil {
		t.Fatal("expected stale-plan error")
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, "alpha", "SKILL.md")); err != nil {
		t.Fatalf("stale plan removed skill: %v", err)
	}
}

func TestRemoveAllowsInvalidPackage(t *testing.T) {
	service, _ := testService(t)
	if err := os.MkdirAll(filepath.Join(service.LedgerPath, "broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := service.PlanRemove(context.Background(), []string{"broken"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiagnostic(plan.Diagnostics, "remove_invalid_package", "broken") {
		t.Fatalf("expected invalid-package warning: %+v", plan.Diagnostics)
	}
	if !hasDiagnostic(plan.Diagnostics, "remove_ledger_only_skill", "broken") {
		t.Fatalf("expected ledger-only warning: %+v", plan.Diagnostics)
	}
	if err := service.ApplyRemove(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, "broken")); !os.IsNotExist(err) {
		t.Fatalf("invalid package survived removal: %v", err)
	}
}

func hasDiagnostic(diagnostics []domain.Diagnostic, code, skill string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code && diagnostic.Skill == skill {
			return true
		}
	}
	return false
}

func TestRemoveFailureRollsBackPackageAndManifest(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	plan, err := service.PlanRemove(context.Background(), []string{"alpha"})
	if err != nil {
		t.Fatal(err)
	}
	service.Failure = func(point string) error {
		if point == "after-manifest" {
			return errors.New("injected failure")
		}
		return nil
	}
	if err := service.ApplyRemove(context.Background(), plan, true); err == nil {
		t.Fatal("expected injected failure")
	}
	service.Failure = nil
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Name != "alpha" {
		t.Fatalf("rollback did not restore skill: %+v", statuses)
	}
}

func TestDifferentProvenanceGetsStableLedgerName(t *testing.T) {
	service, first := testService(t)
	second := t.TempDir()
	service.LocalSources = append(service.LocalSources, config.LocalSource{ID: "second", Path: second})
	writeSkill(t, first, "alpha", "# Alpha\n")
	writeSkill(t, second, "alpha", "# Other\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{first, second, second}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Candidates) != 2 || plan.Candidates[1].Skill.Name != "alpha-2" {
		t.Fatalf("candidates: %+v", plan.Candidates)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	again, err := service.PlanLocalImport(context.Background(), []string{second}, ImportOptions{})
	if err != nil || again.HasChanges() || again.Actions[0].Skill != "alpha-2" {
		t.Fatalf("reimport: %+v %v", again, err)
	}
	writeSkill(t, second, "alpha", "# Updated\n")
	update, err := service.PlanUpdates(context.Background(), []string{"alpha-2"}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), update, true); err != nil {
		t.Fatal(err)
	}
	copyPlan, err := service.PlanCopy(context.Background(), "alpha-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyCopy(context.Background(), copyPlan, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil || statuses[1].OriginalName != "alpha" || statuses[1].State != domain.StateNative {
		t.Fatalf("copy: %+v %v", statuses, err)
	}
}

func TestFailureAfterFirstManifestRollsBack(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Alpha\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	service.Failure = func(point string) error {
		if point == "after-manifest" {
			return errors.New("injected failure")
		}
		return nil
	}
	if err := service.ApplyImport(context.Background(), plan, true); err == nil {
		t.Fatal("expected injected failure")
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("package survived rollback: %v", err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 0 {
		t.Fatalf("rollback left statuses: %+v", statuses)
	}
}

func TestStartupRecoveryRollsBackManifestInstalledBeforePhaseRecord(t *testing.T) {
	service, _ := testService(t)
	destination := filepath.Join(service.LedgerPath, "alpha")
	writeFile(t, filepath.Join(destination, "SKILL.md"), "# Interrupted\n")
	hash, err := packagefs.Hash(destination)
	if err != nil {
		t.Fatal(err)
	}
	manifest := domain.NewManifest()
	manifest.Upsert(domain.Skill{Name: "alpha", Ownership: domain.OwnershipImported, BaselineHash: hash, Source: &domain.Source{Kind: domain.SourceLocal, SourceID: "gone", PackagePath: "alpha"}})
	if err := config.SaveManifest(service.LedgerPath, manifest); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(filepath.Dir(service.LedgerPath), ".skill-ledger-stage-crash")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	j := transactionJournal{
		StageDir: stage, ManifestPath: filepath.Join(service.LedgerPath, config.ManifestName),
		ManifestNext: filepath.Join(stage, "manifest.next"), ManifestBackup: filepath.Join(stage, "manifest.backup"),
		HadManifest: false, Phase: "package-1", Entries: []journalEntry{{Name: "alpha", Destination: destination, NewHash: hash, HadExisting: false}},
	}
	journalPath, err := service.journalPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJournal(journalPath, j); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 0 {
		t.Fatalf("recovery left statuses: %+v", statuses)
	}
	if _, err := os.Stat(filepath.Join(service.LedgerPath, config.ManifestName)); !os.IsNotExist(err) {
		t.Fatalf("new manifest survived rollback: %v", err)
	}
}

func testService(t *testing.T) (Service, string) {
	t.Helper()
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	if err := os.MkdirAll(ledgerPath, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source")
	return Service{
		LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state"),
		LocalSources: []config.LocalSource{{ID: "test-source", Path: source}},
	}, source
}

func writeSkill(t *testing.T, root, name, content string) {
	t.Helper()
	writeFile(t, filepath.Join(root, name, "SKILL.md"), content)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateImportReservesEntriesAndRestoresOriginalName(t *testing.T) {
	service, source := testService(t)
	ctx := context.Background()
	writeSkill(t, service.LedgerPath, "alpha", "# Native\n")
	writeFile(t, filepath.Join(service.LedgerPath, "alpha-2"), "reserved")
	if err := os.Symlink("missing", filepath.Join(service.LedgerPath, "alpha-3")); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, source, "alpha", "# Imported\n")
	plan, err := service.PlanLocalImport(ctx, []string{source}, ImportOptions{})
	if err != nil || len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Name != "alpha-4" {
		t.Fatalf("allocation: %+v %v", plan.Candidates, err)
	}
	if err := service.ApplyImport(ctx, plan, true); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, service.LedgerPath, "alpha-4", "# Edited\n")
	overwrite, err := service.PlanUpdates(ctx, []string{"alpha-4"}, ImportOptions{OverwriteDiverged: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(ctx, overwrite, true); err != nil {
		t.Fatal(err)
	}
	undo, err := service.PlanUndoOverwrite(ctx, "alpha-4")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyUndoOverwrite(ctx, undo, true); err != nil {
		t.Fatal(err)
	}
	manifest, err := config.LoadManifest(service.LedgerPath)
	if err != nil {
		t.Fatal(err)
	}
	skill, ok := manifest.Find("alpha-4")
	if !ok || skill.TargetName() != "alpha" {
		t.Fatalf("restored original name: %+v", skill)
	}
	data, err := os.ReadFile(filepath.Join(service.LedgerPath, "alpha-4", "SKILL.md"))
	if err != nil || string(data) != "# Edited\n" {
		t.Fatalf("restored content: %s %v", data, err)
	}
}

func TestDuplicateImportKeepsProposedSourceBinding(t *testing.T) {
	service, _ := testService(t)
	writeSkill(t, service.LedgerPath, "alpha", "# Native\n")
	source := t.TempDir()
	writeSkill(t, source, "alpha", "# Imported\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	if len(plan.LocalSources) != 1 || len(plan.Candidates) != 1 || plan.Candidates[0].Skill.Name != "alpha-2" || plan.Candidates[0].Skill.Source.SourceID != plan.LocalSources[0].ID {
		t.Fatalf("binding lost: %+v %+v", plan.LocalSources, plan.Candidates)
	}
}

func TestAllocatedImportRejectsConcurrentManifestClaim(t *testing.T) {
	service, source := testService(t)
	writeSkill(t, source, "alpha", "# Imported\n")
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	manifest := domain.NewManifest()
	manifest.Upsert(domain.Skill{Name: "alpha", Ownership: domain.OwnershipNative})
	if err := config.SaveManifest(service.LedgerPath, manifest); err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err == nil {
		t.Fatal("stale import replaced a concurrent manifest record")
	}
}
