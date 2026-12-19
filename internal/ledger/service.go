package ledger

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
	localsource "github.com/skarchr/skill-ledger/internal/source/local"
)

type Service struct {
	LedgerPath   string
	StateDir     string
	LocalSources []config.LocalSource
	Git          *gitsource.Manager
	CheckTimeout time.Duration
	Now          func() time.Time
	Failure      func(point string) error
}

type ImportOptions struct {
	OverwriteDiverged    bool
	ProposedLocalSources []config.LocalSource
}

const DiagnosticImportSkippedConflict = "import_skipped_conflict"

type ImportCandidate struct {
	ExpectedRecord       *domain.Skill `json:"-"`
	Skill                domain.Skill  `json:"skill"`
	SourcePath           string        `json:"-"`
	ContentHash          string        `json:"-"`
	HadExisting          bool          `json:"-"`
	ExpectedExistingHash string        `json:"-"`
}

type ImportPlan struct {
	domain.Plan
	Candidates     []ImportCandidate    `json:"-"`
	LocalSources   []config.LocalSource `json:"-"`
	Cleanup        func()               `json:"-"`
	undoBackupName string
}

func (p *ImportPlan) Close() {
	if p.Cleanup != nil {
		p.Cleanup()
		p.Cleanup = nil
	}
}

type SkillStatus struct {
	OriginalName       string              `json:"original_name"`
	Name               string              `json:"name"`
	Description        string              `json:"-"`
	State              domain.State        `json:"state"`
	Ownership          domain.Ownership    `json:"ownership"`
	LocalHash          string              `json:"local_hash,omitempty"`
	BaselineHash       string              `json:"baseline_hash,omitempty"`
	Source             *domain.Source      `json:"source,omitempty"`
	Diagnostics        []domain.Diagnostic `json:"diagnostics,omitempty"`
	Backup             *OverwriteBackup    `json:"-"`
	ResolvedSourcePath string              `json:"-"`
}

func (s Service) PlanLocalImport(ctx context.Context, inputs []string, options ImportOptions) (ImportPlan, error) {
	if err := ctx.Err(); err != nil {
		return ImportPlan{}, err
	}
	if len(inputs) == 0 {
		return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "at least one source path is required", nil)
	}
	var packages []sourcePackage
	var localCleanups []func()
	handedOff := false
	cleanupLocal := func() {
		for _, cleanup := range localCleanups {
			cleanup()
		}
	}
	defer func() {
		if !handedOff {
			cleanupLocal()
		}
	}()
	availableSources := append([]config.LocalSource(nil), s.LocalSources...)
	var proposedSources []config.LocalSource
	for _, proposed := range options.ProposedLocalSources {
		alreadyConfigured := false
		for _, configured := range availableSources {
			if configured.ID == proposed.ID && filepath.Clean(configured.Path) == filepath.Clean(proposed.Path) {
				alreadyConfigured = true
				break
			}
		}
		if alreadyConfigured {
			continue
		}
		availableSources = append(availableSources, proposed)
		proposedSources = append(proposedSources, proposed)
	}
	if len(options.ProposedLocalSources) > 0 {
		candidateHost := config.Host{LedgerPath: s.LedgerPath, LocalSources: availableSources}
		if err := candidateHost.Validate(); err != nil {
			return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "validate local source binding", err)
		}
	}
	for _, input := range inputs {
		discovered, discoverErr := localsource.Discover(input)
		if discoverErr != nil {
			return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "discover local skills", discoverErr)
		}
		unconfigured := false
		for _, pkg := range discovered {
			if _, sourceErr := localSourceForPath(availableSources, pkg.Path); sourceErr != nil {
				unconfigured = true
				break
			}
		}
		if unconfigured {
			proposed, proposeErr := proposeLocalSources(discovered, availableSources)
			if proposeErr != nil {
				return ImportPlan{}, domain.NewError(domain.ErrorOperational, "plan import", "generate local source ID", proposeErr)
			}
			availableSources = append(availableSources, proposed...)
			proposedSources = append(proposedSources, proposed...)
		}
		for _, pkg := range discovered {
			source, sourceErr := localSourceForPath(availableSources, pkg.Path)
			if sourceErr != nil {
				return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "resolve local source", sourceErr)
			}
			root, ok := localSourceRoot(availableSources, source.SourceID)
			if !ok {
				return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "local source root is unavailable", nil)
			}
			materialized, cleanup, materializeErr := materializeLocalWithNotices(root, pkg.Path)
			if materializeErr != nil {
				return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "prepare local skill", materializeErr)
			}
			localCleanups = append(localCleanups, cleanup)
			packages = append(packages, sourcePackage{Name: pkg.Name, Path: materialized, Source: source})
		}
	}
	plan, err := s.planImportPackages(packages, options)
	if err != nil {
		return ImportPlan{}, err
	}
	plan.Cleanup = cleanupLocal
	usedSourceIDs := make(map[string]bool)
	for _, candidate := range plan.Candidates {
		if candidate.Skill.Source != nil {
			usedSourceIDs[candidate.Skill.Source.SourceID] = true
		}
	}
	for _, source := range proposedSources {
		if usedSourceIDs[source.ID] {
			plan.LocalSources = append(plan.LocalSources, source)
		}
	}
	handedOff = true
	return plan, nil
}

