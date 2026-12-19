package publish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
)

const receiptVersion = 1

type Service struct {
	LedgerPath string
	StateDir   string
	Failure    func(point string) error
}

type Options struct {
	AdoptExact   bool
	RepairOnly   bool
	SkillTargets map[string][]string
	OnlySkills   []string
	ForgetSkills []string
}

type Adoption struct {
	TargetName string `json:"target_name"`
	Path       string `json:"path"`
}

type ownedLink struct {
	TargetName string `json:"target_name"`
	TargetDir  string `json:"target_dir"`
	Skill      string `json:"skill"`
	Path       string `json:"path"`
	Target     string `json:"target"`
}

type receipt struct {
	Version    int                 `json:"version"`
	Links      []ownedLink         `json:"links"`
	Selections map[string][]string `json:"selections,omitempty"`
}

type pathState struct {
	Exists bool
	Mode   os.FileMode
	Target string
}

type operation struct {
	Kind    string
	Link    ownedLink
	Before  pathState
	Desired string
}

type Plan struct {
	domain.Plan
	operations []operation
	next       receipt
}

func (s Service) Plan(ctx context.Context, targets []config.Target, options Options) (Plan, error) {
	ledgerService := ledger.Service{LedgerPath: s.LedgerPath, StateDir: s.StateDir}
	statuses, err := ledgerService.Status(ctx)
	if err != nil {
		return Plan{}, err
	}
	current, err := s.loadReceipt()
	if err != nil {
		return Plan{}, err
	}
	previouslyAdopted := make(map[string]bool, len(current.Selections)+len(current.Links))
	if options.RepairOnly {
		for skill := range current.Selections {
			previouslyAdopted[skill] = true
		}
		for _, link := range current.Links {
			previouslyAdopted[link.Skill] = true
		}
	}
	plan := Plan{Plan: domain.Plan{Actions: []domain.Action{}, Diagnostics: []domain.Diagnostic{}}, next: receipt{Version: receiptVersion, Selections: cloneSelections(current.Selections)}}
	owned := make(map[string]ownedLink, len(current.Links))
	for _, link := range current.Links {
		owned[filepath.Clean(link.Path)] = link
	}
	desired := make(map[string]ownedLink)
	scope := make(map[string]bool, len(options.OnlySkills))
	for _, name := range options.OnlySkills {
		scope[name] = true
	}
	forgotten := make(map[string]bool, len(options.ForgetSkills))
	for _, name := range options.ForgetSkills {
		if err := domain.ValidateSkillName(name); err != nil {
			return Plan{}, domain.NewError(domain.ErrorValidation, "plan sync", err.Error(), nil)
		}
		forgotten[name] = true
		scope[name] = true
	}
	if len(scope) > 0 {
		for _, link := range current.Links {
			if !scope[link.Skill] {
				desired[filepath.Clean(link.Path)] = link
			}
		}
	}
	ledgerAbs, err := filepath.Abs(s.LedgerPath)
	if err != nil {
		return Plan{}, err
	}
	sortedTargets := append([]config.Target(nil), targets...)
	sort.Slice(sortedTargets, func(i, j int) bool { return sortedTargets[i].Name < sortedTargets[j].Name })
	knownSkills := make(map[string]bool, len(statuses))
	for _, status := range statuses {
		knownSkills[status.Name] = true
	}
	for skill := range scope {
		if !knownSkills[skill] && !forgotten[skill] {
			return Plan{}, domain.NewError(domain.ErrorValidation, "plan sync", fmt.Sprintf("unknown skill %q", skill), nil)
		}
	}
	for skill := range forgotten {
		if _, explicit := plan.next.Selections[skill]; explicit {
			delete(plan.next.Selections, skill)
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionRemove, Skill: skill, Detail: "forget adoption choice"})
		}
	}
	enabledTargets := make(map[string]bool, len(sortedTargets))
	for _, target := range sortedTargets {
		if target.Enabled {
			enabledTargets[target.Name] = true
		}
	}
	for skill, selectedTargets := range options.SkillTargets {
		if !knownSkills[skill] {
			return Plan{}, domain.NewError(domain.ErrorValidation, "plan sync", fmt.Sprintf("unknown skill %q", skill), nil)
		}
		normalized := uniqueSorted(selectedTargets)
		for _, target := range normalized {
			if !enabledTargets[target] {
				return Plan{}, domain.NewError(domain.ErrorValidation, "plan sync", fmt.Sprintf("unknown or disabled target %q", target), nil)
			}
		}
		priorSelection, explicitSelection := plan.next.Selections[skill]
		if !explicitSelection || !equalStrings(priorSelection, normalized) {
			plan.next.Selections[skill] = normalized
			detail := "do not adopt on this machine"
			if len(normalized) > 0 {
				detail = "adopt to " + strings.Join(normalized, ", ")
			}
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionUpdate, Skill: skill, Detail: detail})
		}
	}
	for _, target := range sortedTargets {
		if !target.Enabled {
			continue
		}
		targetDir, err := filepath.Abs(target.Path)
		if err != nil {
			return Plan{}, err
		}
		for _, status := range statuses {
			if len(scope) > 0 && !scope[status.Name] {
				continue
			}
			if options.RepairOnly && !previouslyAdopted[status.Name] {
				continue
			}
			if forgotten[status.Name] {
				continue
			}
			if !targetSelected(plan.next.Selections, status.Name, target.Name) {
				continue
			}
			if status.State == domain.StateConflicted {
				plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: "invalid_ledger_skill", Severity: domain.SeverityError, Skill: status.Name, Message: "conflicted ledger skill cannot be synced"})
				continue
			}
			link := ownedLink{TargetName: target.Name, TargetDir: targetDir, Skill: status.Name, Path: filepath.Join(targetDir, status.OriginalName), Target: filepath.Join(ledgerAbs, status.Name)}
			path := filepath.Clean(link.Path)
			if prior, exists := desired[path]; exists && prior.Skill != link.Skill {
				plan.Diagnostics = append(plan.Diagnostics, collision(link.Skill, path, fmt.Sprintf("skills %q and %q claim the same target name", prior.Skill, link.Skill)))
				continue
			}
			desired[path] = link
		}
	}
	paths := make([]string, 0, len(desired))
	for path := range desired {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		link := desired[path]
		if len(scope) > 0 && !scope[link.Skill] {
			continue
		}
		before, err := inspect(path)
		if err != nil {
			return Plan{}, err
		}
		prior, wasOwned := owned[path]
		switch {
		case !before.Exists:
			plan.operations = append(plan.operations, operation{Kind: "create", Link: link, Before: before, Desired: link.Target})
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionCreate, Skill: link.Skill, Target: path, Detail: "create managed link"})
		case before.Mode&os.ModeSymlink != 0 && sameLinkTarget(path, before.Target, link.Target):
			if wasOwned {
				plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionNoop, Skill: link.Skill, Target: path, Detail: "managed link is current"})
			} else if options.AdoptExact {
				plan.operations = append(plan.operations, operation{Kind: "adopt", Link: link, Before: before, Desired: link.Target})
				plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionUpdate, Skill: link.Skill, Target: path, Detail: "adopt exact existing link"})
			} else {
				plan.Diagnostics = append(plan.Diagnostics, collision(link.Skill, path, "matching symlink is unmanaged; explicit adoption is required"))
			}
		case before.Mode&os.ModeSymlink != 0 && wasOwned && sameLinkTarget(path, before.Target, prior.Target):
			plan.operations = append(plan.operations, operation{Kind: "update", Link: link, Before: before, Desired: link.Target})
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionUpdate, Skill: link.Skill, Target: path, Detail: "retarget managed link"})
		default:
			plan.Diagnostics = append(plan.Diagnostics, collision(link.Skill, path, "unmanaged destination entry blocks sync"))
		}
	}
	for _, prior := range current.Links {
		path := filepath.Clean(prior.Path)
		if _, ok := desired[path]; ok {
			plan.next.Links = append(plan.next.Links, desired[path])
			continue
		}
		before, err := inspect(path)
		if err != nil {
			return Plan{}, err
		}
		if !before.Exists {
			plan.operations = append(plan.operations, operation{Kind: "forget", Link: prior, Before: before})
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionRemove, Skill: prior.Skill, Target: path, Detail: "forget missing managed link"})
		} else if before.Mode&os.ModeSymlink != 0 && sameLinkTarget(path, before.Target, prior.Target) {
			plan.operations = append(plan.operations, operation{Kind: "remove", Link: prior, Before: before})
			plan.Actions = append(plan.Actions, domain.Action{Kind: domain.ActionRemove, Skill: prior.Skill, Target: path, Detail: "remove obsolete managed link"})
		} else {
			plan.Diagnostics = append(plan.Diagnostics, collision(prior.Skill, path, "owned link was replaced; refusing to remove it"))
		}
	}
	// Build the proposed receipt here; Apply persists it only after all link
	// operations succeed, so a failed sync does not claim ownership.
	for _, path := range paths {
		if _, ok := owned[path]; !ok {
			plan.next.Links = append(plan.next.Links, desired[path])
		}
	}
	sort.Slice(plan.next.Links, func(i, j int) bool { return plan.next.Links[i].Path < plan.next.Links[j].Path })
	sort.SliceStable(plan.Actions, func(i, j int) bool {
		if plan.Actions[i].Target == plan.Actions[j].Target {
			return plan.Actions[i].Kind < plan.Actions[j].Kind
		}
		return plan.Actions[i].Target < plan.Actions[j].Target
	})
	sort.Slice(plan.Diagnostics, func(i, j int) bool {
		if plan.Diagnostics[i].Skill == plan.Diagnostics[j].Skill {
			return plan.Diagnostics[i].Message < plan.Diagnostics[j].Message
		}
		return plan.Diagnostics[i].Skill < plan.Diagnostics[j].Skill
	})
	return plan, nil
}

