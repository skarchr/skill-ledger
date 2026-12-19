package ledger

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
)

// CopyPlan describes converting an imported skill into a ledger-owned copy.
// Package contents stay in place. Unrenamed copies become implicitly native;
// renamed copies retain a native manifest record to preserve their target name.
type CopyPlan struct {
	domain.Plan
	Name             string        `json:"name"`
	ExpectedHash     string        `json:"-"`
	ExpectedBaseline string        `json:"-"`
	ExpectedSource   domain.Source `json:"-"`
}

func (s Service) PlanCopy(ctx context.Context, name string) (CopyPlan, error) {
	if err := ctx.Err(); err != nil {
		return CopyPlan{}, err
	}
	if err := domain.ValidateSkillName(name); err != nil {
		return CopyPlan{}, domain.NewError(domain.ErrorValidation, "plan copy", err.Error(), nil)
	}
	manifest, err := config.LoadManifest(s.LedgerPath)
	if err != nil {
		return CopyPlan{}, err
	}
	skill, ok := manifest.Find(name)
	if !ok || skill.Ownership != domain.OwnershipImported || skill.Source == nil {
		return CopyPlan{}, domain.NewError(domain.ErrorValidation, "plan copy", fmt.Sprintf("skill %q does not have an external source", name), nil)
	}
	hash, exists, hashErr := hashIfPackage(filepath.Join(s.LedgerPath, name))
	if hashErr != nil {
		return CopyPlan{}, domain.NewError(domain.ErrorConflict, "plan copy", fmt.Sprintf("skill %q is not a valid ledger package", name), hashErr)
	}
	if !exists {
		return CopyPlan{}, domain.NewError(domain.ErrorConflict, "plan copy", fmt.Sprintf("skill %q is missing from the ledger", name), nil)
	}
	return CopyPlan{
		Plan: domain.Plan{Actions: []domain.Action{{
			Kind: domain.ActionUpdate, Skill: name, Target: filepath.Join(s.LedgerPath, config.ManifestName),
			Detail: "remove external source and keep ledger-owned copy",
		}}},
		Name: name, ExpectedHash: hash, ExpectedBaseline: skill.BaselineHash, ExpectedSource: *skill.Source,
	}, nil
}

func (s Service) ApplyCopy(ctx context.Context, plan CopyPlan, confirmed bool) error {
	if plan.HasErrors() {
		return domain.NewError(domain.ErrorConflict, "apply copy", "plan contains blocking diagnostics", nil)
	}
	if !plan.HasChanges() {
		return nil
	}
	if !confirmed {
		return domain.NewError(domain.ErrorValidation, "apply copy", "confirmation is required", nil)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.withLock(func() error {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		manifest, err := config.LoadManifest(s.LedgerPath)
		if err != nil {
			return err
		}
		skill, ok := manifest.Find(plan.Name)
		if !ok || skill.Ownership != domain.OwnershipImported || skill.Source == nil ||
			skill.BaselineHash != plan.ExpectedBaseline || *skill.Source != plan.ExpectedSource {
			return domain.NewError(domain.ErrorConflict, "apply copy", fmt.Sprintf("copy plan is stale for skill %q", plan.Name), nil)
		}
		hash, exists, hashErr := hashIfPackage(filepath.Join(s.LedgerPath, plan.Name))
		if hashErr != nil || !exists || hash != plan.ExpectedHash {
			return domain.NewError(domain.ErrorConflict, "apply copy", fmt.Sprintf("copy plan is stale for skill %q", plan.Name), hashErr)
		}
		if skill.TargetName() != skill.Name {
			skill.Ownership = domain.OwnershipNative
			skill.Source = nil
			skill.BaselineHash = ""
			manifest.Upsert(skill)
		} else {
			manifest.Remove(plan.Name)
		}
		return config.SaveManifest(s.LedgerPath, manifest)
	})
}
