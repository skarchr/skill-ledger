package removal

import (
	"context"
	"errors"
	"fmt"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
)

// Service coordinates removal from the portable ledger with cleanup of the
// machine-local links and adoption choices owned by the sync service.
type Service struct {
	Ledger    ledger.Service
	Publisher publish.Service
	Targets   []config.Target
}

type Plan struct {
	domain.Plan
	ledgerPlan      ledger.RemovePlan
	syncPlan        publish.Plan
	names           []string
	priorSelections map[string][]string
}

func (s Service) Plan(ctx context.Context, names []string) (Plan, error) {
	ledgerPlan, err := s.Ledger.PlanRemove(ctx, names)
	if err != nil {
		return Plan{}, err
	}
	selections, err := s.Publisher.Selections()
	if err != nil {
		return Plan{}, err
	}
	priorSelections := make(map[string][]string)
	for _, removal := range ledgerPlan.Removals {
		if targets, explicit := selections[removal.Name]; explicit {
			priorSelections[removal.Name] = append([]string(nil), targets...)
		}
	}
	skillNames := make([]string, 0, len(ledgerPlan.Removals))
	for _, removal := range ledgerPlan.Removals {
		skillNames = append(skillNames, removal.Name)
	}
	syncPlan, err := s.Publisher.Plan(ctx, s.Targets, publish.Options{ForgetSkills: skillNames})
	if err != nil {
		return Plan{}, err
	}
	combined := domain.Plan{
		Actions:     append(append([]domain.Action(nil), syncPlan.Actions...), ledgerPlan.Actions...),
		Diagnostics: append(append([]domain.Diagnostic(nil), syncPlan.Diagnostics...), ledgerPlan.Diagnostics...),
	}
	return Plan{
		Plan: combined, ledgerPlan: ledgerPlan, syncPlan: syncPlan,
		names: skillNames, priorSelections: priorSelections,
	}, nil
}

func (s Service) Apply(ctx context.Context, plan Plan, confirmed bool) error {
	if plan.HasErrors() {
		return domain.NewError(domain.ErrorConflict, "apply removal", "plan contains blocking diagnostics", nil)
	}
	if !confirmed {
		return domain.NewError(domain.ErrorValidation, "apply removal", "confirmation is required", nil)
	}
	if err := s.Publisher.Apply(ctx, plan.syncPlan, true); err != nil {
		return fmt.Errorf("remove managed links: %w", err)
	}
	if err := s.Ledger.ApplyRemove(ctx, plan.ledgerPlan, true); err != nil {
		restoreErr := s.restore(ctx, plan)
		if restoreErr != nil {
			return errors.Join(err, fmt.Errorf("restore adoption after failed ledger removal: %w", restoreErr))
		}
		return err
	}
	return nil
}

func (s Service) restore(ctx context.Context, plan Plan) error {
	options := publish.Options{AdoptExact: true, OnlySkills: append([]string(nil), plan.names...)}
	if len(plan.priorSelections) > 0 {
		options.SkillTargets = make(map[string][]string, len(plan.priorSelections))
		for skill, targets := range plan.priorSelections {
			options.SkillTargets[skill] = append([]string(nil), targets...)
		}
	}
	restorePlan, err := s.Publisher.Plan(ctx, s.Targets, options)
	if err != nil {
		return err
	}
	return s.Publisher.Apply(ctx, restorePlan, true)
}