func (s Service) Adoptions() (map[string][]Adoption, error) {
	current, err := s.loadReceipt()
	if err != nil {
		return nil, err
	}
	result := make(map[string][]Adoption)
	for _, link := range current.Links {
		state, err := inspect(link.Path)
		if err != nil {
			return nil, err
		}
		if !state.Exists || state.Mode&os.ModeSymlink == 0 || !sameLinkTarget(link.Path, state.Target, link.Target) {
			continue
		}
		result[link.Skill] = append(result[link.Skill], Adoption{TargetName: link.TargetName, Path: link.Path})
	}
	sortAdoptions(result)
	return result, nil
}

// MissingAdoptions returns previously owned links that are still configured
// for adoption but have been removed from the filesystem.
func (s Service) MissingAdoptions(targets []config.Target) (map[string][]Adoption, error) {
	current, err := s.loadReceipt()
	if err != nil {
		return nil, err
	}
	enabledTargets := make(map[string]string, len(targets))
	for _, target := range targets {
		if !target.Enabled {
			continue
		}
		targetDir, err := filepath.Abs(target.Path)
		if err != nil {
			return nil, err
		}
		enabledTargets[target.Name] = targetDir
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]Adoption)
	for _, link := range current.Links {
		targetDir, enabled := enabledTargets[link.TargetName]
		if !enabled || !targetSelected(current.Selections, link.Skill, link.TargetName) {
			continue
		}
		originalName := link.Skill
		if skill, tracked := manifest.Find(link.Skill); tracked {
			originalName = skill.TargetName()
		}
		expectedPath := filepath.Join(targetDir, originalName)
		if filepath.Clean(link.Path) != expectedPath {
			continue
		}
		state, err := inspect(link.Path)
		if err != nil {
			return nil, err
		}
		if state.Exists {
			continue
		}
		result[link.Skill] = append(result[link.Skill], Adoption{TargetName: link.TargetName, Path: link.Path})
	}
	sortAdoptions(result)
	return result, nil
}