type sourcePackage struct {
	Name   string
	Path   string
	Source domain.Source
}

func (s Service) planImportPackages(packages []sourcePackage, options ImportOptions) (ImportPlan, error) {
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "load manifest", err)
	}
	plan := ImportPlan{Plan: domain.Plan{Actions: []domain.Action{}, Diagnostics: []domain.Diagnostic{}}}
	batchImport := len(packages) > 1
	skipConflict := func(skill, message string) bool {
		if !batchImport {
			return false
		}
		plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
			Code: DiagnosticImportSkippedConflict, Severity: domain.SeverityWarning, Skill: skill, Message: message,
		})
		return true
	}
	reserved := make(map[string]bool)
	for _, skill := range manifest.Skills {
		reserved[skill.Name] = true
	}
	entries, readErr := os.ReadDir(s.LedgerPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return ImportPlan{}, readErr
	}
	for _, entry := range entries {
		reserved[entry.Name()] = true
	}
	var seen []domain.Source
	for _, pkg := range packages {
		duplicate := false
		for _, source := range seen {
			if sameSource(source, pkg.Source) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		seen = append(seen, pkg.Source)
		originalName := pkg.Name
		existing := domain.Skill{}
		inManifest := false
		for _, skill := range manifest.Skills {
			if skill.Ownership == domain.OwnershipImported && skill.Source != nil && sameSource(*skill.Source, pkg.Source) {
				existing, inManifest = skill, true
				break
			}
		}
		if inManifest {
			pkg.Name = existing.Name
		} else {
			for suffix := 2; reserved[pkg.Name]; suffix++ {
				pkg.Name = fmt.Sprintf("%s-%d", originalName, suffix)
			}
			reserved[pkg.Name] = true
		}
		hash, hashErr := packagefs.Hash(pkg.Path)
		if hashErr != nil {
			return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan import", "hash package", hashErr)
		}
		record := domain.Skill{Name: pkg.Name, OriginalName: originalName, Ownership: domain.OwnershipImported, BaselineHash: hash, Source: &pkg.Source}
		if inManifest {
			record.OriginalName = existing.TargetName()
		}
		candidate := ImportCandidate{Skill: record, SourcePath: pkg.Path}
		destination := filepath.Join(s.LedgerPath, pkg.Name)
		currentHash, destinationExists, currentErr := hashIfPackage(destination)
		if currentErr != nil {
			if skipConflict(pkg.Name, "existing ledger package is invalid: "+currentErr.Error()) {
				continue
			}
			return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan import", fmt.Sprintf("existing destination %q is not a valid skill", destination), currentErr)
		}
		if !inManifest && destinationExists {
			if skipConflict(pkg.Name, "already exists as an unmanaged or native ledger package") {
				continue
			}
			return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan import", fmt.Sprintf("skill %q collides with an unmanaged or native ledger package", pkg.Name), nil)
		}
		if inManifest {
			if existing.Ownership != domain.OwnershipImported || existing.Source == nil || !sameSource(*existing.Source, pkg.Source) {
				if skipConflict(pkg.Name, "already exists with different provenance") {
					continue
				}
				return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan import", fmt.Sprintf("skill %q already exists with different provenance", pkg.Name), nil)
			}
			if !destinationExists {
				if skipConflict(pkg.Name, "is tracked but missing from the ledger") {
					continue
				}
				return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan import", fmt.Sprintf("manifest skill %q is missing from the ledger", pkg.Name), nil)
			}
			candidate.ExpectedRecord = &existing
			candidate.HadExisting = true
			candidate.ExpectedExistingHash = currentHash
			if currentHash != existing.BaselineHash && !options.OverwriteDiverged {
				if skipConflict(pkg.Name, "is diverged; explicit overwrite is required") {
					continue
				}
				return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan import", fmt.Sprintf("skill %q is diverged; explicit overwrite is required", pkg.Name), nil)
			}
			if currentHash != existing.BaselineHash {
				plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: "overwrite_diverged", Severity: domain.SeverityWarning, Skill: pkg.Name, Message: "diverged ledger content will be replaced"})
			}
			if currentHash == hash && existing.BaselineHash == hash {
				plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionNoop, Skill: pkg.Name, Target: destination, Detail: "already current"})
				continue
			}
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionUpdate, Skill: pkg.Name, Target: destination, Detail: "replace from local source"})
		} else {
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionCreate, Skill: pkg.Name, Target: destination, Detail: fmt.Sprintf("import package %s", originalName)})
		}
		plan.Candidates = append(plan.Candidates, candidate)
		if err := appendNoticeDiagnostics(&plan.Plan, pkg.Name, pkg.Path); err != nil {
			return ImportPlan{}, err
		}
	}
	sort.Slice(plan.Actions, func(i, j int) bool { return plan.Actions[i].Skill < plan.Actions[j].Skill })
	sort.Slice(plan.Candidates, func(i, j int) bool { return plan.Candidates[i].Skill.Name < plan.Candidates[j].Skill.Name })
	return plan, nil
}

