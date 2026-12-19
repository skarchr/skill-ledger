package ledger

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
)

const (
	DiagnosticUpdateSkippedDiverged = "update_skipped_diverged"
	DiagnosticSourceCheckTimeout    = "source_check_timeout"
	DefaultUpstreamCheckTimeout     = 15 * time.Second
)

var ErrLocalSourceUnconfigured = errors.New("local source is not configured on this host")

func (s Service) PlanGitImport(ctx context.Context, request gitsource.Request, options ImportOptions) (ImportPlan, error) {
	if s.Git == nil {
		return ImportPlan{}, domain.NewError(domain.ErrorOperational, "plan Git import", "Git manager is not configured", nil)
	}
	result, err := s.Git.Resolve(ctx, request)
	if err != nil {
		return ImportPlan{}, domain.NewError(domain.ErrorOperational, "plan Git import", "resolve repository", err)
	}
	packages := make([]sourcePackage, 0, len(result.Packages))
	for _, pkg := range result.Packages {
		packages = append(packages, sourcePackage{Name: pkg.Name, Path: pkg.Path, Source: pkg.Source})
	}
	plan, err := s.planImportPackages(packages, options)
	if err != nil {
		result.Cleanup()
		return ImportPlan{}, err
	}
	plan.Cleanup = result.Cleanup
	return plan, nil
}

func (s Service) Check(ctx context.Context) ([]SkillStatus, error) {
	timeout := s.CheckTimeout
	if timeout <= 0 {
		timeout = DefaultUpstreamCheckTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	statuses, err := s.Status(checkCtx)
	if err != nil {
		return nil, err
	}
	for index := range statuses {
		status := &statuses[index]
		if status.Ownership != domain.OwnershipImported || status.Source == nil || status.State == domain.StateConflicted {
			continue
		}
		upstreamHash, _, cleanup, resolveErr := s.resolveSource(checkCtx, *status.Source)
		if cleanup != nil {
			defer cleanup()
		}
		facts := domain.Facts{
			Ownership: status.Ownership, LocalHash: status.LocalHash, BaselineHash: status.BaselineHash,
			UpstreamChecked: true, UpstreamUnconfigured: errors.Is(resolveErr, ErrLocalSourceUnconfigured),
			UpstreamAvailable: resolveErr == nil, UpstreamHash: upstreamHash,
		}
		status.State = facts.State()
		if resolveErr != nil {
			code, message := "source_unavailable", resolveErr.Error()
			if errors.Is(resolveErr, ErrLocalSourceUnconfigured) {
				code, message = "local_source_unconfigured", fmt.Sprintf("local source %q is not configured on this host", status.Source.SourceID)
			}
			if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
				code, message = DiagnosticSourceCheckTimeout, "upstream check timed out"
			}
			status.Diagnostics = append(status.Diagnostics, domain.Diagnostic{Code: code, Severity: domain.SeverityWarning, Skill: status.Name, Message: message})
		}
	}
	return statuses, nil
}