func sortAdoptions(adoptions map[string][]Adoption) {
	for skill := range adoptions {
		sort.Slice(adoptions[skill], func(i, j int) bool {
			if adoptions[skill][i].TargetName == adoptions[skill][j].TargetName {
				return adoptions[skill][i].Path < adoptions[skill][j].Path
			}
			return adoptions[skill][i].TargetName < adoptions[skill][j].TargetName
		})
	}
}

// Selections returns a copy of the machine-local per-skill target choices.
// A present skill with an empty target list is an explicit choice to adopt it
// nowhere; a missing skill uses the default of all enabled targets.
func (s Service) Selections() (map[string][]string, error) {
	current, err := s.loadReceipt()
	if err != nil {
		return nil, err
	}
	return cloneSelections(current.Selections), nil
}

func cloneSelections(source map[string][]string) map[string][]string {
	result := make(map[string][]string, len(source))
	for skill, targets := range source {
		result[skill] = append([]string(nil), targets...)
	}
	return result
}

func targetSelected(selections map[string][]string, skill, target string) bool {
	targets, explicit := selections[skill]
	if !explicit {
		return true
	}
	for _, selected := range targets {
		if selected == target {
			return true
		}
	}
	return false
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func (s Service) Apply(ctx context.Context, plan Plan, confirmed bool) error {
	if plan.HasErrors() {
		return domain.NewError(domain.ErrorConflict, "apply sync", "plan contains blocking diagnostics", nil)
	}
	if !plan.HasChanges() {
		return nil
	}
	if !confirmed {
		return domain.NewError(domain.ErrorValidation, "apply sync", "confirmation is required", nil)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	applied := make([]operation, 0, len(plan.operations))
	rollback := func() error {
		var result error
		for index := len(applied) - 1; index >= 0; index-- {
			op := applied[index]
			switch op.Kind {
			case "create":
				result = errors.Join(result, os.Remove(op.Link.Path))
			case "update":
				result = errors.Join(result, os.Remove(op.Link.Path))
				result = errors.Join(result, os.Symlink(op.Before.Target, op.Link.Path))
			case "remove":
				result = errors.Join(result, os.Symlink(op.Before.Target, op.Link.Path))
			}
		}
		return result
	}
	for _, op := range plan.operations {
		if err := ctx.Err(); err != nil {
			_ = rollback()
			return err
		}
		current, err := inspect(op.Link.Path)
		if err != nil || current != op.Before {
			_ = rollback()
			return domain.NewError(domain.ErrorConflict, "apply sync", fmt.Sprintf("plan is stale for %s", op.Link.Path), err)
		}
		switch op.Kind {
		case "create":
			if err := os.MkdirAll(filepath.Dir(op.Link.Path), 0o755); err != nil {
				_ = rollback()
				return err
			}
			err = os.Symlink(op.Desired, op.Link.Path)
		case "update":
			err = os.Remove(op.Link.Path)
			if err == nil {
				err = os.Symlink(op.Desired, op.Link.Path)
				if err != nil {
					err = errors.Join(err, os.Symlink(op.Before.Target, op.Link.Path))
				}
			}
		case "remove":
			err = os.Remove(op.Link.Path)
		case "adopt", "forget":
			// These change ownership in the receipt without modifying the existing path.
		default:
			err = fmt.Errorf("unknown sync operation %q", op.Kind)
		}
		if err != nil {
			_ = rollback()
			return err
		}
		applied = append(applied, op)
		if s.Failure != nil {
			if err := s.Failure("after-link"); err != nil {
				return errors.Join(err, rollback())
			}
		}
	}
	if err := s.saveReceipt(plan.next); err != nil {
		return errors.Join(err, rollback())
	}
	return nil
}

func collision(skill, path, message string) domain.Diagnostic {
	return domain.Diagnostic{Code: "target_collision", Severity: domain.SeverityError, Skill: skill, Message: fmt.Sprintf("%s: %s", path, message)}
}

func inspect(path string) (pathState, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return pathState{}, nil
		}
		return pathState{}, err
	}
	state := pathState{Exists: true, Mode: info.Mode()}
	if info.Mode()&os.ModeSymlink != 0 {
		state.Target, err = os.Readlink(path)
	}
	return state, err
}

func sameLinkTarget(linkPath, actual, expected string) bool {
	if !filepath.IsAbs(actual) {
		actual = filepath.Join(filepath.Dir(linkPath), actual)
	}
	actualAbs, errA := filepath.Abs(actual)
	expectedAbs, errE := filepath.Abs(expected)
	return errA == nil && errE == nil && filepath.Clean(actualAbs) == filepath.Clean(expectedAbs)
}

func (s Service) receiptPath() (string, error) {
	abs, err := filepath.Abs(s.LedgerPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return filepath.Join(s.StateDir, "ownership", hex.EncodeToString(sum[:])+".json"), nil
}

func (s Service) loadReceipt() (receipt, error) {
	path, err := s.receiptPath()
	if err != nil {
		return receipt{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return receipt{Version: receiptVersion}, nil
		}
		return receipt{}, err
	}
	var result receipt
	if err := json.Unmarshal(data, &result); err != nil {
		return receipt{}, fmt.Errorf("decode ownership receipt: %w", err)
	}
	if result.Version != receiptVersion {
		return receipt{}, fmt.Errorf("unsupported ownership receipt version %d", result.Version)
	}
	return result, nil
}

func (s Service) saveReceipt(value receipt) error {
	path, err := s.receiptPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return nil
}