func (s Service) ApplyImport(ctx context.Context, plan ImportPlan, confirmed bool) error {
	if len(plan.LocalSources) > 0 {
		if !confirmed {
			return domain.NewError(domain.ErrorValidation, "apply import", "confirmation is required", nil)
		}
		plan.Close()
		return domain.NewError(domain.ErrorValidation, "apply import", "proposed local source bindings must be saved before applying the import", nil)
	}
	if !plan.HasChanges() {
		plan.Close()
		return nil
	}
	if !confirmed {
		return domain.NewError(domain.ErrorValidation, "apply import", "confirmation is required", nil)
	}
	defer plan.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.withLock(func() error {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		return s.applyImportLocked(plan)
	})
}

func (s Service) Status(ctx context.Context) ([]SkillStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var statuses []SkillStatus
	err := s.withLock(func() error {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		if err := s.cleanupOverwriteBackupsLocked(); err != nil {
			return err
		}
		backups, err := s.loadOverwriteBackupsLocked()
		if err != nil {
			return err
		}
		manifest, err := config.LoadManifest(s.LedgerPath)
		if err != nil {
			return err
		}
		tracked := make(map[string]struct{}, len(manifest.Skills))
		for _, skill := range manifest.Skills {
			tracked[skill.Name] = struct{}{}
			status := SkillStatus{Name: skill.Name, OriginalName: skill.TargetName(), Ownership: skill.Ownership, BaselineHash: skill.BaselineHash, Source: skill.Source, Backup: backups[skill.Name]}
			if skill.Source != nil && skill.Source.Kind == domain.SourceLocal {
				if sourcePath, ok := s.localSourcePath(*skill.Source); ok {
					status.ResolvedSourcePath = sourcePath
				}
			}
			hash, description, exists, hashErr := inspectPackage(filepath.Join(s.LedgerPath, skill.Name))
			status.Description = description
			if hashErr != nil || !exists {
				status.State = domain.StateConflicted
				message := "ledger package is missing"
				if hashErr != nil {
					message = hashErr.Error()
				}
				status.Diagnostics = append(status.Diagnostics, domain.Diagnostic{Code: "invalid_ledger_package", Severity: domain.SeverityError, Skill: skill.Name, Message: message})
			} else {
				status.LocalHash = hash
				status.State = (domain.Facts{Ownership: skill.Ownership, LocalHash: hash, BaselineHash: skill.BaselineHash}).State()
			}
			statuses = append(statuses, status)
		}
		entries, err := os.ReadDir(s.LedgerPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() || entry.Name()[0] == '.' {
				continue
			}
			if _, ok := tracked[entry.Name()]; ok {
				continue
			}
			hash, description, hashErr := packagefs.Inspect(filepath.Join(s.LedgerPath, entry.Name()))
			status := SkillStatus{Name: entry.Name(), OriginalName: entry.Name(), Description: description, Ownership: domain.OwnershipNative, LocalHash: hash, State: domain.StateNative}
			if hashErr != nil {
				status.State = domain.StateConflicted
				status.Diagnostics = append(status.Diagnostics, domain.Diagnostic{Code: "invalid_native_package", Severity: domain.SeverityError, Skill: entry.Name(), Message: hashErr.Error()})
			}
			statuses = append(statuses, status)
		}
		sort.Slice(statuses, func(i, j int) bool { return statuses[i].Name < statuses[j].Name })
		return nil
	})
	return statuses, err
}