// CheckGroup checks one local source or one Git repository/ref group. The caller
// supplies statuses from Status so the local scan can be displayed immediately.
func (s Service) CheckGroup(ctx context.Context, statuses []SkillStatus) []SkillStatus {
	timeout := s.CheckTimeout
	if timeout <= 0 {
		timeout = DefaultUpstreamCheckTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if len(statuses) == 0 {
		return statuses
	}
	if statuses[0].Source == nil || statuses[0].Source.Kind != domain.SourceGit {
		for i := range statuses {
			source := statuses[i].Source
			if source == nil {
				continue
			}
			hash, _, cleanup, err := s.resolveSource(checkCtx, *source)
			if cleanup != nil {
				cleanup()
			}
			setCheckedState(&statuses[i], hash, err, checkCtx.Err())
		}
		return statuses
	}
	if s.Git == nil {
		for i := range statuses {
			setCheckedState(&statuses[i], "", fmt.Errorf("Git manager is not configured"), nil)
		}
		return statuses
	}
	requests := make([]gitsource.Request, len(statuses))
	for i, status := range statuses {
		source := status.Source
		ref, kind := source.Ref, source.RefKind
		if kind == domain.RefTag || kind == domain.RefCommit {
			ref, kind = source.Revision, domain.RefCommit
		}
		requests[i] = gitsource.Request{URL: source.URL, Ref: ref, RefKind: kind, Subpath: source.Subpath}
	}
	results, itemErrors, err := s.Git.ResolveMany(checkCtx, requests)
	if err != nil {
		for i := range statuses {
			setCheckedState(&statuses[i], "", err, checkCtx.Err())
		}
		return statuses
	}
	for i, result := range results {
		var hash string
		hashErr := itemErrors[i]
		if hashErr != nil {
			setCheckedState(&statuses[i], "", hashErr, checkCtx.Err())
			continue
		}
		if len(result.Packages) != 1 {
			hashErr = fmt.Errorf("source subpath resolved to %d packages, expected one", len(result.Packages))
		} else {
			hash, hashErr = packagefs.Hash(result.Packages[0].Path)
		}
		result.Cleanup()
		setCheckedState(&statuses[i], hash, hashErr, checkCtx.Err())
	}
	return statuses
}

func setCheckedState(status *SkillStatus, upstreamHash string, resolveErr, checkErr error) {
	status.State = (domain.Facts{
		Ownership: status.Ownership, LocalHash: status.LocalHash, BaselineHash: status.BaselineHash,
		UpstreamChecked: true, UpstreamUnconfigured: errors.Is(resolveErr, ErrLocalSourceUnconfigured),
		UpstreamAvailable: resolveErr == nil, UpstreamHash: upstreamHash,
	}).State()
	if resolveErr == nil {
		return
	}
	code, message := "source_unavailable", resolveErr.Error()
	if errors.Is(resolveErr, ErrLocalSourceUnconfigured) {
		code, message = "local_source_unconfigured", fmt.Sprintf("local source %q is not configured on this host", status.Source.SourceID)
	}
	if errors.Is(checkErr, context.DeadlineExceeded) {
		code, message = DiagnosticSourceCheckTimeout, "upstream check timed out"
	}
	status.Diagnostics = append(status.Diagnostics, domain.Diagnostic{Code: code, Severity: domain.SeverityWarning, Skill: status.Name, Message: message})
}

func (s Service) PlanUpdates(ctx context.Context, names []string, options ImportOptions) (ImportPlan, error) {
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return ImportPlan{}, err
	}
	selected := make(map[string]struct{}, len(names))
	for _, name := range names {
		selected[name] = struct{}{}
	}
	plan := ImportPlan{Plan: domain.Plan{Actions: []domain.Action{}, Diagnostics: []domain.Diagnostic{}}}
	var cleanups []func()
	plan.Cleanup = func() {
		for _, cleanup := range cleanups {
			cleanup()
		}
	}
	updateAll := len(names) == 0
	for _, skill := range manifest.Skills {
		if skill.Ownership != domain.OwnershipImported || skill.Source == nil {
			continue
		}
		if len(selected) > 0 {
			if _, ok := selected[skill.Name]; !ok {
				continue
			}
		}
		destination := filepath.Join(s.LedgerPath, skill.Name)
		currentHash, exists, hashErr := hashIfPackage(destination)
		if hashErr != nil || !exists {
			plan.Close()
			return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan update", fmt.Sprintf("ledger package %q is missing or invalid", skill.Name), hashErr)
		}
		if currentHash != skill.BaselineHash && !options.OverwriteDiverged {
			if updateAll {
				plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
					Code: DiagnosticUpdateSkippedDiverged, Severity: domain.SeverityWarning, Skill: skill.Name,
					Message: "diverged skill skipped; explicit overwrite is required",
				})
				continue
			}
			plan.Close()
			return ImportPlan{}, domain.NewError(domain.ErrorConflict, "plan update", fmt.Sprintf("skill %q is diverged; explicit overwrite is required", skill.Name), nil)
		}
		upstreamHash, resolved, materializedPath, cleanup, resolveErr := s.resolveSourcePackage(ctx, *skill.Source)
		if cleanup != nil {
			cleanups = append(cleanups, cleanup)
		}
		if resolveErr != nil {
			code, message := "source_unavailable", resolveErr.Error()
			if errors.Is(resolveErr, ErrLocalSourceUnconfigured) {
				code, message = "local_source_unconfigured", fmt.Sprintf("local source %q is not configured on this host", skill.Source.SourceID)
			}
			plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: code, Severity: domain.SeverityWarning, Skill: skill.Name, Message: message})
			continue
		}
		if currentHash != skill.BaselineHash {
			plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: "overwrite_diverged", Severity: domain.SeverityWarning, Skill: skill.Name, Message: "diverged ledger content will be replaced"})
		}
		if upstreamHash == skill.BaselineHash && currentHash == skill.BaselineHash {
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionNoop, Skill: skill.Name, Target: destination, Detail: "already current"})
			continue
		}
		updated := skill
		updated.BaselineHash = upstreamHash
		updated.Source = &resolved
		plan.Candidates = append(plan.Candidates, ImportCandidate{ExpectedRecord: &skill, Skill: updated, SourcePath: materializedPath, HadExisting: true, ExpectedExistingHash: currentHash})
		plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionUpdate, Skill: skill.Name, Target: destination, Detail: "replace from configured source"})
		if err := appendNoticeDiagnostics(&plan.Plan, skill.Name, materializedPath); err != nil {
			plan.Close()
			return ImportPlan{}, err
		}
	}
	if len(selected) > 0 {
		for name := range selected {
			if _, ok := manifest.Find(name); !ok {
				plan.Close()
				return ImportPlan{}, domain.NewError(domain.ErrorValidation, "plan update", fmt.Sprintf("unknown skill %q", name), nil)
			}
		}
	}
	sort.Slice(plan.Actions, func(i, j int) bool { return plan.Actions[i].Skill < plan.Actions[j].Skill })
	sort.Slice(plan.Candidates, func(i, j int) bool { return plan.Candidates[i].Skill.Name < plan.Candidates[j].Skill.Name })
	return plan, nil
}

