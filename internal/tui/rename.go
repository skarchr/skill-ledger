package tui

import (
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/skarchr/skill-ledger/internal/domain"
)

func (m *Model) openImportNames() bool {
	if m.pending == nil || m.pending.importPlan == nil || m.pending.namesConfirmed || m.pending.plan.HasErrors() {
		return false
	}
	m.fields = nil
	m.renameNames = nil
	for _, candidate := range m.pending.importPlan.Candidates {
		if !candidate.HadExisting && candidate.ExpectedRecord == nil && candidate.Skill.Name != candidate.Skill.TargetName() {
			m.renameNames = append(m.renameNames, candidate.Skill.Name)
			m.fields = append(m.fields, field{label: candidate.Skill.TargetName(), value: candidate.Skill.Name, cursor: utf8.RuneCountInString(candidate.Skill.Name)})
		}
	}
	if len(m.fields) == 0 {
		return false
	}
	m.field, m.mode, m.inputKind, m.err = 0, modeInput, inputImportNames, nil
	m.message = "Choose unique ledger names; target names stay unchanged"
	return true
}

func (m *Model) finishNameInput() tea.Cmd {
	for _, f := range m.fields {
		if err := domain.ValidateLedgerName(strings.TrimSpace(f.value)); err != nil {
			m.err = err
			return nil
		}
	}
	if m.inputKind == inputRename {
		oldName, newName := m.renameNames[0], strings.TrimSpace(m.fields[0].value)
		if err := m.runtime.Ledger.CheckRenameName(oldName, newName); err != nil {
			m.err = err
			return nil
		}
		m.mode, m.message = modeBusy, "Renaming skill…"
		return func() tea.Msg {
			return appliedMsg{label: "Rename", err: m.runtime.Publisher.Rename(m.ctx, m.runtime.Ledger, oldName, newName)}
		}
	}
	plan := *m.pending.importPlan
	plan.Candidates = append(plan.Candidates[:0:0], plan.Candidates...)
	plan.Actions = append(plan.Actions[:0:0], plan.Actions...)
	plan.Diagnostics = append(plan.Diagnostics[:0:0], plan.Diagnostics...)
	for i, f := range m.fields {
		if err := m.runtime.Ledger.SetImportName(&plan, m.renameNames[i], strings.TrimSpace(f.value)); err != nil {
			m.err = err
			return nil
		}
	}
	*m.pending.importPlan = plan
	m.pending.plan, m.pending.namesConfirmed = plan.Plan, true
	m.fields = nil
	m.err = nil
	m.confirmOffset = 0
	m.mode, m.message = modeConfirm, "Review the import, then confirm"
	return nil
}