func (s Service) ledgerKey() (string, error) {
	abs, err := filepath.Abs(s.LedgerPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:]), nil
}

func (s Service) fail(point string) error {
	if s.Failure == nil {
		return nil
	}
	return s.Failure(point)
}

func hashIfPackage(path string) (hash string, exists bool, err error) {
	hash, _, exists, err = inspectPackage(path)
	return hash, exists, err
}

func inspectPackage(path string) (hash, description string, exists bool, err error) {
	_, statErr := os.Lstat(path)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, statErr
	}
	hash, description, err = packagefs.Inspect(path)
	return hash, description, true, err
}

func sameSource(a, b domain.Source) bool {
	return a.Kind == b.Kind && a.SourceID == b.SourceID && a.PackagePath == b.PackagePath && a.URL == b.URL && a.Ref == b.Ref && a.RefKind == b.RefKind && a.Subpath == b.Subpath
}

func (s Service) localSourceForPath(packagePath string) (domain.Source, error) {
	return localSourceForPath(s.LocalSources, packagePath)
}

func localSourceForPath(sources []config.LocalSource, packagePath string) (domain.Source, error) {
	packagePath = filepath.Clean(packagePath)
	for _, configured := range sources {
		root := filepath.Clean(configured.Path)
		rel, err := filepath.Rel(root, packagePath)
		if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if rel == "" {
			rel = "."
		}
		return domain.Source{Kind: domain.SourceLocal, SourceID: configured.ID, PackagePath: filepath.ToSlash(rel)}, nil
	}
	return domain.Source{}, fmt.Errorf("%q is not inside a configured local source; add a [[local_sources]] entry to the host config", packagePath)
}

func proposeLocalSources(packages []localsource.Package, existing []config.LocalSource) ([]config.LocalSource, error) {
	root := filepath.Dir(packages[0].Path)
	if repositoryRoot, ok := enclosingGitRoot(packages[0].Path); ok && !sourcePathOverlaps(repositoryRoot, existing) {
		root = repositoryRoot
	}
	if !sourcePathOverlaps(root, existing) {
		source, err := newLocalSource(root, existing)
		if err != nil {
			return nil, err
		}
		return []config.LocalSource{source}, nil
	}
	// A broader inferred root cannot overlap another binding. Each unbound
	// package can still be bound directly, using "." as its package path.
	proposed := make([]config.LocalSource, 0, len(packages))
	available := append([]config.LocalSource(nil), existing...)
	for _, pkg := range packages {
		if _, err := localSourceForPath(available, pkg.Path); err == nil {
			continue
		}
		source, err := newLocalSource(pkg.Path, available)
		if err != nil {
			return nil, err
		}
		proposed = append(proposed, source)
		available = append(available, source)
	}
	return proposed, nil
}

// enclosingGitRoot finds the nearest Git worktree root without requiring Git
// to be installed for local imports. A worktree may use a .git file instead of
// a directory.
// See https://git-scm.com/docs/gitrepository-layout for the gitfile format.
func enclosingGitRoot(packagePath string) (string, bool) {
	for dir := filepath.Clean(packagePath); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(filepath.Join(dir, ".git"))
		if err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			return dir, true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", false
		}
	}
}

func newLocalSource(root string, existing []config.LocalSource) (config.LocalSource, error) {
	used := make(map[string]bool, len(existing))
	for _, source := range existing {
		used[source.ID] = true
	}
	for {
		id, err := newUUID()
		if err != nil {
			return config.LocalSource{}, err
		}
		if !used[id] {
			return config.LocalSource{ID: id, Path: filepath.Clean(root)}, nil
		}
	}
}

func sourcePathOverlaps(path string, sources []config.LocalSource) bool {
	for _, source := range sources {
		if pathContains(path, source.Path) || pathContains(source.Path, path) {
			return true
		}
	}
	return false
}

func pathContains(root, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func newUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	// Reserve the UUIDv4 version and variant bits in the random bytes:
	// https://www.rfc-editor.org/rfc/rfc9562.html#section-5.4
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func (s Service) localSourcePath(source domain.Source) (string, bool) {
	for _, configured := range s.LocalSources {
		if configured.ID == source.SourceID {
			return filepath.Join(configured.Path, filepath.FromSlash(source.PackagePath)), true
		}
	}
	return "", false
}