// resolveSourcePackage returns a temporary package including ancestor notices,
// so its hash matches the ledger copy. The caller must run cleanup on success.
func (s Service) resolveSourcePackage(ctx context.Context, source domain.Source) (string, domain.Source, string, func(), error) {
	switch source.Kind {
	case domain.SourceLocal:
		path, ok := s.localSourcePath(source)
		if !ok {
			return "", source, "", nil, fmt.Errorf("%w: %s", ErrLocalSourceUnconfigured, source.SourceID)
		}
		root, _ := localSourceRoot(s.LocalSources, source.SourceID)
		materialized, cleanup, err := materializeLocalWithNotices(root, path)
		if err != nil {
			return "", source, "", nil, err
		}
		hash, err := packagefs.Hash(materialized)
		if err != nil {
			cleanup()
			return "", source, "", nil, err
		}
		return hash, source, materialized, cleanup, nil
	case domain.SourceGit:
		if s.Git == nil {
			return "", source, "", nil, fmt.Errorf("Git manager is not configured")
		}
		requestRef, requestKind := source.Ref, source.RefKind
		pinned := source.RefKind == domain.RefTag || source.RefKind == domain.RefCommit
		if pinned {
			// Tags can move upstream; updates must keep the revision imported originally.
			requestRef, requestKind = source.Revision, domain.RefCommit
		}
		result, err := s.Git.Resolve(ctx, gitsource.Request{URL: source.URL, Ref: requestRef, RefKind: requestKind, Subpath: source.Subpath})
		if err != nil {
			return "", source, "", nil, err
		}
		if len(result.Packages) != 1 {
			result.Cleanup()
			return "", source, "", nil, fmt.Errorf("source subpath resolved to %d packages, expected one", len(result.Packages))
		}
		pkg := result.Packages[0]
		hash, err := packagefs.Hash(pkg.Path)
		if err != nil {
			result.Cleanup()
			return "", source, "", nil, err
		}
		resolved := pkg.Source
		if pinned {
			resolved = source
		}
		return hash, resolved, pkg.Path, result.Cleanup, nil
	default:
		return "", source, "", nil, fmt.Errorf("unsupported source kind %q", source.Kind)
	}
}

func (s Service) resolveSource(ctx context.Context, source domain.Source) (string, domain.Source, func(), error) {
	hash, resolved, _, cleanup, err := s.resolveSourcePackage(ctx, source)
	return hash, resolved, cleanup, err
}
