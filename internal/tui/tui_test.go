package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/packagefs"
	"github.com/skarchr/skill-ledger/internal/publish"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
)

var testUUIDV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestInitialStatusAndPlanRendering(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	if err := os.MkdirAll(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{
		Host:      config.Host{LedgerPath: ledgerPath},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
	}
	model := New(context.Background(), runtime)
	message := model.Init()()
	updated, _ := model.Update(message)
	view := updated.(*Model).View().Content
	if !strings.Contains(view, "alpha") || !strings.Contains(view, "native") || !strings.Contains(view, "Details") {
		t.Fatalf("view does not contain status: %s", view)
	}
	planText := renderPlan(domain.Plan{Actions: []domain.Action{{Kind: domain.ActionCreate, Skill: "alpha", Target: "/target/alpha"}}})
	if planText != "  create alpha → /target/alpha\n" {
		t.Fatalf("plan = %q", planText)
	}
}

func TestSkillTableDistinguishesLoadingEmptyAndFilteredStates(t *testing.T) {
	model := New(context.Background(), Runtime{})

	if got := model.tableLines(1, 80)[0]; got != "  Loading skills…" {
		t.Fatalf("initial empty table = %q", got)
	}

	model.statusesLoaded = true
	if got := model.tableLines(1, 80)[0]; got != "  No skills found." {
		t.Fatalf("loaded empty table = %q", got)
	}

	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative}}
	model.query = "missing"
	if got := model.tableLines(1, 80)[0]; got != "  No skills match the current search and filters." {
		t.Fatalf("filtered empty table = %q", got)
	}
}

func TestInitialStatusChecksUpstreamSources(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	stateDir := filepath.Join(root, "state")
	source := filepath.Join(root, "source", "alpha")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir, LocalSources: []config.LocalSource{{ID: "test-source", Path: filepath.Dir(source)}}}
	plan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Updated alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	model := New(context.Background(), Runtime{
		Host:      config.Host{LedgerPath: ledgerPath},
		Ledger:    service,
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	})
	if model.message != "Checking upstream sources…" {
		t.Fatalf("initial message = %q", model.message)
	}
	message := model.Init()()
	updated, checks := model.Update(message)
	got := updated.(*Model)
	if len(got.statuses) != 1 || got.statuses[0].State != domain.StateRefreshing || got.mode != modeDashboard {
		t.Fatalf("initial status did not show refreshing row: %+v, mode=%v", got.statuses, got.mode)
	}
	if checks == nil || !strings.Contains(ansi.Strip(got.View().Content), "refreshing") {
		t.Fatalf("refreshing row is not visible")
	}
	updated, _ = got.Update(checks())
	got = updated.(*Model)
	if got.statuses[0].State != domain.StateOutdated {
		t.Fatalf("initial status did not check upstream: %+v", got.statuses)
	}
	if got.message != "Refresh complete" {
		t.Fatalf("startup completion message = %q", got.message)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	updated, refresh := got.Update(tea.KeyPressMsg(tea.Key{Code: 'R', Text: "R"}))
	got = updated.(*Model)
	if refresh == nil || got.mode != modeBusy || got.message != "Refreshing state…" {
		t.Fatalf("r did not start a full refresh: mode=%v message=%q command=%v", got.mode, got.message, refresh)
	}
	updated, checks = got.Update(refresh())
	got = updated.(*Model)
	if got.statuses[0].State != domain.StateRefreshing {
		t.Fatalf("r did not show refreshing state: %+v", got.statuses)
	}
	updated, _ = got.Update(checks())
	got = updated.(*Model)
	if len(got.statuses) != 1 || got.statuses[0].State != domain.StateCurrent {
		t.Fatalf("r left refreshed source unchecked: %+v", got.statuses)
	}
}

func TestSourceRefreshGroupsGitSkillsAndIgnoresOldResults(t *testing.T) {
	sourceA := &domain.Source{Kind: domain.SourceGit, URL: "https://example.invalid/skills.git", RefKind: domain.RefBranch, Ref: "main", Subpath: "alpha"}
	sourceB := &domain.Source{Kind: domain.SourceGit, URL: sourceA.URL, RefKind: sourceA.RefKind, Ref: sourceA.Ref, Subpath: "beta"}
	statuses := []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateUnchecked, Source: sourceA, Ownership: domain.OwnershipImported},
		{Name: "beta", State: domain.StateUnchecked, Source: sourceB, Ownership: domain.OwnershipImported},
		{Name: "native", State: domain.StateNative},
	}
	groups := sourceCheckGroups(statuses)
	if len(groups) != 1 || len(groups[0]) != 2 {
		t.Fatalf("Git source groups = %+v", groups)
	}
	model := New(context.Background(), Runtime{})
	model.refreshGeneration = 2
	model.refreshCtx = context.Background()
	updated, checks := model.Update(statusMsg{generation: 2, statuses: statuses, label: "Refresh complete"})
	got := updated.(*Model)
	if checks == nil || got.pendingChecks != 1 || got.statuses[0].State != domain.StateRefreshing || got.statuses[1].State != domain.StateRefreshing || got.statuses[2].State != domain.StateNative {
		t.Fatalf("partial refresh = %+v, pending=%d", got.statuses, got.pendingChecks)
	}
	updated, _ = got.Update(sourceStatusMsg{generation: 1, statuses: []ledger.SkillStatus{{Name: "alpha", State: domain.StateUnavailable}}})
	got = updated.(*Model)
	if got.statuses[0].State != domain.StateRefreshing || got.pendingChecks != 1 {
		t.Fatalf("stale refresh changed state: %+v", got.statuses)
	}
	updated, _ = got.Update(sourceStatusMsg{generation: 2, statuses: []ledger.SkillStatus{{Name: "alpha", State: domain.StateCurrent}, {Name: "beta", State: domain.StateOutdated}}})
	got = updated.(*Model)
	if got.statuses[0].State != domain.StateCurrent || got.statuses[1].State != domain.StateOutdated || got.pendingChecks != 0 || got.message != "Refresh complete" {
		t.Fatalf("completed refresh = %+v, pending=%d, message=%q", got.statuses, got.pendingChecks, got.message)
	}
}

func TestStartupChecksConfiguredLocalPaths(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	if err := os.MkdirAll(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingSource := filepath.Join(root, "missing-source")
	missingTarget := filepath.Join(root, "missing-target")
	model := New(context.Background(), Runtime{
		Host: config.Host{
			LedgerPath:   ledgerPath,
			LocalSources: []config.LocalSource{{ID: "personal-skills", Path: missingSource}},
			Targets:      []config.Target{{Name: "codex", Path: missingTarget, Enabled: true}},
		},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
	})
	message := model.Init()().(statusMsg)
	if len(message.configDiagnostics) != 2 {
		t.Fatalf("startup configuration diagnostics = %+v", message.configDiagnostics)
	}
	updated, _ := model.Update(message)
	got := updated.(*Model)
	if got.message != "Refresh complete; 2 configuration warnings" {
		t.Fatalf("startup health message = %q", got.message)
	}
	if got.mode != modeHealth {
		t.Fatalf("startup health check did not open its modal: mode=%v", got.mode)
	}
	health := ansi.Strip(got.renderHealthModal(120).content)
	for _, want := range []string{
		"Configuration health",
		`local source "personal-skills" path does not exist:`,
		filepath.Base(missingSource),
		`target "codex" path does not exist:`,
		filepath.Base(missingTarget),
	} {
		if !strings.Contains(health, want) {
			t.Fatalf("configuration health is missing %q: %s", want, health)
		}
	}
	if details := ansi.Strip(strings.Join(got.detailLines(120), "\n")); strings.Contains(details, "Configuration health") {
		t.Fatalf("configuration health leaked into skill details: %s", details)
	}
	updated, _ = got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	got = updated.(*Model)
	if got.mode != modeDashboard {
		t.Fatalf("Enter did not close configuration health: mode=%v", got.mode)
	}
	updated, refresh := got.Update(tea.KeyPressMsg(tea.Key{Code: 'R', Text: "R"}))
	got = updated.(*Model)
	if refresh == nil || got.mode != modeBusy {
		t.Fatalf("refresh did not start after closing health: mode=%v command=%v", got.mode, refresh)
	}
	updated, _ = got.Update(refresh())
	got = updated.(*Model)
	if got.mode != modeHealth {
		t.Fatalf("refresh did not reopen configuration health: mode=%v", got.mode)
	}
}

func TestRefreshShowsRepairOnlyForMisalignedAdoptions(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	stateDir := filepath.Join(root, "state")
	targetPath := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{
		Host: config.Host{
			LedgerPath: ledgerPath,
			Targets:    []config.Target{{Name: "codex", Path: targetPath, Enabled: true}},
		},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	}
	initial, err := runtime.Publisher.Plan(context.Background(), runtime.Host.Targets, publish.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.Publisher.Apply(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(targetPath, "alpha")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ledgerPath, "effort-check"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "effort-check", "SKILL.md"), []byte("# Effort Check\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	model := New(context.Background(), runtime)
	message := model.Init()().(statusMsg)
	if !message.repairNeeded {
		t.Fatal("refresh did not detect the missing adopted link")
	}
	if !message.missingAdoptions["alpha"]["codex"] {
		t.Fatalf("refresh did not identify the missing adoption: %+v", message.missingAdoptions)
	}
	model.Update(message)
	if !strings.Contains(ansi.Strip(model.renderDashboard()), "Ctrl+R repair") {
		t.Fatal("repair hint is hidden while an adopted link is missing")
	}
	model.mode = modeSearch
	if row := model.tableLines(1, 80)[0]; !strings.Contains(row, warning("×")) {
		t.Fatalf("missing adoption does not use a red x: %q", row)
	}
	model.mode = modeDashboard

	planned := model.repairPlanCmd()().(plannedMsg)
	if planned.err != nil || planned.pending == nil || planned.pending.name != "repair" {
		t.Fatalf("unexpected repair plan: %+v", planned)
	}
	for _, action := range planned.pending.plan.Actions {
		if action.Skill == "effort-check" {
			t.Fatalf("repair included the never-adopted skill: %+v", planned.pending.plan.Actions)
		}
	}
	if err := planned.pending.apply(); err != nil {
		t.Fatal(err)
	}
	message = model.statusCmd()().(statusMsg)
	if message.err != nil {
		t.Fatal(message.err)
	}
	if message.repairNeeded {
		t.Fatal("refresh still reports a repair after aligning adopted links")
	}
	if message.missingAdoptions["alpha"]["codex"] {
		t.Fatalf("aligned adoption is still marked missing: %+v", message.missingAdoptions)
	}
}

func TestPlanWarningsUseTerminalRed(t *testing.T) {
	planText := renderPlan(domain.Plan{Diagnostics: []domain.Diagnostic{{
		Code: "remove_ledger_only_skill", Severity: domain.SeverityWarning,
		Skill: "alpha", Message: "only ledger copy",
	}}})
	want := warning("  warning alpha: only ledger copy") + "\n"
	if planText != want {
		t.Fatalf("warning rendering = %q, want %q", planText, want)
	}
}

func TestConfirmationDoesNotApplyUntilAccepted(t *testing.T) {
	model := New(context.Background(), Runtime{})
	applied := false
	model.mode = modeConfirm
	model.pending = &pendingOperation{name: "test", plan: domain.Plan{Actions: []domain.Action{{Kind: domain.ActionCreate, Skill: "alpha"}}}, apply: func() error {
		applied = true
		return nil
	}}
	if applied {
		t.Fatal("operation applied before confirmation")
	}
}

func TestSearchAndFiltersNarrowSkills(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "beta", State: domain.StateOutdated, Ownership: domain.OwnershipImported, Source: &domain.Source{Kind: domain.SourceGit}},
	}
	model.query = "bet"
	filtered := model.filteredStatuses()
	if len(filtered) != 1 || filtered[0].Name != "beta" {
		t.Fatalf("unexpected search result: %+v", filtered)
	}
	model.query = ""
	model.sourceFilter = "ledger"
	filtered = model.filteredStatuses()
	if len(filtered) != 1 || filtered[0].Name != "alpha" {
		t.Fatalf("unexpected source filter result: %+v", filtered)
	}
	model.sourceFilter = ""
	model.stateFilter = domain.StateOutdated
	filtered = model.filteredStatuses()
	if len(filtered) != 1 || filtered[0].Name != "beta" {
		t.Fatalf("unexpected state filter result: %+v", filtered)
	}
}

func TestFilterLabelsShowInlineKeysAndSimpleAdoptionValues(t *testing.T) {
	model := New(context.Background(), Runtime{})
	filterText := model.filterText()
	if plain := ansi.Strip(filterText); plain != "state: all  source: all  adopted: all" {
		t.Fatalf("filter labels = %q", plain)
	}
	for _, want := range []string{
		"s" + keybinding("t") + "ate",
		keybinding("s") + "ource",
		keybinding("a") + "dopted",
	} {
		if !strings.Contains(filterText, want) {
			t.Fatalf("filter key is not highlighted in %q", filterText)
		}
	}

	model.cycleAdoptionFilter()
	if model.adoptionFilter != "yes" {
		t.Fatalf("first adopted filter = %q, want yes", model.adoptionFilter)
	}
	model.cycleAdoptionFilter()
	if model.adoptionFilter != "no" {
		t.Fatalf("second adopted filter = %q, want no", model.adoptionFilter)
	}
	model.cycleAdoptionFilter()
	if model.adoptionFilter != "" {
		t.Fatalf("third adopted filter = %q, want all", model.adoptionFilter)
	}
}

func TestAKeyCyclesAdoptedFilter(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'a', Text: "a"}))
	if model.adoptionFilter != "yes" || model.mode != modeDashboard {
		t.Fatalf("a adopted filter = %q mode=%v, want yes on dashboard", model.adoptionFilter, model.mode)
	}
}

func TestMarkKeysToggleOneAndAllSkills(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative},
		{Name: "beta", State: domain.StateNative},
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if !model.markedSkills["alpha"] || len(model.markedSkills) != 1 {
		t.Fatalf("Tab did not mark the selected skill: %+v", model.markedSkills)
	}
	if model.cursor != 1 {
		t.Fatalf("Tab did not advance to the next skill: cursor=%d", model.cursor)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'm', Text: "m"}))
	if !model.markedSkills["alpha"] || len(model.markedSkills) != 1 {
		t.Fatalf("m unexpectedly changed the marked skills: %+v", model.markedSkills)
	}
	rows := model.tableLines(2, 80)
	if row := ansi.Strip(rows[0]); !strings.HasPrefix(row, "    ●   alpha") {
		t.Fatalf("marked row does not use a spaced solid circle: %q", row)
	}
	if row := ansi.Strip(rows[1]); !strings.HasPrefix(row, "›   ○   beta") {
		t.Fatalf("unmarked row does not use a spaced empty circle: %q", row)
	}
	markedTable := ansi.Strip(tableBox(rows, 82, 4, 2, 2, true, model.tableColumns(80), 0, true))
	if strings.Contains(strings.Split(markedTable, "\n")[0], "Mark") {
		t.Fatalf("mark column unexpectedly has a heading: %q", markedTable)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	if len(model.markedSkills) != 2 || !model.markedSkills["alpha"] || !model.markedSkills["beta"] {
		t.Fatalf("M did not mark all skills: %+v", model.markedSkills)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	if len(model.markedSkills) != 0 {
		t.Fatalf("second M did not clear all marks: %+v", model.markedSkills)
	}
	rows = model.tableLines(2, 80)
	if strings.Contains(ansi.Strip(strings.Join(rows, "\n")), "●") || strings.Contains(ansi.Strip(strings.Join(rows, "\n")), "○") {
		t.Fatalf("mark symbols remain after all marks are cleared: %q", rows)
	}
	unmarkedTable := ansi.Strip(tableBox(rows, 82, 4, 2, 2, true, model.tableColumns(80), 0, true))
	if strings.Contains(strings.Split(unmarkedTable, "\n")[0], "Mark") {
		t.Fatalf("mark column remains after all marks are cleared: %q", unmarkedTable)
	}
}

func TestTabAdvancesAfterUnmarkingSkill(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative},
		{Name: "beta", State: domain.StateNative},
	}
	model.markedSkills = map[string]bool{"alpha": true}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if len(model.markedSkills) != 0 {
		t.Fatalf("Tab did not unmark the selected skill: %+v", model.markedSkills)
	}
	if model.cursor != 1 {
		t.Fatalf("Tab did not advance after unmarking: cursor=%d", model.cursor)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if !model.markedSkills["beta"] || model.cursor != 1 {
		t.Fatalf("Tab on the last skill should mark it without moving past it: cursor=%d marks=%+v", model.cursor, model.markedSkills)
	}
}

func TestMarkedSkillsScopeBatchAdoption(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	for _, name := range []string{"alpha", "beta"} {
		path := filepath.Join(ledgerPath, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stateDir := filepath.Join(root, "state")
	model := New(context.Background(), Runtime{
		Host: config.Host{LedgerPath: ledgerPath, Targets: []config.Target{{
			Name: "codex", Path: filepath.Join(root, "target"), Enabled: true,
		}}},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "beta", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}
	model.markedSkills = map[string]bool{"alpha": true, "beta": true}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("marked adoption did not start planning")
	}
	planned := command().(plannedMsg)
	if planned.err != nil || planned.pending == nil || len(planned.pending.adoptionSkills) != 2 {
		t.Fatalf("unexpected batch adoption plan: %+v", planned)
	}
	seen := map[string]bool{}
	for _, action := range planned.pending.plan.Actions {
		seen[action.Skill] = true
	}
	if !seen["alpha"] || !seen["beta"] {
		t.Fatalf("batch adoption omitted a marked skill: %+v", planned.pending.plan.Actions)
	}
}

func TestBatchAdoptionPreservesMixedTargetsUntilToggled(t *testing.T) {
	root := t.TempDir()
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Path: filepath.Join(root, "codex"), Enabled: true},
		{Name: "claude", Path: filepath.Join(root, "claude"), Enabled: true},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha"}, {Name: "beta"}}
	model.markedSkills = map[string]bool{"alpha": true, "beta": true}
	model.adoptions = map[string][]publish.Adoption{
		"alpha": {{TargetName: "codex"}},
	}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeTargets || !got.targets[0].mixed {
		t.Fatalf("mixed batch adoption did not open a mixed target picker: %+v", got.targets)
	}
	selections := got.targetSelections()
	if len(selections["alpha"]) != 1 || selections["alpha"][0] != "codex" || len(selections["beta"]) != 0 {
		t.Fatalf("untouched mixed target was not preserved: %+v", selections)
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	selections = got.targetSelections()
	if len(selections["alpha"]) != 0 || len(selections["beta"]) != 0 {
		t.Fatalf("toggled mixed target was not removed from every marked skill: %+v", selections)
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	selections = got.targetSelections()
	if len(selections["alpha"]) != 1 || len(selections["beta"]) != 1 || selections["beta"][0] != "codex" {
		t.Fatalf("second toggle did not adopt every marked skill: %+v", selections)
	}
}

func TestSingleMixedTargetOpensPickerForMarkedRemoval(t *testing.T) {
	root := t.TempDir()
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Path: filepath.Join(root, "codex"), Enabled: true},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha"}, {Name: "beta"}}
	model.markedSkills = map[string]bool{"alpha": true, "beta": true}
	model.adoptions = map[string][]publish.Adoption{
		"alpha": {{TargetName: "codex"}},
	}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeTargets || len(got.targets) != 1 || !got.targets[0].mixed {
		t.Fatalf("single mixed target did not open the picker: mode=%v targets=%+v", got.mode, got.targets)
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	selections := got.targetSelections()
	if len(selections["alpha"]) != 0 || len(selections["beta"]) != 0 {
		t.Fatalf("single mixed target could not be removed from marked skills: %+v", selections)
	}
}

func TestMarkedSkillsCanBeRemovedFromMixedTarget(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "codex")
	for _, name := range []string{"alpha", "beta"} {
		path := filepath.Join(ledgerPath, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stateDir := filepath.Join(root, "state")
	targets := []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}
	publisher := publish.Service{LedgerPath: ledgerPath, StateDir: stateDir}
	initial, err := publisher.Plan(context.Background(), targets, publish.Options{
		AdoptExact: true,
		OnlySkills: []string{"alpha"},
		SkillTargets: map[string][]string{
			"alpha": {"codex"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Apply(context.Background(), initial, true); err != nil {
		t.Fatal(err)
	}
	adoptions, err := publisher.Adoptions()
	if err != nil {
		t.Fatal(err)
	}

	model := New(context.Background(), Runtime{
		Host:      config.Host{LedgerPath: ledgerPath, Targets: targets},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir},
		Publisher: publisher,
	})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha"}, {Name: "beta"}}
	model.markedSkills = map[string]bool{"alpha": true, "beta": true}
	model.adoptions = adoptions

	model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("marked target removal did not start planning")
	}
	planned := command().(plannedMsg)
	if planned.err != nil || planned.pending == nil {
		t.Fatalf("unexpected target removal plan: %+v", planned)
	}
	if err := planned.pending.apply(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(targetPath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("marked skill remained adopted after removal: %v", err)
	}
}

func TestTKeyCyclesStateFilter(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 't', Text: "t"}))
	if model.stateFilter != domain.StateNative {
		t.Fatalf("t state filter = %q, want %q", model.stateFilter, domain.StateNative)
	}
}

func TestDashboardVimListMotions(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.width = 100
	model.height = 30
	for index := 0; index < 30; index++ {
		model.statuses = append(model.statuses, ledger.SkillStatus{Name: fmt.Sprintf("skill-%02d", index)})
	}
	model.cursor = 10
	halfPage := model.visibleTableRows() / 2

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}))
	if want := 10 + halfPage; model.cursor != want {
		t.Fatalf("Ctrl+D cursor = %d, want %d", model.cursor, want)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Mod: tea.ModCtrl}))
	if model.cursor != 10 {
		t.Fatalf("Ctrl+U cursor = %d, want 10", model.cursor)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'g', Text: "g"}))
	if model.cursor != 0 || model.mode != modeDashboard {
		t.Fatalf("g should jump to first skill: cursor=%d mode=%v", model.cursor, model.mode)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'G', Text: "G"}))
	if model.cursor != 29 {
		t.Fatalf("G cursor = %d, want 29", model.cursor)
	}
}

func TestDashboardImportKeysUseLocalAndExternalMnemonics(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'l', Text: "l"}))
	if model.mode != modeInput || len(model.fields) != 1 || model.fields[0].label != "" {
		t.Fatalf("l did not open local import: mode=%v fields=%+v", model.mode, model.fields)
	}

	model.mode = modeDashboard
	model.fields = nil
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Text: "e"}))
	if model.mode != modeInput || len(model.fields) != 4 || model.fields[0].label != "Git URL or local repository path" {
		t.Fatalf("e did not open external import: mode=%v fields=%+v", model.mode, model.fields)
	}
}

func TestLocalImportPreviewsAndSavesProposedSourceBinding(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	sourcePath := filepath.Join(root, "Team Skills")
	configPath := filepath.Join(root, "config.toml")
	if err := os.MkdirAll(filepath.Join(sourcePath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourcePath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := config.Host{LedgerPath: ledgerPath}
	if err := config.SaveHost(configPath, host); err != nil {
		t.Fatal(err)
	}
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")}
	model := New(context.Background(), Runtime{Host: host, ConfigFile: configPath, Ledger: service})
	model.mode = modeInput
	model.fields = []field{{value: sourcePath}}

	planned := model.finishInput()().(plannedMsg)
	if planned.err != nil {
		t.Fatal(planned.err)
	}
	model.Update(planned)
	if model.mode != modeInput || model.inputKind != inputLocalSourceIDs || model.pending == nil || len(model.fields) != 1 || !testUUIDV4Pattern.MatchString(model.fields[0].value) {
		t.Fatalf("source ID composer was not opened with the suggestion: mode=%v fields=%+v pending=%+v", model.mode, model.fields, model.pending)
	}
	suggestedID := model.fields[0].value
	composer := ansi.Strip(model.renderInputModal(100).content)
	for _, want := range []string{"Choose local source ID:", "> " + suggestedID, "Enter continue"} {
		if !strings.Contains(composer, want) {
			t.Fatalf("source ID composer lacks %q: %s", want, composer)
		}
	}
	if strings.Contains(composer, "Source ID: "+suggestedID) {
		t.Fatalf("source ID composer repeats its title in the field label: %s", composer)
	}
	model.fields[0].value = "../private"
	model.fields[0].cursor = len([]rune(model.fields[0].value))
	_, invalidCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if invalidCmd != nil || model.mode != modeInput || model.err == nil {
		t.Fatalf("invalid source ID left the composer: mode=%v err=%v command=%v", model.mode, model.err, invalidCmd)
	}
	if invalidView := ansi.Strip(model.renderInputModal(100).content); !strings.Contains(invalidView, "Error: invalid source ID") {
		t.Fatalf("source ID validation is not visible in the composer: %s", invalidView)
	} else if strings.Index(invalidView, "Error: invalid source ID") > strings.Index(invalidView, "Enter continue") {
		t.Fatalf("source ID validation should appear above the keybinding hints: %s", invalidView)
	}
	model.fields[0].value = "team-library"
	model.fields[0].cursor = len([]rune(model.fields[0].value))
	_, replanCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if replanCmd == nil {
		t.Fatal("edited source ID did not continue to planning")
	}
	replanned := replanCmd().(plannedMsg)
	if replanned.err != nil {
		t.Fatal(replanned.err)
	}
	model.Update(replanned)
	if model.mode != modeConfirm || model.pending == nil || len(model.pending.localSources) != 1 || model.pending.localSources[0].ID != "team-library" {
		t.Fatalf("edited source ID was not sent to confirmation: mode=%v pending=%+v", model.mode, model.pending)
	}
	preview := ansi.Strip(model.renderConfirmModal(100).content)
	for _, want := range []string{"Will add to this machine's host config:", "team-library", "Team Skills"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("confirmation lacks %q: %s", want, preview)
		}
	}
	hostBefore, err := config.LoadHost(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(hostBefore.LocalSources) != 0 {
		t.Fatalf("preview changed host config: %+v", hostBefore.LocalSources)
	}

	_, applyCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: 'y', Text: "y"}))
	if applyCmd == nil {
		t.Fatal("confirmation did not start the import")
	}
	applied := applyCmd().(appliedMsg)
	if applied.err != nil {
		t.Fatal(applied.err)
	}
	hostAfter, err := config.LoadHost(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(hostAfter.LocalSources) != 1 || hostAfter.LocalSources[0].ID != "team-library" || hostAfter.LocalSources[0].Path != sourcePath {
		t.Fatalf("saved local source = %+v", hostAfter.LocalSources)
	}
	manifest, err := config.LoadManifest(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0].Source == nil || manifest.Skills[0].Source.SourceID != "team-library" {
		t.Fatalf("imported manifest = %+v", manifest.Skills)
	}
}

func TestBatchImportSelectsSkillsBeforeConfirmation(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	sourcePath := filepath.Join(root, "skills")
	for _, name := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(sourcePath, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourcePath, name, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	localSource := config.LocalSource{ID: "test-source", Path: sourcePath}
	service := ledger.Service{
		LedgerPath: ledgerPath,
		StateDir:   filepath.Join(root, "state"),
		LocalSources: []config.LocalSource{
			localSource,
		},
	}
	model := New(context.Background(), Runtime{
		Host:   config.Host{LedgerPath: ledgerPath, LocalSources: []config.LocalSource{localSource}},
		Ledger: service,
	})
	model.mode = modeInput
	model.inputKind = inputLocalPath
	model.fields = []field{{value: sourcePath}}

	planned := model.finishInput()().(plannedMsg)
	if planned.err != nil {
		t.Fatal(planned.err)
	}
	model.Update(planned)
	if model.mode != modeImportSkills || len(model.importSkills) != 2 {
		t.Fatalf("batch import did not open the skill picker: mode=%v choices=%+v", model.mode, model.importSkills)
	}
	for _, skill := range model.importSkills {
		if !skill.selected {
			t.Fatalf("skill was not selected by default: %+v", skill)
		}
	}
	plain := ansi.Strip(model.renderImportSkillsModal(100).content)
	for _, want := range []string{"Import skills: 2 of 2 importable selected", "alpha", "beta", "Space toggle", "M all/none", "Enter import"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("import picker lacks %q: %s", want, plain)
		}
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	for _, skill := range model.importSkills {
		if skill.selected {
			t.Fatalf("M did not clear every selection: %+v", model.importSkills)
		}
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace, Text: " "}))
	_, applyCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if model.mode != modeBusy || model.pending == nil || applyCmd == nil {
		t.Fatalf("selected import did not start immediately: mode=%v pending=%+v command=%v", model.mode, model.pending, applyCmd)
	}
	if len(model.pending.importPlan.Candidates) != 1 || model.pending.importPlan.Candidates[0].Skill.Name != "beta" {
		t.Fatalf("import plan was not filtered to beta: %+v", model.pending.importPlan.Candidates)
	}
	if applied := applyCmd().(appliedMsg); applied.err != nil {
		t.Fatal(applied.err)
	}
	manifest, err := config.LoadManifest(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0].Name != "beta" {
		t.Fatalf("imported manifest = %+v, want only beta", manifest.Skills)
	}
}

func TestExternalFolderImportOpensSkillPicker(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runTUIGit(t, repo, "init", "-b", "main")
	for _, name := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(repo, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runTUIGit(t, repo, "add", ".")
	runTUIGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "skills")

	model := New(context.Background(), Runtime{Ledger: ledger.Service{
		LedgerPath: filepath.Join(root, "ledger"),
		StateDir:   filepath.Join(root, "state"),
		Git:        &gitsource.Manager{CacheDir: filepath.Join(root, "cache"), AllowLocal: true},
	}})
	model.mode = modeInput
	model.inputKind = inputGit
	model.fields = []field{
		{value: repo},
		{value: "branch"},
		{value: "main"},
		{value: "."},
	}
	planned := model.finishInput()().(plannedMsg)
	if planned.err != nil {
		t.Fatal(planned.err)
	}
	defer planned.pending.cleanup()
	model.Update(planned)
	if model.mode != modeImportSkills || len(model.importSkills) != 2 {
		t.Fatalf("external folder import did not open the skill picker: mode=%v choices=%+v", model.mode, model.importSkills)
	}
}

func runTUIGit(t *testing.T, directory string, args ...string) {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	command.Env = append(os.Environ(), "LC_ALL=C")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func TestImportSkillPickerCancelsWhenNoneAreSelected(t *testing.T) {
	model := New(context.Background(), Runtime{})
	plan := ledger.ImportPlan{
		Plan: domain.Plan{Actions: []domain.Action{
			{Kind: domain.ActionCreate, Skill: "alpha"},
			{Kind: domain.ActionCreate, Skill: "beta"},
		}},
		Candidates: []ledger.ImportCandidate{
			{Skill: domain.Skill{Name: "alpha"}},
			{Skill: domain.Skill{Name: "beta"}},
		},
	}
	pending := model.importPending(plan, nil, func(*ledger.ImportPlan) error {
		t.Fatal("empty import selection was applied")
		return nil
	}, true)
	model.Update(plannedMsg{pending: pending})
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	_, command := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if command != nil || model.mode != modeDashboard || model.pending != nil || model.message != "No skills selected; import cancelled" {
		t.Fatalf("empty selection was not cancelled: mode=%v pending=%+v message=%q command=%v", model.mode, model.pending, model.message, command)
	}
}

func TestImportSkillPickerIncludesDisabledCurrentAndConflictingSkills(t *testing.T) {
	model := New(context.Background(), Runtime{})
	plan := ledger.ImportPlan{
		Plan: domain.Plan{
			Actions: []domain.Action{
				{Kind: domain.ActionNoop, Skill: "alpha"},
				{Kind: domain.ActionCreate, Skill: "beta"},
			},
			Diagnostics: []domain.Diagnostic{{
				Code: ledger.DiagnosticImportSkippedConflict, Severity: domain.SeverityWarning,
				Skill: "gamma", Message: "already exists with different provenance",
			}},
		},
		Candidates: []ledger.ImportCandidate{{Skill: domain.Skill{Name: "beta"}}},
	}
	model.Update(plannedMsg{pending: model.importPending(plan, nil, func(*ledger.ImportPlan) error { return nil }, true)})
	if model.mode != modeImportSkills || len(model.importSkills) != 3 {
		t.Fatalf("mixed import did not open a complete picker: mode=%v choices=%+v", model.mode, model.importSkills)
	}
	if model.importCursor != 1 || model.importSkills[0].disabledReason != "already imported" || model.importSkills[2].disabledReason == "" {
		t.Fatalf("disabled choices or initial cursor are wrong: cursor=%d choices=%+v", model.importCursor, model.importSkills)
	}
	plain := ansi.Strip(model.renderImportSkillsModal(100).content)
	for _, want := range []string{
		"Import skills: 1 of 1 importable selected",
		"alpha", "already imported",
		"beta", "new",
		"gamma", "name collision",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("mixed import picker lacks %q: %s", want, plain)
		}
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	for _, index := range []int{0, 2} {
		if model.importSkills[index].selected {
			t.Fatalf("M selected disabled choice: %+v", model.importSkills[index])
		}
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'M', Text: "M"}))
	_, applyCmd := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if model.mode != modeBusy || applyCmd == nil {
		t.Fatalf("mixed import did not start immediately: mode=%v command=%v", model.mode, applyCmd)
	}
	if len(model.pending.plan.Diagnostics) != 1 || model.pending.plan.Diagnostics[0].Skill != "gamma" {
		t.Fatalf("disabled collision was removed from the selected plan: %+v", model.pending.plan.Diagnostics)
	}
	if applied := applyCmd().(appliedMsg); applied.err != nil {
		t.Fatal(applied.err)
	}
}

func TestImportSkillPickerShowsFolderWhenEverySkillIsAlreadyImported(t *testing.T) {
	model := New(context.Background(), Runtime{})
	plan := ledger.ImportPlan{Plan: domain.Plan{Actions: []domain.Action{
		{Kind: domain.ActionNoop, Skill: "alpha"},
		{Kind: domain.ActionNoop, Skill: "beta"},
	}}}
	model.Update(plannedMsg{pending: model.importPending(plan, nil, func(*ledger.ImportPlan) error {
		t.Fatal("all-disabled import was applied")
		return nil
	}, true)})
	if model.mode != modeImportSkills || len(model.importSkills) != 2 {
		t.Fatalf("all-current folder did not open the picker: mode=%v choices=%+v", model.mode, model.importSkills)
	}
	plain := ansi.Strip(model.renderImportSkillsModal(100).content)
	if !strings.Contains(plain, "0 of 0 importable selected") || strings.Count(plain, "already imported") != 2 {
		t.Fatalf("all-current picker is unclear: %s", plain)
	}
	_, command := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if command != nil || model.mode != modeDashboard || model.message != "No skills selected; import cancelled" {
		t.Fatalf("all-current picker did not close cleanly: mode=%v message=%q command=%v", model.mode, model.message, command)
	}
}

func TestImportSkillPickerScrollsLongLists(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.height = 16
	model.mode = modeImportSkills
	for index := 0; index < 20; index++ {
		model.importSkills = append(model.importSkills, importSkillChoice{name: fmt.Sprintf("skill-%02d", index), selected: true})
	}
	for index := 0; index < 19; index++ {
		model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	}
	if model.importCursor != 19 || model.importOffset == 0 {
		t.Fatalf("long import list did not scroll to the cursor: cursor=%d offset=%d", model.importCursor, model.importOffset)
	}
	plain := ansi.Strip(model.renderImportSkillsModal(100).content)
	if !strings.Contains(plain, "skill-19") || !strings.Contains(plain, "Showing") {
		t.Fatalf("scrolled import picker does not show its final item and range: %s", plain)
	}
}

func TestDashboardCtrlRStartsRepairOnlyWhenNeeded(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "No adoption repairs needed" {
		t.Fatalf("R should be inactive while aligned: mode=%v message=%q command=%v", got.mode, got.message, command)
	}
	got.repairNeeded = true
	updated, command = got.Update(tea.KeyPressMsg(tea.Key{Code: 'r', Mod: tea.ModCtrl}))
	got = updated.(*Model)
	if command == nil || got.mode != modeBusy || got.message != "Planning adoption repairs…" {
		t.Fatalf("R did not start repair: mode=%v message=%q command=%v", got.mode, got.message, command)
	}
}

func TestUpdateKeysScopeSelectedAndAll(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	source := filepath.Join(root, "source")
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state"), LocalSources: []config.LocalSource{{ID: "test-source", Path: source}}}
	for _, name := range []string{"alpha", "beta"} {
		path := filepath.Join(source, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if err := os.WriteFile(filepath.Join(source, name, "SKILL.md"), []byte("# updated "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	model := New(context.Background(), Runtime{Ledger: service})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateOutdated, Ownership: domain.OwnershipImported, Source: &domain.Source{Kind: domain.SourceLocal}},
		{Name: "beta", State: domain.StateOutdated, Ownership: domain.OwnershipImported, Source: &domain.Source{Kind: domain.SourceLocal}},
	}
	model.cursor = 1
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Text: "u"}))
	if command == nil || updated.(*Model).message != "Planning update for beta…" {
		t.Fatalf("u did not start a selected-skill update: mode=%v message=%q", updated.(*Model).mode, updated.(*Model).message)
	}
	selected := command().(plannedMsg)
	if selected.err != nil || selected.pending == nil || selected.pending.name != "update beta" {
		t.Fatalf("unexpected selected update plan: %+v", selected)
	}
	defer selected.pending.cleanup()
	for _, action := range selected.pending.plan.Actions {
		if action.Skill != "beta" {
			t.Fatalf("u included an unselected skill: %+v", selected.pending.plan.Actions)
		}
	}

	model.mode = modeDashboard
	updated, command = model.Update(tea.KeyPressMsg(tea.Key{Code: 'U', Text: "U"}))
	if command == nil || updated.(*Model).message != "Planning updates for all skills…" {
		t.Fatalf("U did not start an all-skills update: mode=%v message=%q", updated.(*Model).mode, updated.(*Model).message)
	}
	all := command().(plannedMsg)
	if all.err != nil || all.pending == nil || all.pending.name != "update all" {
		t.Fatalf("unexpected all-skills update plan: %+v", all)
	}
	defer all.pending.cleanup()
	seen := map[string]bool{}
	for _, action := range all.pending.plan.Actions {
		seen[action.Skill] = true
	}
	if !seen["alpha"] || !seen["beta"] {
		t.Fatalf("U did not include all eligible skills: %+v", all.pending.plan.Actions)
	}
}

func TestSelectedDivergedUpdateExplainsOverwrite(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateDiverged, Ownership: domain.OwnershipImported, Source: &domain.Source{Kind: domain.SourceLocal}}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Text: "u"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "alpha is diverged; use o to overwrite it from its source" {
		t.Fatalf("diverged u behavior = mode %v message %q command %v", got.mode, got.message, command)
	}
}

func TestSelectedNativeSkillCannotBeUpdated(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Text: "u"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "alpha has no configured source to update from" {
		t.Fatalf("native u behavior = mode %v message %q command %v", got.mode, got.message, command)
	}
}

func TestUpdateAllReportsSkippedDivergedSkills(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeBusy
	pending := &pendingOperation{
		name: "update all",
		plan: domain.Plan{Diagnostics: []domain.Diagnostic{{
			Code: ledger.DiagnosticUpdateSkippedDiverged, Severity: domain.SeverityWarning, Skill: "alpha",
		}}},
	}
	updated, command := model.Update(plannedMsg{pending: pending})
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "alpha is diverged; use o to overwrite it from its source" {
		t.Fatalf("skipped-only update = mode %v message %q command %v", got.mode, got.message, command)
	}

	pending.plan.Actions = []domain.Action{{Kind: domain.ActionUpdate, Skill: "beta"}}
	pending.apply = func() error { return nil }
	message := model.applyCmd(pending)().(appliedMsg)
	if message.completionMessage != "Update complete; skipped alpha — use o to overwrite it from its source" {
		t.Fatalf("mixed update completion message = %q", message.completionMessage)
	}
	updated, refresh := model.Update(message)
	got = updated.(*Model)
	if refresh == nil || got.mode != modeBusy || got.message != "Update complete; skipped alpha — use o to overwrite it from its source; refreshing…" {
		t.Fatalf("mixed update status = mode %v message %q refresh %v", got.mode, got.message, refresh)
	}
}

func TestImportReportsSkippedNameConflicts(t *testing.T) {
	model := New(context.Background(), Runtime{})
	pending := &pendingOperation{
		name: "import",
		plan: domain.Plan{Diagnostics: []domain.Diagnostic{{
			Code: ledger.DiagnosticImportSkippedConflict, Severity: domain.SeverityWarning,
			Skill: "alpha", Message: "already exists as a native ledger package",
		}}},
	}

	updated, command := model.Update(plannedMsg{pending: pending})
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "No skills imported; skipped alpha because it conflicts with the ledger" {
		t.Fatalf("skipped-only import = mode %v message %q command %v", got.mode, got.message, command)
	}

	pending.plan.Actions = []domain.Action{{Kind: domain.ActionCreate, Skill: "beta"}}
	pending.apply = func() error { return nil }
	message := model.applyCmd(pending)().(appliedMsg)
	if message.completionMessage != "Import complete; skipped alpha because it conflicts with the ledger" {
		t.Fatalf("mixed import completion message = %q", message.completionMessage)
	}
}

func TestOverwriteIsScopedToHighlightedDivergedSkill(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	sourcePaths := make([]string, 0, 2)
	sourcesRoot := filepath.Join(root, "sources")
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state"), LocalSources: []config.LocalSource{{ID: "test-source", Path: sourcesRoot}}}
	for _, name := range []string{"alpha", "beta"} {
		sourcePath := filepath.Join(sourcesRoot, name)
		if err := os.MkdirAll(sourcePath, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourcePath, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sourcePaths = append(sourcePaths, sourcePath)
	}
	plan, err := service.PlanLocalImport(context.Background(), sourcePaths, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), plan, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		if err := os.WriteFile(filepath.Join(ledgerPath, name, "SKILL.md"), []byte("# edited "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	model := New(context.Background(), Runtime{Ledger: service})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateDiverged, Ownership: domain.OwnershipImported},
		{Name: "beta", State: domain.StateDiverged, Ownership: domain.OwnershipImported},
	}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'o', Text: "o"}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("overwrite did not start for highlighted diverged skill")
	}
	message := command()
	planned, ok := message.(plannedMsg)
	if !ok || planned.err != nil || planned.pending == nil {
		t.Fatalf("unexpected overwrite plan: %+v", message)
	}
	defer planned.pending.cleanup()
	if planned.pending.overwriteSkill != "alpha" {
		t.Fatalf("overwrite skill = %q, want alpha", planned.pending.overwriteSkill)
	}
	for _, action := range planned.pending.plan.Actions {
		if action.Skill != "alpha" {
			t.Fatalf("overwrite included unselected skill: %+v", planned.pending.plan.Actions)
		}
	}
}

func TestOverwriteIsUnavailableForNonDivergedSkill(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateCurrent, Ownership: domain.OwnershipImported}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'o', Text: "o"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "Overwrite is only available for a diverged skill" {
		t.Fatalf("non-diverged overwrite = mode %v message %q command %v", got.mode, got.message, command)
	}
}

func TestCopyExternallySourcedSkillOpensConfirmation(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(source, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state"), LocalSources: []config.LocalSource{{ID: "test-source", Path: source}}}
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	model := New(context.Background(), Runtime{Ledger: service})
	model.mode = modeDashboard
	model.width, model.height = 100, 30
	model.statuses = statuses
	model.adoptions = map[string][]publish.Adoption{}
	if !strings.Contains(model.renderSelectionHints(), keybinding("c")+" copy") {
		t.Fatalf("selection hints do not offer copy: %q", model.renderSelectionHints())
	}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'C', Text: "C"}))
	if command != nil || updated.(*Model).mode != modeDashboard {
		t.Fatal("uppercase C should no longer be bound")
	}
	updated, command = model.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Text: "c"}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("copy did not start planning")
	}
	planned, ok := command().(plannedMsg)
	if !ok || planned.err != nil || planned.pending == nil || planned.pending.copySkill != "alpha" {
		t.Fatalf("unexpected copy plan: %+v", planned)
	}
	model.mode = modeConfirm
	model.pending = planned.pending
	styled := model.View().Content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: copy alpha",
		"Keep the current ledger files for alpha as your own copy.",
		"Its external source will be removed.",
		"Existing adoptions will remain unchanged.",
		"Enter/y apply",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("copy confirmation missing %q: %s", want, plain)
		}
	}
	warningLine := "Its external source will be removed. Future updates will no longer be available"
	if !strings.Contains(styled, caution(warningLine)) {
		t.Fatalf("copy consequence is not yellow: %q", styled)
	}
}

func TestLocalAdoptionFilterAndDetails(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Enabled: true}}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "beta", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}
	model.adoptions = map[string][]publish.Adoption{
		"alpha": {{TargetName: "codex", Path: "/Users/test/.codex/skills/alpha"}},
	}
	model.adoptionFilter = "yes"
	filtered := model.filteredStatuses()
	if len(filtered) != 1 || filtered[0].Name != "alpha" {
		t.Fatalf("unexpected adoption filter result: %+v", filtered)
	}
	details := strings.Join(model.detailLines(80), "\n")
	if !strings.Contains(details, "Adopted locations") || !strings.Contains(details, "codex") || !strings.Contains(details, "/Users/test/.codex/skills/alpha") {
		t.Fatalf("adoption details missing: %s", details)
	}
	if strings.Contains(details, keybinding("x")) {
		t.Fatalf("selection action remains in details: %q", details)
	}
	selection := model.renderSelectionHints()
	if !strings.Contains(selection, keybinding("Space")+" remove from codex") || !strings.Contains(selection, keybinding("x")+" delete") {
		t.Fatalf("selection group is not contextual: %q", selection)
	}

	model.adoptionFilter = ""
	model.cursor = 1
	details = strings.Join(model.detailLines(80), "\n")
	if !strings.Contains(details, muted("Not adopted on this machine")) {
		t.Fatalf("not-adopted text is not muted: %q", details)
	}
}

func TestAdoptedColumnUsesGreenCheckmark(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Enabled: true}}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "selected", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "adopted", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}
	model.adoptions = map[string][]publish.Adoption{
		"adopted": {{TargetName: "codex", Path: "/Users/test/.codex/skills/adopted"}},
	}

	rows := model.tableLines(2, 80)
	if !strings.Contains(rows[1], success("✓")) {
		t.Fatalf("adopted row does not use a green checkmark: %q", rows[1])
	}
	plain := ansi.Strip(rows[1])
	if strings.Contains(plain, "yes") || !strings.HasPrefix(plain, "  adopted") || !strings.HasSuffix(strings.TrimRight(plain, " "), "✓") {
		t.Fatalf("adopted indicator is not the last compact column: %q", rows[1])
	}
}

func TestUnadoptedIndicatorIsMuted(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Enabled: true}}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "selected", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "unadopted", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}

	rows := model.tableLines(2, 80)
	if !strings.Contains(rows[1], muted("—")) {
		t.Fatalf("unadopted indicator is not muted: %q", rows[1])
	}
	if strings.Contains(rows[0], muted("—")) {
		t.Fatalf("selected row does not retain its uniform highlight foreground: %q", rows[0])
	}
}

func TestMissingAdoptedIndicatorIsRed(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Enabled: true}}}})
	model.mode = modeSearch
	model.statuses = []ledger.SkillStatus{{Name: "missing", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	model.missingAdoptions = map[string]map[string]bool{"missing": {"codex": true}}

	row := model.tableLines(1, 80)[0]
	if !strings.Contains(row, warning("×")) {
		t.Fatalf("missing adopted indicator is not red: %q", row)
	}
	plain := ansi.Strip(row)
	if !strings.HasSuffix(strings.TrimRight(plain, " "), "×") {
		t.Fatalf("missing adopted indicator is not shown in the adopted column: %q", row)
	}
}

func TestAdoptedColumnShowsOneIndicatorPerConfiguredTarget(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Enabled: true},
		{Name: "claude", Enabled: true},
		{Name: "disabled", Enabled: false},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	model.adoptions = map[string][]publish.Adoption{
		"alpha": {{TargetName: "codex"}, {TargetName: "disabled"}},
	}

	row := model.tableLines(1, 80)[0]
	plain := ansi.Strip(row)
	if !strings.HasSuffix(strings.TrimRight(plain, " "), "✓ — ✓") {
		t.Fatalf("adoption indicators do not follow configured target order: %q", row)
	}
	if strings.Count(row, success("✓")) != 0 {
		t.Fatalf("selected row indicators should retain the selection foreground: %q", row)
	}

	model.mode = modeSearch
	row = model.tableLines(1, 80)[0]
	if strings.Count(row, success("✓")) != 2 || !strings.Contains(row, muted("—")) {
		t.Fatalf("unfocused row indicators are not styled independently: %q", row)
	}
}

func TestAdoptedColumnKeepsRightPadding(t *testing.T) {
	for _, targetCount := range []int{4, 5, 8} {
		for _, width := range []int{54, 80, 120} {
			for _, marked := range []bool{false, true} {
				t.Run(fmt.Sprintf("targets=%d/width=%d/marked=%t", targetCount, width, marked), func(t *testing.T) {
					model := New(context.Background(), Runtime{})
					model.mode = modeDashboard
					model.statuses = []ledger.SkillStatus{{Name: "alpha", Description: "Alpha skill", State: domain.StateNative}}
					for index := 0; index < targetCount; index++ {
						model.runtime.Host.Targets = append(model.runtime.Host.Targets, config.Target{Name: fmt.Sprintf("target-%d", index)})
					}
					if marked {
						model.markedSkills = map[string]bool{"alpha": true}
					}
					rows := model.tableLines(1, width)
					rendered := ansi.Strip(tableBox(rows, width+2, 3, 1, 1, true, model.tableColumns(width), 0, true))
					row := strings.Split(rendered, "\n")[1]
					if !strings.HasSuffix(row, "—  │") {
						t.Fatalf("last indicator lacks right padding: %q", row)
					}
					if strings.Count(row, "—") != targetCount {
						t.Fatalf("target indicators were truncated: %q", row)
					}
					if ansi.StringWidth(row) != width+2 {
						t.Fatalf("row width = %d, want %d", ansi.StringWidth(row), width+2)
					}
				})
			}
		}
	}
}

func TestAdoptionHintDescribesTargetCountAndCurrentState(t *testing.T) {
	tests := []struct {
		name      string
		targets   []config.Target
		adoptions []publish.Adoption
		want      string
		selection string
	}{
		{
			name:      "one target not adopted",
			targets:   []config.Target{{Name: "codex", Enabled: true}},
			want:      "Space adopts this skill to codex.",
			selection: "adopt to codex",
		},
		{
			name:      "one target adopted",
			targets:   []config.Target{{Name: "codex", Enabled: true}},
			adoptions: []publish.Adoption{{TargetName: "codex"}},
			want:      "Space removes this skill from codex.",
			selection: "remove from codex",
		},
		{
			name: "several targets not adopted",
			targets: []config.Target{
				{Name: "codex", Enabled: true},
				{Name: "claude", Enabled: true},
			},
			want:      "Space chooses where to adopt this skill.",
			selection: "choose adoption",
		},
		{
			name: "several targets adopted",
			targets: []config.Target{
				{Name: "codex", Enabled: true},
				{Name: "claude", Enabled: true},
			},
			adoptions: []publish.Adoption{{TargetName: "codex"}},
			want:      "Space changes which targets adopt this skill.",
			selection: "change adoption",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			model := New(context.Background(), Runtime{Host: config.Host{Targets: test.targets}})
			model.mode = modeDashboard
			model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
			model.adoptions = map[string][]publish.Adoption{"alpha": test.adoptions}
			if got := model.adoptionHint("alpha"); got != test.want {
				t.Fatalf("adoption hint = %q, want %q", got, test.want)
			}
			details := strings.Join(model.detailLines(100), "\n")
			if strings.Contains(details, keybinding("Space")) {
				t.Fatalf("adoption action remains in details: %q", details)
			}
			selection := model.renderSelectionHints()
			if !strings.Contains(selection, keybinding("Space")+" "+test.selection) {
				t.Fatalf("adoption action is missing from selection group: %q", selection)
			}
		})
	}
}

func TestUpdateHintDescribesSelectedSkillState(t *testing.T) {
	tests := []struct {
		name   string
		status ledger.SkillStatus
		want   string
	}{
		{
			name: "imported skill",
			status: ledger.SkillStatus{
				Name: "alpha", State: domain.StateOutdated, Ownership: domain.OwnershipImported,
				Source: &domain.Source{Kind: domain.SourceLocal},
			},
			want: "u updates this skill from its configured source.",
		},
		{
			name:   "native skill",
			status: ledger.SkillStatus{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
			want:   "u cannot update this skill because it has no configured source.",
		},
		{
			name: "diverged skill",
			status: ledger.SkillStatus{
				Name: "alpha", State: domain.StateDiverged, Ownership: domain.OwnershipImported,
				Source: &domain.Source{Kind: domain.SourceGit},
			},
			want: "A divergent skill cannot be updated; use o to overwrite it from its source, or c to copy it and make it your own.",
		},
		{
			name: "missing local source",
			status: ledger.SkillStatus{
				Name: "alpha", State: domain.StateUnavailable, Ownership: domain.OwnershipImported,
				Source: &domain.Source{Kind: domain.SourceLocal, SourceID: "missing", PackagePath: "alpha"},
			},
			want: "A skill with a missing source cannot be updated; restore its source, or use c to copy it and make it your own.",
		},
		{
			name: "unconfigured local source",
			status: ledger.SkillStatus{
				Name: "alpha", State: domain.StateUnbound, Ownership: domain.OwnershipImported,
				Source: &domain.Source{Kind: domain.SourceLocal, SourceID: "personal-skills", PackagePath: "alpha"},
			},
			want: "This local source is not configured on this machine; bind its source ID in the host config, or use c to copy it and make it your own.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := updateHint(test.status); got != test.want {
				t.Fatalf("update hint = %q, want %q", got, test.want)
			}
			model := New(context.Background(), Runtime{})
			model.mode = modeDashboard
			model.statuses = []ledger.SkillStatus{test.status}
			details := strings.Join(model.detailLines(140), "\n")
			if test.status.State == domain.StateDiverged || sourceCannotUpdate(test.status.State) {
				style := caution
				colorCode := "\x1b[33m"
				if test.status.State == domain.StateUnbound {
					style = muted
					colorCode = "\x1b[90m"
					if !strings.Contains(details, muted("unbound")) {
						t.Fatalf("unbound state is not muted in details: %q", details)
					}
					model.mode = modeSearch
					row := model.tableLines(1, 80)[0]
					state := pad("unbound", model.tableColumns(80).state)
					if !strings.Contains(row, muted(state)) || strings.Contains(row, caution(state)) {
						t.Fatalf("unbound state is not muted in table: %q", row)
					}
					model.mode = modeDashboard
					if row := model.tableLines(1, 80)[0]; strings.Contains(row, muted(state)) {
						t.Fatalf("selected state overrides selection foreground: %q", row)
					}
				}
				if !strings.Contains(details, style(test.want)) {
					t.Fatalf("update warning is missing from details: %q", details)
				}
				plain := ansi.Strip(details)
				if !strings.Contains(plain, test.want) {
					t.Fatalf("update warning is missing: %q", plain)
				}
				if strings.Contains(details, keybinding("u")) {
					t.Fatalf("unavailable update action remains in details: %q", details)
				}
				narrow := strings.Join(model.detailLines(36), "\n")
				if strings.Count(narrow, colorCode) < 2 {
					t.Fatalf("wrapped update explanation lacks expected color: %q", narrow)
				}
				selection := model.renderSelectionHints()
				if test.status.State == domain.StateDiverged {
					if !strings.Contains(selection, keybinding("o")+" overwrite") || strings.Contains(selection, keybinding("u")+" update") {
						t.Fatalf("diverged selection actions are incorrect: %q", selection)
					}
				} else if strings.Contains(selection, keybinding("u")) {
					t.Fatalf("unavailable selection group offers update: %q", selection)
				}
			} else {
				if strings.Contains(details, test.want) || strings.Contains(details, keybinding("u")) {
					t.Fatalf("update action remains in details: %q", details)
				}
				selection := model.renderSelectionHints()
				if test.status.Ownership == domain.OwnershipImported && !sourceCannotUpdate(test.status.State) {
					if !strings.Contains(selection, keybinding("u")+" update") {
						t.Fatalf("update action is missing from selection group: %q", selection)
					}
				} else if strings.Contains(selection, keybinding("u")) {
					t.Fatalf("native selection group offers update: %q", selection)
				}
			}
		})
	}
}

func TestMissingLocalSourceHasSpecificPresentation(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{
		Name:      "local-skill",
		State:     domain.StateUnavailable,
		Ownership: domain.OwnershipImported,
		Source: &domain.Source{
			Kind: domain.SourceLocal, SourceID: "personal-skills", PackagePath: "local-skill",
		},
		ResolvedSourcePath: "/Users/first/Developer/repos/local-skill",
	}}

	row := strings.Join(model.tableLines(1, 80), "\n")
	if !strings.Contains(row, "missing") || strings.Contains(row, "source missing") || strings.Contains(row, "unavailable") {
		t.Fatalf("local unavailable row is unclear: %q", row)
	}
	details := strings.Join(model.detailLines(80), "\n")
	for _, want := range []string{
		bold("State") + "      " + caution("source missing"),
		bold("Ledger copy") + "     available",
		bold(caution("Original source missing")),
		"/Users/first/Developer/repos/local-skill",
		"The ledger copy can still be used and adopted.",
		"Checking and updating require the original source.",
	} {
		if !strings.Contains(details, want) {
			t.Fatalf("missing-source details lack %q: %s", want, details)
		}
	}
	selection := model.renderSelectionHints()
	if strings.Contains(selection, keybinding("u")) {
		t.Fatalf("missing-source selection offers update: %q", selection)
	}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Text: "u"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "local-skill cannot be updated because its original source is missing" {
		t.Fatalf("missing-source update = mode %v message %q command %v", got.mode, got.message, command)
	}
}

func TestMissingLocalSourceUsesTerminalWarningColorOutsideSelection(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "selected", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{
			Name: "missing", State: domain.StateUnavailable, Ownership: domain.OwnershipImported,
			Source: &domain.Source{Kind: domain.SourceLocal, SourceID: "missing", PackagePath: "skill"},
		},
	}

	row := model.tableLines(2, 80)[1]
	if !strings.Contains(row, caution(pad("missing", model.tableColumns(80).state))) {
		t.Fatalf("missing local source does not use terminal caution color: %q", row)
	}
}

func TestDivergedAndOutdatedStatesUseTerminalCautionColor(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "selected", State: domain.StateCurrent, Ownership: domain.OwnershipImported},
		{Name: "diverged", State: domain.StateDiverged, Ownership: domain.OwnershipImported},
		{Name: "outdated", State: domain.StateOutdated, Ownership: domain.OwnershipImported},
	}

	rows := model.tableLines(3, 80)
	stateWidth := model.tableColumns(80).state
	if !strings.Contains(rows[1], caution(pad("diverged", stateWidth))) {
		t.Fatalf("diverged table state is not yellow: %q", rows[1])
	}
	if !strings.Contains(rows[2], caution(pad("outdated", stateWidth))) {
		t.Fatalf("outdated table state is not yellow: %q", rows[2])
	}

	model.cursor = 1
	divergedDetails := strings.Join(model.detailLines(80), "\n")
	if !strings.Contains(divergedDetails, bold("State")+"      "+caution("diverged")) {
		t.Fatalf("diverged details state is not yellow: %q", divergedDetails)
	}
	model.cursor = 2
	outdatedDetails := strings.Join(model.detailLines(80), "\n")
	if !strings.Contains(outdatedDetails, bold("State")+"      "+caution("outdated")) {
		t.Fatalf("outdated details state is not yellow: %q", outdatedDetails)
	}
}

func TestUnavailableGitSourceKeepsGeneralState(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{
		Name:      "git-skill",
		State:     domain.StateUnavailable,
		Ownership: domain.OwnershipImported,
		Source:    &domain.Source{Kind: domain.SourceGit, URL: "https://example.com/skills.git"},
	}}

	row := strings.Join(model.tableLines(1, 80), "\n")
	if !strings.Contains(row, "unavailable") || strings.Contains(row, "source missing") {
		t.Fatalf("Git unavailable row changed meaning: %q", row)
	}
	details := strings.Join(model.detailLines(80), "\n")
	plainDetails := ansi.Strip(details)
	if !strings.Contains(plainDetails, "State      unavailable") || strings.Contains(plainDetails, "Ledger copy     available") {
		t.Fatalf("Git unavailable details use local-source wording: %s", details)
	}
}

func TestMultipleTargetsOpenAdoptionPicker(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Path: "/codex", Enabled: true},
		{Name: "claude", Path: "/claude", Enabled: true},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeTargets || len(got.targets) != 2 {
		t.Fatalf("adoption picker not opened: mode=%v targets=%+v", got.mode, got.targets)
	}
	if got.targets[0].name != "codex" || got.targets[1].name != "claude" {
		t.Fatalf("adoption picker order = %q, %q; want configured order codex, claude", got.targets[0].name, got.targets[1].name)
	}
	for _, target := range got.targets {
		if target.selected {
			t.Fatalf("new adoption does not reflect its empty current selection: %+v", got.targets)
		}
	}
	view := ansi.Strip(got.View().Content)
	if strings.Contains(view, "✓ codex") || strings.Contains(view, "✓ claude") || !strings.Contains(view, "— codex") || !strings.Contains(view, "— claude") {
		t.Fatalf("new adoption picker does not render its empty current selection: %s", view)
	}
	if !strings.Contains(view, "Space toggle") || !strings.Contains(view, "Enter apply") || strings.Contains(view, "review") {
		t.Fatalf("picker hints are not contextual: %s", view)
	}
}

func TestAdoptionPickerUsesIndicatorsAndHighlightsSelection(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeTargets
	model.targetSkill = "alpha"
	model.targetCursor = 1
	model.targets = []targetChoice{
		{name: "codex", path: "/codex", selected: true},
		{name: "claude", path: "/claude"},
	}

	modal := model.renderTargetsModal(100).content
	plain := ansi.Strip(modal)
	if strings.Contains(plain, "[x]") || strings.Contains(plain, "[ ]") || !strings.Contains(plain, "✓ codex") || !strings.Contains(plain, "— claude") {
		t.Fatalf("picker does not use check and dash indicators: %s", plain)
	}
	if !strings.Contains(modal, success("✓")) {
		t.Fatalf("checked target indicator is not green: %q", modal)
	}
	selected := pad("› — claude       /claude", modalWidth(100, 88)-2)
	if !strings.Contains(modal, ansiStyleWithTerminalBackgroundForeground(selected, selectedRowBackground)) {
		t.Fatalf("active target does not use the skill-list row highlight: %q", modal)
	}
}

func TestDisabledAdoptionTargetReasonIsInlineAndWraps(t *testing.T) {
	const reason = "A skill with the same name already exists"
	model := New(context.Background(), Runtime{})
	model.mode = modeTargets
	model.targetSkill = "alpha"
	model.targets = []targetChoice{{
		name:           "blocked",
		path:           "/blocked",
		disabledReason: reason,
	}}

	wide := model.renderTargetsModal(100).content
	var targetLine string
	for _, line := range strings.Split(ansi.Strip(wide), "\n") {
		if strings.Contains(line, "— blocked") {
			targetLine = line
			break
		}
	}
	if !strings.Contains(targetLine, reason) || strings.Contains(targetLine, "/blocked") {
		t.Fatalf("disabled target does not replace its path with the warning: %q", targetLine)
	}
	if !strings.Contains(wide, warning(reason)) {
		t.Fatalf("inline disabled-target reason is not warning-colored: %q", wide)
	}

	narrowWidth := modalWidth(44, 88)
	narrowLines := strings.Split(ansi.Strip(model.renderTargetsModal(44).content), "\n")
	start, end := -1, -1
	for index, line := range narrowLines {
		if start < 0 && strings.Contains(line, "— blocked") {
			start = index
			continue
		}
		if start >= 0 && strings.Trim(line, "│ ") == "" {
			end = index
			break
		}
	}
	if start < 0 || end <= start+1 {
		t.Fatalf("disabled-target warning did not wrap: %q", narrowLines)
	}
	for _, line := range narrowLines[start:end] {
		if ansi.StringWidth(line) != narrowWidth {
			t.Fatalf("wrapped target line width = %d, want %d: %q", ansi.StringWidth(line), narrowWidth, line)
		}
	}
	wrappedText := strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(narrowLines[start:end], " "), "│", " ")), " ")
	if !strings.Contains(wrappedText, reason) {
		t.Fatalf("wrapped disabled-target reason is missing: %q", narrowLines[start:end])
	}
}

func TestAdoptionPickerDisablesTargetsWithSameNamedSkill(t *testing.T) {
	root := t.TempDir()
	blockedPath := filepath.Join(root, "blocked")
	availablePath := filepath.Join(root, "available")
	laterPath := filepath.Join(root, "later")
	if err := os.MkdirAll(filepath.Join(blockedPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "a-blocked", Path: blockedPath, Enabled: true},
		{Name: "b-available", Path: availablePath, Enabled: true},
		{Name: "c-available", Path: laterPath, Enabled: true},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeTargets || len(got.targets) != 3 {
		t.Fatalf("adoption picker not opened: mode=%v targets=%+v", got.mode, got.targets)
	}
	var blocked, available targetChoice
	for _, target := range got.targets {
		switch target.name {
		case "a-blocked":
			blocked = target
		case "b-available":
			available = target
		}
	}
	if blocked.disabledReason == "" || blocked.selected {
		t.Fatalf("existing skill target is not disabled: %+v", blocked)
	}
	if available.disabledReason != "" || available.selected {
		t.Fatalf("free target does not remain available and unselected: %+v", available)
	}
	view := ansi.Strip(got.View().Content)
	normalizedView := strings.Join(strings.Fields(strings.ReplaceAll(view, "│", " ")), " ")
	if !strings.Contains(normalizedView, "— a-blocked") || !strings.Contains(normalizedView, "A skill with the same name already exists") || strings.Contains(view, blockedPath) {
		t.Fatalf("disabled target and reason are not visible: %s", view)
	}
	if got.targets[got.targetCursor].name != "b-available" {
		t.Fatalf("initial cursor did not skip disabled target: %+v", got.targets[got.targetCursor])
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if got.targets[got.targetCursor].name != "c-available" {
		t.Fatalf("down navigation did not skip disabled target: %+v", got.targets[got.targetCursor])
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if got.targets[got.targetCursor].name != "b-available" {
		t.Fatalf("up navigation did not skip disabled target: %+v", got.targets[got.targetCursor])
	}

	got.targetCursor = 0
	got.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	if got.targets[got.targetCursor].selected {
		t.Fatalf("disabled target was selected: %+v", got.targets[got.targetCursor])
	}
}

func TestSingleTargetAdoptionExplainsSameNamedSkillCollision(t *testing.T) {
	root := t.TempDir()
	targetPath := filepath.Join(root, "target")
	if err := os.MkdirAll(filepath.Join(targetPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Path: targetPath, Enabled: true},
	}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard {
		t.Fatalf("blocked single-target adoption started: mode=%v command=%v", got.mode, command)
	}
	if got.message != "Cannot adopt alpha to codex: A skill with the same name already exists" {
		t.Fatalf("collision message = %q", got.message)
	}
}

func TestPlannedAdoptionAppliesWithoutConfirmation(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeBusy
	applied := false
	pending := &pendingOperation{
		name:            "Adopt alpha",
		adoptionSkill:   "alpha",
		adoptionTargets: []string{"codex"},
		plan:            domain.Plan{Actions: []domain.Action{{Kind: domain.ActionCreate, Skill: "alpha"}}},
		apply: func() error {
			applied = true
			return nil
		},
	}

	updated, command := model.Update(plannedMsg{pending: pending})
	got := updated.(*Model)
	if command == nil || got.mode != modeBusy || got.message != "Applying adoption…" {
		t.Fatalf("adoption did not proceed directly to apply: mode=%v message=%q command=%v", got.mode, got.message, command)
	}
	if applied {
		t.Fatal("adoption applied synchronously during update")
	}
	message := command()
	if !applied {
		t.Fatal("adoption apply command did not run")
	}
	if result, ok := message.(appliedMsg); !ok || result.err != nil || result.label != "Adopt alpha" {
		t.Fatalf("unexpected adoption apply result: %+v", message)
	}
}

func TestPlannedAdoptionWithErrorsShowsBlockedConfirmation(t *testing.T) {
	model := New(context.Background(), Runtime{})
	pending := &pendingOperation{
		name:          "Adopt alpha",
		adoptionSkill: "alpha",
		plan: domain.Plan{Diagnostics: []domain.Diagnostic{
			{
				Severity: domain.SeverityError,
				Skill:    "alpha",
				Message:  "target is blocked",
			},
		}},
	}

	updated, command := model.Update(plannedMsg{pending: pending})
	got := updated.(*Model)
	if command != nil || got.mode != modeConfirm || got.pending != pending || got.message != "Adoption is blocked" {
		t.Fatalf("blocked adoption should show its errors: mode=%v message=%q command=%v", got.mode, got.message, command)
	}
}

func TestSingleTargetAdoptionPlansOnlySelectedSkill(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	for _, name := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(ledgerPath, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ledgerPath, name, "SKILL.md"), []byte("# "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runtime := Runtime{
		Host:      config.Host{LedgerPath: ledgerPath, Targets: []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: filepath.Join(root, "state")},
	}
	model := New(context.Background(), runtime)
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "beta", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}
	_, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	if command == nil {
		t.Fatal("single-target adoption did not produce a plan command")
	}
	message := command()
	planned, ok := message.(plannedMsg)
	if !ok || planned.err != nil || planned.pending == nil {
		t.Fatalf("unexpected adoption plan: %+v", message)
	}
	if planned.pending.adoptionSkill != "alpha" || len(planned.pending.adoptionTargets) != 1 || planned.pending.adoptionTargets[0] != "codex" {
		t.Fatalf("adoption confirmation metadata = skill %q targets %v", planned.pending.adoptionSkill, planned.pending.adoptionTargets)
	}
	for _, action := range planned.pending.plan.Actions {
		if action.Skill == "beta" {
			t.Fatalf("single-skill adoption included beta: %+v", planned.pending.plan.Actions)
		}
	}
}

func TestDeleteKeyPlansSelectedSkill(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	if err := os.MkdirAll(ledgerPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err == nil {
		t.Fatal("write unexpectedly succeeded without skill directory")
	}
	if err := os.MkdirAll(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ledgerPath, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	model := New(context.Background(), Runtime{
		Host:      config.Host{LedgerPath: ledgerPath},
		Ledger:    ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir},
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'x', Text: "x"}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("delete did not start planning")
	}
	message := command()
	planned, ok := message.(plannedMsg)
	if !ok || planned.err != nil || planned.pending == nil || planned.pending.name != "Delete alpha" {
		t.Fatalf("unexpected delete plan message: %+v", message)
	}
	foundWarning := false
	for _, diagnostic := range planned.pending.plan.Diagnostics {
		foundWarning = foundWarning || diagnostic.Code == "remove_ledger_only_skill"
	}
	if !foundWarning {
		t.Fatalf("ledger-native deletion plan is missing source warning: %+v", planned.pending.plan.Diagnostics)
	}
}

func TestRemovingSkillWithMissingSourceUsesDestructiveConfirmation(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(filepath.Join(source, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir, LocalSources: []config.LocalSource{{ID: "test-source", Path: source}}}
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].State != domain.StateUnavailable {
		t.Fatalf("missing source status = %+v", statuses)
	}

	model := New(context.Background(), Runtime{
		Host:      config.Host{LedgerPath: ledgerPath},
		Ledger:    service,
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	})
	model.mode = modeDashboard
	model.width, model.height = 100, 30
	model.statuses = statuses
	model.adoptions = map[string][]publish.Adoption{}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'x', Text: "x"}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("missing-source removal did not start planning")
	}
	planned, ok := command().(plannedMsg)
	if !ok || planned.err != nil || planned.pending == nil {
		t.Fatalf("unexpected missing-source removal plan: %+v", planned)
	}
	if !hasDiagnostic(planned.pending.plan, diagnosticRemoveUnavailableSource) {
		t.Fatalf("missing-source warning absent: %+v", planned.pending.plan.Diagnostics)
	}
	model.mode = modeConfirm
	model.pending = planned.pending
	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: remove alpha",
		"Warning: The recorded original source is missing.",
		"Removing this skill may delete",
		"the only available copy.",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing-source confirmation lacks %q: %s", want, plain)
		}
	}
	if !strings.Contains(styled, "\x1b[31m┌─ Confirm: remove alpha ") {
		t.Fatalf("missing-source confirmation is not red: %q", styled)
	}
	if !strings.Contains(styled, warning("Warning: The recorded original source is missing. Removing this skill may delete")) {
		t.Fatalf("missing-source warning text is not red: %q", styled)
	}
}

func TestMarkedRemovalIncludesLedgerOnlyAndMissingSourceWarnings(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	nativePath := filepath.Join(ledgerPath, "native", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(nativePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nativePath, []byte("# Native\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source", "imported")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# Imported\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(root, "state")
	service := ledger.Service{LedgerPath: ledgerPath, StateDir: stateDir, LocalSources: []config.LocalSource{{ID: "test-source", Path: filepath.Dir(source)}}}
	importPlan, err := service.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ApplyImport(context.Background(), importPlan, true); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "source")); err != nil {
		t.Fatal(err)
	}
	statuses, err := service.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	model := New(context.Background(), Runtime{
		Host:      config.Host{LedgerPath: ledgerPath},
		Ledger:    service,
		Publisher: publish.Service{LedgerPath: ledgerPath, StateDir: stateDir},
	})
	model.mode = modeDashboard
	model.statuses = statuses
	model.adoptions = map[string][]publish.Adoption{}
	model.markedSkills = map[string]bool{"native": true, "imported": true}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'x', Text: "x"}))
	if command == nil || updated.(*Model).mode != modeBusy {
		t.Fatal("marked removal did not start planning")
	}
	planned := command().(plannedMsg)
	if planned.err != nil || planned.pending == nil || len(planned.pending.removalSkills) != 2 {
		t.Fatalf("unexpected marked removal plan: %+v", planned)
	}
	if !hasSkillDiagnostic(planned.pending.plan, "remove_ledger_only_skill", "native") {
		t.Fatalf("batch plan omitted the ledger-only warning: %+v", planned.pending.plan.Diagnostics)
	}
	if !hasSkillDiagnostic(planned.pending.plan, diagnosticRemoveUnavailableSource, "imported") {
		t.Fatalf("batch plan omitted the missing-source warning: %+v", planned.pending.plan.Diagnostics)
	}

	model.mode = modeConfirm
	model.pending = planned.pending
	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: remove 2 skills",
		"• imported",
		"• native",
		"Warning: imported — The recorded original source is missing.",
		"Warning: native — No external source is recorded.",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("batch removal confirmation lacks %q: %s", want, plain)
		}
	}
	if !strings.Contains(styled, "\x1b[31m┌─ Confirm: remove 2 skills ") {
		t.Fatalf("batch removal warning border is not red: %q", styled)
	}
}

func TestNarrowDashboardRendersSearchFiltersAndDetails(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{LedgerPath: "/ledger"}})
	model.mode = modeDashboard
	model.width = 60
	model.height = 24
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	styledView := model.View().Content
	if !strings.Contains(styledView, muted("Search skills…")) {
		t.Fatalf("search placeholder is not muted: %q", styledView)
	}
	view := ansi.Strip(styledView)
	for _, want := range []string{"Skill-ledger", "Search", "Filters", "Skills", "Details"} {
		if !strings.Contains(view, want) {
			t.Fatalf("narrow view missing %q: %s", want, view)
		}
	}
	for _, redundant := range []string{"/ search", "t state", "s source", "a adopted"} {
		if strings.Contains(view, redundant) {
			t.Fatalf("dashboard still shows redundant bottom hint %q: %s", redundant, view)
		}
	}
	for _, redundant := range []string{"Space adopt selected", "Esc clear"} {
		if strings.Contains(view, redundant) {
			t.Fatalf("dashboard still shows redundant bottom hint %q: %s", redundant, view)
		}
	}
	if !strings.Contains(view, " update all\n\n\nChecking upstream sources…") {
		t.Fatalf("dashboard does not leave two blank rows before its status message: %s", view)
	}
	lines := strings.Split(ansi.Strip(model.renderDashboard()), "\n")
	footer := strings.Join(lines[len(lines)-4:], "\n")
	for _, group := range []string{"Navigation:", "Selection :", "Import    :", "Commands  :"} {
		if !strings.Contains(footer, group) {
			t.Fatalf("dashboard footer is missing %q: %s", group, footer)
		}
	}
	if !strings.Contains(footer, "x delete") {
		t.Fatalf("selection group does not show the contextual delete action: %s", footer)
	}
	if strings.Contains(footer, "o overwrite") {
		t.Fatalf("dashboard footer shows overwrite for a native skill: %s", footer)
	}
	if !strings.Contains(footer, "? help") {
		t.Fatalf("dashboard footer does not advertise help: %s", footer)
	}
	if strings.Contains(footer, "u selected") {
		t.Fatalf("dashboard footer redundantly shows the selected-skill update hint: %s", footer)
	}
	if !strings.Contains(footer, "U update all") {
		t.Fatalf("dashboard footer does not show the all-skills update hint: %s", footer)
	}
	var selectionLine, commandsLine string
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "Selection :"):
			selectionLine = line
		case strings.HasPrefix(line, "Commands  :"):
			commandsLine = line
		}
	}
	if strings.Contains(selectionLine, "M mark all") || !strings.Contains(commandsLine, "M mark all") {
		t.Fatalf("mark-all hint is not in the commands group: selection=%q commands=%q", selectionLine, commandsLine)
	}
	if strings.Contains(footer, "repair") {
		t.Fatalf("dashboard footer shows repair while adoptions are aligned: %s", footer)
	}
	model.repairNeeded = true
	repairFooter := ansi.Strip(model.renderDashboard())
	if !strings.Contains(repairFooter, "Ctrl+R repair") {
		t.Fatalf("dashboard footer hides a needed repair: %s", repairFooter)
	}
	styledFooterLines := strings.Split(model.renderDashboard(), "\n")
	styledFooter := strings.Join(styledFooterLines[len(styledFooterLines)-4:], "\n")
	for _, group := range []string{"Navigation:", "Selection :", "Import    :", "Commands  :"} {
		if !strings.Contains(styledFooter, muted(group)) {
			t.Fatalf("dashboard footer group is not muted: %q", group)
		}
	}
	model.statuses[0].State = domain.StateDiverged
	model.statuses[0].Ownership = domain.OwnershipImported
	model.statuses[0].Source = &domain.Source{Kind: domain.SourceLocal}
	divergedDashboard := model.renderDashboard()
	if !strings.Contains(divergedDashboard, keybinding("o")+" overwrite") {
		t.Fatalf("diverged skill does not show overwrite in color 4: %q", divergedDashboard)
	}
	commandLine := ""
	for _, line := range strings.Split(ansi.Strip(divergedDashboard), "\n") {
		if strings.HasPrefix(line, "Commands  :") {
			commandLine = line
			break
		}
	}
	if strings.Contains(commandLine, "overwrite") {
		t.Fatalf("commands group still contains the contextual overwrite action: %q", commandLine)
	}
	details := strings.Join(model.detailLines(60), "\n")
	if strings.Contains(details, keybinding("o")) || !strings.Contains(ansi.Strip(details), "A divergent skill cannot be updated") || !strings.Contains(details, "\x1b[33m") {
		t.Fatalf("diverged details do not retain only the yellow update warning: %q", details)
	}
}

func TestTableUsesBorderLegends(t *testing.T) {
	rendered := tableBox([]string{"› alpha"}, 90, 5, 6, 6, true, calculateTableColumns(88, 12), 0, false)
	lines := strings.Split(rendered, "\n")
	for _, legend := range []string{"Name", "Description", "State", "Source", "Adopted"} {
		if !strings.Contains(lines[0], legend) {
			t.Fatalf("top border missing %q: %s", legend, lines[0])
		}
	}
	if strings.Index(lines[0], "Adopted") < strings.Index(lines[0], "Source") {
		t.Fatalf("adopted header is not the last column: %s", lines[0])
	}
	if !strings.HasSuffix(lines[len(lines)-1], " Skills 6/6 ┘") {
		t.Fatalf("count is not a bottom-right legend: %s", lines[len(lines)-1])
	}
	if strings.Contains(lines[1], "name") {
		t.Fatalf("table still has a separate header row: %s", lines[1])
	}
	selected := ansiStyleWithTerminalBackgroundForeground(pad("› alpha", 88), 4)
	if lines[1] != "│"+selected+scrollbarThumb(false) {
		t.Fatalf("selected row does not use background 4 and the terminal background as its foreground: %q", lines[1])
	}
	if !strings.Contains(lines[1], "\x1b[1;34;49;7m") {
		t.Fatalf("selected row is not bold: %q", lines[1])
	}
}

func TestDescriptionColumnAbsorbsWidthBeforeOtherColumns(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{
		Name:        "alpha",
		Description: "This description is deliberately long so that it must be truncated.",
		State:       domain.StateNative,
		Ownership:   domain.OwnershipNative,
	}}

	wide := model.tableColumns(100)
	medium := model.tableColumns(70)
	narrow := model.tableColumns(54)
	if wide.name != medium.name || medium.description <= 0 || medium.description >= wide.description {
		t.Fatalf("description did not absorb reduced width first: wide=%+v medium=%+v", wide, medium)
	}
	if narrow.description != 0 {
		t.Fatalf("description column should disappear before fixed columns shrink: %+v", narrow)
	}
	mediumRow := strings.Join(model.tableLines(1, 70), "\n")
	if !strings.Contains(mediumRow, "This description") || !strings.Contains(mediumRow, "…") {
		t.Fatalf("description is not shown with truncation: %q", mediumRow)
	}
	narrowRow := strings.Join(model.tableLines(1, 54), "\n")
	if strings.Contains(narrowRow, "This description") || !strings.Contains(narrowRow, "native") || !strings.Contains(narrowRow, "ledger") {
		t.Fatalf("narrow row did not prioritize non-description columns: %q", narrowRow)
	}
	details := strings.Join(strings.Fields(ansi.Strip(strings.Join(model.detailLines(28), "\n"))), " ")
	if !strings.Contains(details, "Description This description is deliberately long so that it must be truncated.") {
		t.Fatalf("details do not contain the full wrapped description: %q", details)
	}
}

func TestStateColumnUsesLongestRenderedState(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", State: domain.StateCurrent, Source: &domain.Source{Kind: domain.SourceLocal}},
		{Name: "beta", State: domain.StateNative},
	}

	columns := model.tableColumns(80)
	if columns.state != len("current") {
		t.Fatalf("state width = %d, want %d", columns.state, len("current"))
	}
	row := ansi.Strip(model.tableLines(2, 80)[0])
	if !strings.Contains(row, "current  local") {
		t.Fatalf("state and source retain excess spacing: %q", row)
	}

	model.statuses = append(model.statuses, ledger.SkillStatus{
		Name: "gamma", State: domain.StateUnavailable, Source: &domain.Source{Kind: domain.SourceGit},
	})
	columns = model.tableColumns(80)
	if columns.state != len("unavailable") {
		t.Fatalf("long state width = %d, want %d", columns.state, len("unavailable"))
	}
	if row := ansi.Strip(model.tableLines(3, 80)[2]); !strings.Contains(row, "unavailable  git") {
		t.Fatalf("long state was truncated: %q", row)
	}
}

func TestDetailsHeadingsAreBold(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{
		Name:        "alpha",
		Description: "A useful skill.",
		State:       domain.StateNative,
		Ownership:   domain.OwnershipNative,
		LocalHash:   "1234567890abcdef",
		Diagnostics: []domain.Diagnostic{{Severity: domain.SeverityWarning, Message: "example"}},
	}}

	details := strings.Join(model.detailLines(80), "\n")
	for _, heading := range []string{"alpha", "Description", "State", "Source", "Ownership", "Content hash", "Adopted locations", "Diagnostics"} {
		if !strings.Contains(details, bold(heading)) {
			t.Fatalf("details heading %q is not bold: %q", heading, details)
		}
	}
}

func TestDetailsShowLicenseFilesAndRenderMarkdown(t *testing.T) {
	ledgerPath := t.TempDir()
	skillPath := filepath.Join(ledgerPath, "alpha")
	attachedPath := filepath.Join(skillPath, packagefs.NoticeDir, "skills")
	if err := os.MkdirAll(attachedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		filepath.Join(skillPath, "LICENSE"):      "MIT License\nCopyright 2026 Example\n",
		filepath.Join(attachedPath, "NOTICE.md"): "# Upstream notice\n\n**Permission granted**\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	model := New(context.Background(), Runtime{Host: config.Host{LedgerPath: ledgerPath}})
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative}}
	lines := model.detailLines(50)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	for _, text := range []string{"License", "LICENSE\nMIT License", "NOTICE.md\nUpstream notice", "Permission granted"} {
		if !strings.Contains(plain, text) {
			t.Fatalf("license details lack %q: %s", text, plain)
		}
	}
	if strings.Contains(plain, packagefs.NoticeDir) {
		t.Fatalf("license details expose the storage path: %s", plain)
	}
	if !strings.Contains(strings.Join(lines, "\n"), bold("Upstream notice")) {
		t.Fatalf("Markdown notice heading was not rendered: %q", lines)
	}
}

func TestMissingLicenseWarningIsYellowInImportAndDetails(t *testing.T) {
	message := packagefs.MissingLicenseMessage
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.pending = &pendingOperation{name: "import", plan: domain.Plan{
		Actions: []domain.Action{{Kind: domain.ActionCreate, Skill: "alpha"}},
		Diagnostics: []domain.Diagnostic{{
			Code: "license_file_missing", Severity: domain.SeverityWarning, Skill: "alpha", Message: message,
		}},
	}}
	if got := model.renderConfirmModal(100).content; !strings.Contains(got, caution("alpha — "+message)) {
		t.Fatalf("import warning is not yellow: %q", got)
	}

	ledgerPath := t.TempDir()
	if err := os.Mkdir(filepath.Join(ledgerPath, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	model = New(context.Background(), Runtime{Host: config.Host{LedgerPath: ledgerPath}})
	model.statuses = []ledger.SkillStatus{{Name: "alpha", Ownership: domain.OwnershipImported}}
	if got := strings.Join(model.detailLines(100), "\n"); !strings.Contains(got, caution(message)) {
		t.Fatalf("details warning is not yellow: %q", got)
	}
	model.statuses[0].Ownership = domain.OwnershipNative
	if got := strings.Join(model.detailLines(100), "\n"); strings.Contains(got, message) {
		t.Fatalf("native skill received import warning: %q", got)
	}
}

func TestWrappedDiagnosticsKeepSeverityColor(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{
		Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative,
		Diagnostics: []domain.Diagnostic{{
			Severity: domain.SeverityWarning,
			Message:  `local source "selvbetjening-tricks-edited" is not configured on this host`,
		}},
	}}

	foundWarning := false
	foundContinuation := false
	for _, line := range model.detailLines(42) {
		plain := ansi.Strip(line)
		if strings.HasPrefix(plain, "warning:") {
			foundWarning = true
		} else if foundWarning && plain != "" {
			foundContinuation = true
		} else if foundWarning {
			break
		}
		if foundWarning && plain != "" && !strings.HasPrefix(line, "\x1b[33m") {
			t.Fatalf("wrapped warning line is not yellow: %q", line)
		}
	}
	if !foundWarning || !foundContinuation {
		t.Fatalf("diagnostic did not wrap as expected: %q", strings.Join(model.detailLines(42), "\n"))
	}
}

func TestEnterFocusesDetailsAndEscapeReturnsToSkills(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.width, model.height = 120, 24
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", Description: strings.Repeat("A long description that needs scrolling. ", 20), State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "beta", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "gamma", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}

	initial := model.renderDashboard()
	panelTop := findRenderedLine(initial, "Details")
	if !strings.HasPrefix(panelTop, "\x1b[34m┌") || strings.Contains(panelTop, "\x1b[34m┌─ Details") {
		t.Fatalf("skills pane is not the only initially focused border: %q", panelTop)
	}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	got := updated.(*Model)
	if command != nil || got.dashboardPane != paneDetails {
		t.Fatalf("Enter did not focus details: pane=%v command=%v", got.dashboardPane, command)
	}
	panelTop = findRenderedLine(got.renderDashboard(), "Details")
	if strings.HasPrefix(panelTop, "\x1b[34m┌") || !strings.Contains(panelTop, "\x1b[34m┌─ Details") {
		t.Fatalf("details pane is not focused after Enter: %q", panelTop)
	}

	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if got.detailOffset != 1 || got.cursor != 0 {
		t.Fatalf("details down = offset %d cursor %d, want 1 and 0", got.detailOffset, got.cursor)
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if got.dashboardPane != paneSkills {
		t.Fatalf("Esc did not return to the skill list: pane=%v", got.dashboardPane)
	}

	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if !got.markedSkills["alpha"] || len(got.markedSkills) != 1 || got.cursor != 1 {
		t.Fatalf("Tab did not mark and advance in the skill list: cursor=%d marks=%+v", got.cursor, got.markedSkills)
	}
	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got.dashboardPane != paneDetails {
		t.Fatalf("Enter did not restore details focus: pane=%v", got.dashboardPane)
	}
	marksBefore := len(got.markedSkills)
	cursorBefore := got.cursor
	got.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if len(got.markedSkills) != marksBefore || got.cursor != cursorBefore {
		t.Fatalf("Tab changed marks while details were focused: cursor=%d marks=%+v", got.cursor, got.markedSkills)
	}
	if strings.Contains(got.renderSelectionHints(), keybinding("Tab")) {
		t.Fatalf("details-focused selection hints still advertise Tab marking: %q", got.renderSelectionHints())
	}
}

func TestSearchComposerUsesFocusedBorder(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.width, model.height = 100, 24
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}

	updated, _ := model.Update(tea.KeyPressMsg(tea.Key{Code: '/', Text: "/"}))
	view := updated.(*Model).renderDashboard()
	searchTop := findRenderedLine(view, "Search")
	if !strings.HasPrefix(searchTop, "\x1b[34m┌─ Search") {
		t.Fatalf("search composer border is not terminal color 4: %q", searchTop)
	}
	if strings.Contains(view, "\x1b[1;34;49;7m") {
		t.Fatalf("skill row remains highlighted while search is focused: %q", view)
	}
}

func TestSearchPromptAlignsWithNameColumn(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.width, model.height = 100, 24
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}

	lines := strings.Split(ansi.Strip(model.renderDashboard()), "\n")
	searchLine := findRenderedLine(strings.Join(lines, "\n"), "/ Search skills…")
	skillLine := findRenderedLine(strings.Join(lines, "\n"), "alpha")
	searchIndex, skillIndex := strings.Index(searchLine, "/"), strings.Index(skillLine, "alpha")
	if searchLine == "" || skillLine == "" || searchIndex < 0 || skillIndex < 0 || ansi.StringWidth(searchLine[:searchIndex]) != ansi.StringWidth(skillLine[:skillIndex]) {
		t.Fatalf("search prompt and name column are not aligned:\n%s\n%s", searchLine, skillLine)
	}
}

func TestScrollBoxThumbTracksViewport(t *testing.T) {
	lines := []string{"one", "two", "three", "four", "five", "six", "seven", "eight"}
	top := strings.Split(scrollBox("details", visibleLines(lines, 0, 4), 24, 6, len(lines), 0, false), "\n")
	bottomOffset := maximumScrollOffset(len(lines), 4)
	bottom := strings.Split(scrollBox("details", visibleLines(lines, bottomOffset, 4), 24, 6, len(lines), bottomOffset, false), "\n")
	if !strings.HasSuffix(top[1], scrollbarThumb(false)) || strings.HasSuffix(top[4], scrollbarThumb(false)) {
		t.Fatalf("top scrollbar thumb is misplaced: %q", top)
	}
	if strings.HasSuffix(bottom[1], scrollbarThumb(false)) || !strings.HasSuffix(bottom[4], scrollbarThumb(false)) {
		t.Fatalf("bottom scrollbar thumb is misplaced: %q", bottom)
	}
	if strings.Contains(strings.Join(top, ""), "█") || strings.Contains(strings.Join(top, ""), "▐") {
		t.Fatalf("scrollbar still uses a block-width thumb: %q", top)
	}
}

func findRenderedLine(rendered, plainText string) string {
	for _, line := range strings.Split(rendered, "\n") {
		if strings.Contains(ansi.Strip(line), plainText) {
			return line
		}
	}
	return ""
}

func TestTableDoesNotHighlightSelectionWhileComposerHasFocus(t *testing.T) {
	rendered := tableBox([]string{"› alpha"}, 66, 5, 1, 1, false, calculateTableColumns(64, 12), 0, false)
	row := strings.Split(rendered, "\n")[1]
	if strings.Contains(row, "\x1b[") {
		t.Fatalf("unfocused selection row is styled: %q", row)
	}
	if row != "│"+pad("› alpha", 64)+"│" {
		t.Fatalf("unfocused selection row changed unexpectedly: %q", row)
	}
}

func TestActionScreensRenderAsModalsOverDimmedDashboard(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*Model)
		want    []string
	}{
		{
			name: "local import",
			prepare: func(model *Model) {
				model.mode = modeInput
				model.fields = []field{{}}
			},
			want: []string{"Import from local path:", "Type for suggestions", "Tab reopen", "Esc cancel"},
		},
		{
			name: "adoption targets",
			prepare: func(model *Model) {
				model.mode = modeTargets
				model.targetSkill = "alpha"
				model.targets = []targetChoice{{name: "codex", path: "/tmp/codex", selected: true}}
			},
			want: []string{"Adopt: alpha", "codex", "Space toggle", "Esc cancel"},
		},
		{
			name: "operation confirmation",
			prepare: func(model *Model) {
				model.mode = modeConfirm
				model.pending = &pendingOperation{
					name: "update",
					plan: domain.Plan{Actions: []domain.Action{{Kind: domain.ActionUpdate, Skill: "alpha"}}},
				}
			},
			want: []string{"Confirm: update", "update alpha", "Enter/y apply", "n/Esc cancel"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			model := New(context.Background(), Runtime{Host: config.Host{LedgerPath: "/ledger"}})
			model.width, model.height = 100, 30
			model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
			model.adoptions = map[string][]publish.Adoption{}
			test.prepare(model)

			styled := model.View().Content
			plain := ansi.Strip(styled)
			for _, background := range []string{"Skill-ledger", "Search", "Filters"} {
				if !strings.Contains(plain, background) {
					t.Fatalf("modal replaced dashboard background %q: %s", background, plain)
				}
			}
			for _, want := range test.want {
				if !strings.Contains(plain, want) {
					t.Fatalf("modal missing %q: %s", want, plain)
				}
			}
			if !strings.Contains(styled, backdropDim) {
				t.Fatalf("modal does not dim its dashboard backdrop: %q", styled)
			}
			if !strings.Contains(styled, "\x1b[34m┌") || !strings.Contains(styled, "\x1b[34m│") {
				t.Fatalf("modal border does not use terminal color 4: %q", styled)
			}
			if strings.Contains(styled, "\x1b[1;34;49;7m› alpha") {
				t.Fatalf("dashboard selection remains highlighted behind modal: %q", styled)
			}
		})
	}
}

func TestQuestionMarkOpensContextAwareHelpModal(t *testing.T) {
	model := New(context.Background(), Runtime{
		Host: config.Host{
			LedgerPath: "/ledger",
			Targets:    []config.Target{{Name: "codex", Path: "/tmp/codex", Enabled: true}},
		},
	})
	model.mode = modeDashboard
	model.width, model.height = 100, 30
	model.statuses = []ledger.SkillStatus{{
		Name:      "alpha",
		State:     domain.StateDiverged,
		Ownership: domain.OwnershipImported,
		Source:    &domain.Source{Kind: domain.SourceLocal},
	}}
	model.adoptions = map[string][]publish.Adoption{}
	model.repairNeeded = true

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: '?', Text: "?"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeHelp {
		t.Fatalf("? did not open help: mode=%v command=%v", got.mode, command)
	}

	styled := got.View().Content
	got.Update(tea.KeyPressMsg(tea.Key{Code: 'G', Text: "G"}))
	styled += "\n" + got.View().Content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"help", "Navigation", "Filter & search", "Mark skills", "Selected skill", "Import", "Commands", "General",
		"Move half a page up or down.",
		"Adopts this skill to codex.",
		"Remove the selected skill from the ledger and adopted targets.",
		"Replace the selected skill from its source, discarding ledger",
		"changes.",
		"Repair adopted links that differ from configured targets.",
		"?/Esc/q close",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("help modal missing %q: %s", want, plain)
		}
	}
	for _, binding := range []string{"Ctrl+U/Ctrl+D", "/", "a", "Tab", "M", "v", "Space", "c", "x", "o", "l", "e", "r", "u", "U", "R"} {
		if !strings.Contains(styled, keybinding(binding)) {
			t.Fatalf("help binding %q does not use terminal color 4: %q", binding, styled)
		}
	}
	for _, heading := range []string{"Navigation", "Filter & search", "Mark skills", "Selected skill", "Import", "Commands", "General"} {
		if !strings.Contains(styled, bold(heading)) || strings.Contains(styled, keybinding(heading)) {
			t.Fatalf("help heading %q is not bold default text: %q", heading, styled)
		}
	}
	if !strings.Contains(got.View().Content, keybinding("?")) {
		t.Fatalf("scrolled help does not show ? in terminal color 4: %q", got.View().Content)
	}
	if !strings.Contains(styled, backdropDim) {
		t.Fatalf("help modal does not dim its backdrop: %q", styled)
	}
	if strings.Contains(styled, "\x1b[1;34;49;7m") {
		t.Fatalf("dashboard selection remains highlighted behind help: %q", styled)
	}

	got.Update(tea.KeyPressMsg(tea.Key{Code: '?', Text: "?"}))
	if got.mode != modeDashboard {
		t.Fatalf("? did not close help: mode=%v", got.mode)
	}
}

func TestHelpAlwaysDocumentsRepair(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeHelp
	model.width, model.height = 100, 40
	model.repairNeeded = false

	help := model.renderHelpModal(model.width).content
	plain := ansi.Strip(help)
	if !strings.Contains(help, keybinding("R")) || !strings.Contains(plain, "Repair adopted links that differ from configured targets.") {
		t.Fatalf("help does not document repair: %q", help)
	}
}

func TestHelpModalScrollsOnShortTerminals(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeHelp
	model.width, model.height = 60, 16
	model.adoptions = map[string][]publish.Adoption{}

	first := ansi.Strip(model.renderHelpModal(model.width).content)
	if lines := strings.Count(first, "\n") + 1; lines > model.height {
		t.Fatalf("short help modal has %d lines for a %d-row terminal:\n%s", lines, model.height, first)
	}
	if !strings.Contains(first, "help 1–") || !strings.Contains(first, "↑/↓ scroll") {
		t.Fatalf("short help modal does not show its scroll state: %s", first)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'G', Text: "G"}))
	last := ansi.Strip(model.renderHelpModal(model.width).content)
	if model.helpOffset == 0 || first == last || !strings.Contains(last, "General") {
		t.Fatalf("G did not scroll help to the final page: offset=%d\n%s", model.helpOffset, last)
	}
}

func TestVOpensScrollableRichSkillDocument(t *testing.T) {
	root := t.TempDir()
	ledgerPath := filepath.Join(root, "ledger")
	skillPath := filepath.Join(ledgerPath, "alpha")
	if err := os.MkdirAll(skillPath, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: alpha\ndescription: Reads things.\n---\n# Alpha reader\n\n" +
		"Use **bold**, *emphasis*, `code`, and [docs](https://example.com).\n\n" + strings.Repeat("- A useful item\n", 24)
	if err := os.WriteFile(filepath.Join(skillPath, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	model := New(context.Background(), Runtime{Host: config.Host{LedgerPath: ledgerPath}})
	model.mode = modeDashboard
	model.width, model.height = 80, 16
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateNative}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'v', Text: "v"}))
	got := updated.(*Model)
	if command == nil || got.mode != modeBusy {
		t.Fatalf("v did not start loading the selected document: mode=%v command=%v", got.mode, command)
	}
	updated, command = got.Update(command())
	got = updated.(*Model)
	if command != nil || got.mode != modeSkillDocument {
		t.Fatalf("document did not open: mode=%v command=%v error=%v", got.mode, command, got.err)
	}

	styled := got.View().Content
	plain := ansi.Strip(styled)
	for _, want := range []string{"alpha — SKILL.md", "Metadata", "---", "name: alpha", "Alpha reader", "https://example.com", "v/Esc/q"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("document popup is missing %q:\n%s", want, plain)
		}
	}
	for _, sequence := range []string{"\x1b[1m", "\x1b[3m", "\x1b[4m", "\x1b[36m", scrollbarThumb(true)} {
		if !strings.Contains(styled, sequence) {
			t.Fatalf("document popup is missing rich style %q: %q", sequence, styled)
		}
	}
	if lines := strings.Count(got.renderSkillDocumentModal(got.width).content, "\n") + 1; lines != got.skillDocumentModalHeight() {
		t.Fatalf("document popup height = %d, want %d", lines, got.skillDocumentModalHeight())
	}

	got.Update(tea.KeyPressMsg(tea.Key{Code: 'G', Text: "G"}))
	if got.skillDocumentOffset == 0 || got.skillDocumentOffset != got.maxSkillDocumentOffset() {
		t.Fatalf("G did not reach the bottom: offset=%d max=%d", got.skillDocumentOffset, got.maxSkillDocumentOffset())
	}
	bottom := got.View().Content
	if bottom == styled {
		t.Fatal("scrolling to the bottom did not change the document viewport")
	}
	if !strings.Contains(ansi.Strip(bottom), "A useful item") {
		t.Fatalf("bottom viewport does not contain the document's final list items: %s", ansi.Strip(bottom))
	}

	updated, command = got.Update(tea.KeyPressMsg(tea.Key{Code: 'q', Text: "q"}))
	got = updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.skillDocumentSource != "" {
		t.Fatalf("q did not close the document without quitting: mode=%v command=%v source=%q", got.mode, command, got.skillDocumentSource)
	}
}

func TestSkillDocumentReflowsOnResizeAndShortContentHasNoScrollbar(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeSkillDocument
	model.width, model.height = 100, 30
	model.skillDocumentName = "alpha"
	model.skillDocumentSource = "# Alpha\n\nA deliberately long paragraph that should wrap differently when the terminal becomes narrower."
	model.renderSkillDocument()
	wideLines := len(model.skillDocumentLines)

	model.Update(tea.WindowSizeMsg{Width: 50, Height: 16})
	if len(model.skillDocumentLines) <= wideLines {
		t.Fatalf("document did not reflow after resize: wide=%d narrow=%d", wideLines, len(model.skillDocumentLines))
	}
	modal := model.renderSkillDocumentModal(model.width).content
	for _, line := range strings.Split(modal, "\n") {
		if width := ansi.StringWidth(line); width != skillDocumentModalWidth(model.width) {
			t.Fatalf("resized modal line width = %d, want %d: %q", width, skillDocumentModalWidth(model.width), line)
		}
	}
	if strings.Contains(modal, scrollbarThumb(true)) {
		t.Fatalf("short resized document unexpectedly has a scrollbar: %q", modal)
	}
}

func TestSkillDocumentReadFailureReturnsToDashboard(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{LedgerPath: t.TempDir()}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "missing", State: domain.StateConflicted}}

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'v', Text: "v"}))
	if command == nil {
		t.Fatal("v did not start a document read")
	}
	updated, command = updated.(*Model).Update(command())
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.err == nil || got.message != "Could not open missing/SKILL.md" {
		t.Fatalf("read failure was not reported safely: mode=%v command=%v error=%v message=%q", got.mode, command, got.err, got.message)
	}
}

func TestSkillDocumentRequiresASelection(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statusesLoaded = true

	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'v', Text: "v"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "No skill selected" {
		t.Fatalf("v without a selection was not handled in place: mode=%v command=%v message=%q", got.mode, command, got.message)
	}
}

func TestImportCursorIsPositionedInsideModal(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.width, model.height = 100, 30
	model.fields = []field{{value: "abcd", cursor: 2}}

	modal, ok := model.renderModal(model.width)
	if !ok {
		t.Fatal("input modal was not rendered")
	}
	plain := ansi.Strip(modal.content)
	if !strings.Contains(plain, "Import from local path:") || !strings.Contains(plain, "> abcd") || strings.Contains(plain, "> Local skill path:") {
		t.Fatalf("local import prompt is not rendered solely as the modal legend: %s", plain)
	}
	if modal.cursorX != 5 {
		t.Fatalf("cursor x = %d, want 5 after the prompt marker and two input characters", modal.cursorX)
	}
	_, left, top := overlayModal(model.renderDashboard(), modal.content, model.width, model.height)
	view := model.View()
	if view.Cursor == nil {
		t.Fatal("input modal cursor is not visible")
	}
	if view.Cursor.X != left+modal.cursorX || view.Cursor.Y != top+modal.cursorY {
		t.Fatalf("cursor = (%d,%d), want (%d,%d)", view.Cursor.X, view.Cursor.Y, left+modal.cursorX, top+modal.cursorY)
	}
}

func TestLedgerOnlyDeletionConfirmationUsesRedBorderAndLabel(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.width, model.height = 100, 30
	model.pending = &pendingOperation{
		name: "Delete alpha",
		plan: domain.Plan{
			Actions: []domain.Action{{
				Kind: domain.ActionRemove, Skill: "alpha", Target: "/ledger/alpha", Detail: "remove package from ledger",
			}},
			Diagnostics: []domain.Diagnostic{{
				Code:     "remove_ledger_only_skill",
				Severity: domain.SeverityWarning,
				Skill:    "alpha",
				Message:  "the ledger is the only source for this skill",
			}},
		},
	}

	styled := model.View().Content
	if !strings.Contains(styled, "\x1b[31m┌─ Confirm: delete alpha ") {
		t.Fatalf("ledger-only delete label is not red: %q", styled)
	}
	if !strings.Contains(styled, "\x1b[31m│") || !strings.Contains(styled, "\x1b[31m└") {
		t.Fatalf("ledger-only delete border is not red: %q", styled)
	}
}

func TestDivergedSkillRemovalUsesDestructiveConfirmation(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.width, model.height = 100, 30
	model.pending = &pendingOperation{
		name:          "Delete alpha",
		removalSkills: []string{"alpha"},
		plan: domain.Plan{
			Actions: []domain.Action{{
				Kind: domain.ActionRemove, Skill: "alpha", Target: "/ledger/alpha", Detail: "remove package from ledger",
			}},
			Diagnostics: []domain.Diagnostic{{
				Code:     ledger.DiagnosticRemoveDiverged,
				Severity: domain.SeverityWarning,
				Skill:    "alpha",
				Message:  "skill has diverged from its source; removing it may delete the only available copy of its local changes",
			}},
		},
	}

	styled := model.View().Content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: remove alpha",
		"Warning: skill has diverged from its source;",
		"removing it may delete the only",
		"available copy of its local changes",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("diverged removal confirmation lacks %q: %s", want, plain)
		}
	}
	if !strings.Contains(styled, "\x1b[31m┌─ Confirm: remove alpha ") {
		t.Fatalf("diverged removal confirmation is not red: %q", styled)
	}
}

func TestImportedSkillRemovalUsesRemoveLegendAndNaturalSummary(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "codex", Path: "/Users/test/dotfiles/agents/skills", Enabled: true},
	}}})
	model.mode = modeConfirm
	model.adoptions = map[string][]publish.Adoption{
		"commit-message": {{TargetName: "codex", Path: "/Users/test/dotfiles/agents/skills/commit-message"}},
	}
	model.pending = &pendingOperation{
		name: "Delete commit-message",
		plan: domain.Plan{Actions: []domain.Action{
			{Kind: domain.ActionRemove, Skill: "commit-message", Detail: "forget adoption choice"},
			{Kind: domain.ActionRemove, Skill: "commit-message", Target: "/Users/test/dotfiles/agents/skills/commit-message", Detail: "remove obsolete managed link"},
			{Kind: domain.ActionRemove, Skill: "commit-message", Target: "/ledger/commit-message", Detail: "remove package from ledger"},
		}},
	}

	plain := ansi.Strip(model.renderConfirmModal(100).content)
	for _, want := range []string{
		"Confirm: remove commit-message",
		"The ledger package will be removed.",
		"Will also be removed from:",
		"• codex",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("removal summary missing %q: %s", want, plain)
		}
	}
	for _, want := range []string{
		"│The ledger package will be removed.",
		"│Will also be removed from:",
		"│  • codex",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("removal summary has unexpected indentation; missing %q: %s", want, plain)
		}
	}
	for _, raw := range []string{"Links removed:", "adoption", "/Users/test/dotfiles", "remove commit-message →", "forget adoption choice", "remove obsolete managed link"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("removal summary exposes raw plan text %q: %s", raw, plain)
		}
	}
}

func TestAdoptionConfirmationUsesNaturalTargetSummary(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.adoptions = map[string][]publish.Adoption{
		"placeholder": {{TargetName: "legacy", Path: "/tmp/legacy/placeholder"}},
	}
	model.pending = &pendingOperation{
		name:            "Adopt placeholder",
		adoptionSkill:   "placeholder",
		adoptionTargets: []string{"codex", "claude"},
		plan: domain.Plan{Actions: []domain.Action{
			{Kind: domain.ActionUpdate, Skill: "placeholder", Detail: "adopt to claude, codex"},
			{Kind: domain.ActionCreate, Skill: "placeholder", Target: "/Users/test/.agents/skills/placeholder", Detail: "create managed link"},
			{Kind: domain.ActionCreate, Skill: "placeholder", Target: "/Users/test/.placeholder/skills/placeholder", Detail: "create managed link"},
		}},
	}

	plain := ansi.Strip(model.renderConfirmModal(100).content)
	for _, want := range []string{
		"Confirm: adopt placeholder",
		"Available to:",
		"• claude",
		"• codex",
		"Removed from:",
		"• legacy",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("adoption summary missing %q: %s", want, plain)
		}
	}
	for _, raw := range []string{"update placeholder", "create placeholder", "managed link", "/Users/test"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("adoption summary exposes raw plan text %q: %s", raw, plain)
		}
	}
	if !strings.Contains(plain, "\n│Available to:") || !strings.Contains(plain, "\n│  • claude") {
		t.Fatalf("adoption summary has unexpected outer indentation: %s", plain)
	}
}

func TestImportConfirmationUsesReadableSummary(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name: "import",
		plan: domain.Plan{
			Actions: []domain.Action{
				{Kind: domain.ActionNoop, Skill: "commit-message", Target: "/ledger/commit-message", Detail: "already current"},
				{Kind: domain.ActionNoop, Skill: "ui-audit", Target: "/ledger/ui-audit", Detail: "already current"},
				{Kind: domain.ActionCreate, Skill: "effort-check", Target: "/ledger/effort-check", Detail: "import from local source"},
			},
			Diagnostics: []domain.Diagnostic{
				{Code: ledger.DiagnosticImportSkippedConflict, Severity: domain.SeverityWarning, Skill: "brainstorm", Message: "already exists with different provenance"},
				{Code: ledger.DiagnosticImportSkippedConflict, Severity: domain.SeverityWarning, Skill: "code-review", Message: "already exists with different provenance"},
			},
		},
	}

	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: import",
		"Will import:",
		"• effort-check",
		"Already current: 2 skills.",
		"Skipped:",
		"• brainstorm — already tracked from another source",
		"• code-review — already tracked from another source",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("import confirmation missing %q: %s", want, plain)
		}
	}
	for _, internal := range []string{"noop", "create effort-check", "/ledger/", "different provenance", "import from local source"} {
		if strings.Contains(plain, internal) {
			t.Fatalf("import confirmation exposes internal plan text %q: %s", internal, plain)
		}
	}
	if !strings.Contains(styled, caution("Skipped:")) || !strings.Contains(styled, caution("  • brainstorm — already tracked from another source")) {
		t.Fatalf("skipped imports are not yellow: %q", styled)
	}
	if !strings.Contains(plain, "\n│Will import:") || !strings.Contains(plain, "\n│  • effort-check") {
		t.Fatalf("import summary has unexpected outer indentation: %s", plain)
	}
}

func TestRepairConfirmationUsesReadableSummary(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{
		{Name: "agents", Path: "/Users/test/.agents/skills", Enabled: true},
		{Name: "opencode", Path: "/Users/test/.config/opencode/skills", Enabled: true},
	}}})
	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name: "repair",
		plan: domain.Plan{Actions: []domain.Action{
			{Kind: domain.ActionNoop, Skill: "brainstorm", Target: "/Users/test/.agents/skills/brainstorm", Detail: "managed link is current"},
			{Kind: domain.ActionCreate, Skill: "changelog", Target: "/Users/test/.agents/skills/changelog", Detail: "create managed link"},
			{Kind: domain.ActionCreate, Skill: "changelog", Target: "/Users/test/.config/opencode/skills/changelog", Detail: "create managed link"},
			{Kind: domain.ActionNoop, Skill: "code-review", Target: "/Users/test/.config/opencode/skills/code-review", Detail: "managed link is current"},
		}},
	}

	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: repair",
		"Will create missing links:",
		"• changelog → agents",
		"• changelog → opencode",
		"Already correct: 2 links.",
		"Enter/y apply",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("repair confirmation missing %q: %s", want, plain)
		}
	}
	for _, raw := range []string{"noop", "create changelog", "managed link is current", "/Users/test/"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("repair confirmation exposes raw plan text %q: %s", raw, plain)
		}
	}
}

func TestUpdateAllConfirmationUsesReadableSummary(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name: "update all",
		plan: domain.Plan{
			Actions: []domain.Action{
				{Kind: domain.ActionNoop, Skill: "code-review", Target: "/ledger/code-review", Detail: "already current"},
				{Kind: domain.ActionNoop, Skill: "commit-message", Target: "/ledger/commit-message", Detail: "already current"},
				{Kind: domain.ActionUpdate, Skill: "implement", Target: "/ledger/implement", Detail: "replace from configured source"},
			},
			Diagnostics: []domain.Diagnostic{{
				Code: ledger.DiagnosticUpdateSkippedDiverged, Severity: domain.SeverityWarning,
				Skill: "brainstorm", Message: "diverged skill skipped; explicit overwrite is required",
			}},
		},
	}

	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: update all",
		"Will update:",
		"• implement",
		"Already current: 2 skills.",
		"Requires overwrite:",
		"• brainstorm — use o to overwrite it from its source",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("update confirmation missing %q: %s", want, plain)
		}
	}
	for _, internal := range []string{"noop", "/ledger/", "already current)", "explicit overwrite is required"} {
		if strings.Contains(plain, internal) {
			t.Fatalf("update confirmation exposes internal plan text %q: %s", internal, plain)
		}
	}
	if !strings.Contains(styled, caution("Requires overwrite:")) || !strings.Contains(styled, caution("  • brainstorm — use o to overwrite it from its source")) {
		t.Fatalf("overwrite requirement is not yellow: %q", styled)
	}
	if !strings.Contains(plain, "\n│Will update:") || !strings.Contains(plain, "\n│  • implement") {
		t.Fatalf("update summary has unexpected outer indentation: %s", plain)
	}
}

func TestOverwriteConfirmationWarnsAboutDiscardedLedgerChanges(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name:           "overwrite alpha",
		overwriteSkill: "alpha",
		plan: domain.Plan{
			Actions: []domain.Action{{
				Kind: domain.ActionUpdate, Skill: "alpha", Target: "/ledger/alpha", Detail: "replace from configured source",
			}},
			Diagnostics: []domain.Diagnostic{{
				Code: "overwrite_diverged", Severity: domain.SeverityWarning, Skill: "alpha", Message: "diverged ledger content will be replaced",
			}},
		},
	}

	styled := model.renderConfirmModal(100).content
	plain := ansi.Strip(styled)
	for _, want := range []string{
		"Confirm: overwrite alpha",
		"Ledger changes will be replaced.",
		"The skill will be replaced from its configured source.",
		"The divergent version can be restored for 7 days with z.",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("overwrite confirmation missing %q: %s", want, plain)
		}
	}
	for _, raw := range []string{"update alpha", "/ledger/alpha", "overwrite_diverged"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("overwrite confirmation exposes raw plan text %q: %s", raw, plain)
		}
	}
	if !strings.Contains(styled, "\x1b[31m┌─ Confirm: overwrite alpha ") {
		t.Fatalf("overwrite warning border and label are not red: %q", styled)
	}
	if !strings.Contains(plain, "\n│Ledger changes will be replaced.") {
		t.Fatalf("overwrite summary has unexpected outer indentation: %s", plain)
	}
}

func TestUndoOverwriteHintAndConfirmationShowBackupTime(t *testing.T) {
	overwrittenAt := time.Date(2026, time.September, 21, 14, 5, 0, 0, time.Local)
	backup := &ledger.OverwriteBackup{Name: "alpha", OverwrittenAt: overwrittenAt}
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateCurrent, Ownership: domain.OwnershipImported, Backup: backup}}
	if hints := ansi.Strip(model.renderSelectionHints()); !strings.Contains(hints, "z undo overwrite") {
		t.Fatalf("selection hints omit overwrite undo: %q", hints)
	}

	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name: "undo overwrite alpha", undoBackup: backup,
		plan: domain.Plan{Actions: []domain.Action{{Kind: domain.ActionUpdate, Skill: "alpha"}}},
	}
	plain := ansi.Strip(model.renderConfirmModal(100).content)
	for _, want := range []string{
		"Confirm: undo overwrite alpha",
		"The divergent skill was overwritten on Sep 21, 2026 at 14:05",
		"Its saved divergent files will be restored and the backup will be removed.",
		"After restoring, consider using c to copy the skill and make it your own.",
		"Enter/y apply",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("undo confirmation missing %q: %s", want, plain)
		}
	}
}

func TestUndoOverwriteKeyIsUnavailableWithoutBackup(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha", State: domain.StateCurrent, Ownership: domain.OwnershipImported}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: 'z', Text: "z"}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || got.message != "Undo overwrite is only available for a skill with a backup" {
		t.Fatalf("unavailable undo = mode %v message %q command %v", got.mode, got.message, command)
	}
}

func TestConfirmationWrapsLongPlanLinesWithoutLosingDetails(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.pending = &pendingOperation{
		name: "Delete placeholder",
		plan: domain.Plan{
			Actions: []domain.Action{
				{Kind: domain.ActionRemove, Skill: "placeholder", Target: "/Users/test/dotfiles/agents/skills/placeholder", Detail: "remove managed link"},
				{Kind: domain.ActionRemove, Skill: "placeholder", Target: "/ledger/placeholder", Detail: "remove package from ledger"},
			},
			Diagnostics: []domain.Diagnostic{{
				Code:     "remove_ledger_only_skill",
				Severity: domain.SeverityWarning,
				Skill:    "placeholder",
				Message:  "skill has no recorded external source; deleting it removes the only Skill Ledger copy",
			}},
		},
	}

	modal := model.renderConfirmModal(64)
	plain := ansi.Strip(modal.content)
	for _, want := range []string{"Confirm: delete placeholder", "Will also be removed from:", "/Users/test/", "skills/placeholder", "only available copy"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("wrapped confirmation lost %q: %s", want, plain)
		}
	}
	if strings.Contains(plain, "remove placeholder") || strings.Contains(plain, "remove managed link") {
		t.Fatalf("confirmation still exposes raw removal actions: %s", plain)
	}
	if strings.Contains(plain, "…") {
		t.Fatalf("wrapped confirmation still truncates plan details: %s", plain)
	}
}

func TestImportEditorSupportsCursorMovementInsertionAndPaste(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.width = 80
	model.fields = []field{{value: "abcd", cursor: 4}}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'X', Text: "X"}))
	if got := model.fields[0]; got.value != "abXcd" || got.cursor != 3 {
		t.Fatalf("cursor insertion = %+v", got)
	}
	model.Update(tea.PasteMsg{Content: "/pasted/path\n"})
	if got := model.fields[0]; got.value != "abX/pasted/path cd" || got.cursor != 16 {
		t.Fatalf("paste insertion = %+v", got)
	}
	view := model.View()
	if view.Cursor == nil || view.Cursor.Shape != tea.CursorBlock {
		t.Fatalf("input cursor is not visible: %+v", view.Cursor)
	}
}

func TestSearchEditorSupportsNavigationAndPaste(t *testing.T) {
	model := New(context.Background(), Runtime{})
	model.mode = modeSearch
	model.width = 100
	model.query = "alph"
	model.queryCursor = 4
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
	model.Update(tea.PasteMsg{Content: "X"})
	if model.query != "alpXh" || model.queryCursor != 4 {
		t.Fatalf("search paste = %q at %d", model.query, model.queryCursor)
	}
	if view := model.View(); view.Cursor == nil {
		t.Fatal("search cursor is not visible")
	}
}

func TestImportPathCompletionCyclesMatches(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "alpine"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prefix := filepath.Join(root, "al")
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{value: prefix, cursor: len([]rune(prefix)), pathCompletion: true}}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if !model.fields[0].completionOpen || len(model.fields[0].completions) != 2 {
		t.Fatalf("completion dropdown not opened: %+v", model.fields[0])
	}
	view := model.View().Content
	plain := ansi.Strip(view)
	if strings.Contains(plain, "Suggestions (") || !strings.Contains(plain, "alpha/") || !strings.Contains(plain, "alpine/") {
		t.Fatalf("suggestions not rendered: %s", view)
	}
	selected := pad("› alpha/", modalWidth(100, 88)-2)
	if !strings.Contains(view, ansiStyleWithTerminalBackgroundForeground(selected, selectedRowBackground)) {
		t.Fatalf("selected suggestion does not use the skill-list highlight: %q", view)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if want := filepath.Join(root, "alpine") + string(filepath.Separator); model.fields[0].value != want {
		t.Fatalf("accepted completion = %q, want %q", model.fields[0].value, want)
	}
	if model.fields[0].completionOpen {
		t.Fatal("completion dropdown stayed open after acceptance")
	}
}

func TestImportPathCompletionSupportsControlNavigation(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "alpine"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prefix := filepath.Join(root, "al")
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{value: prefix, cursor: len([]rune(prefix)), pathCompletion: true}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'n', Mod: tea.ModCtrl}))
	if got := model.fields[0].completion; got != 1 {
		t.Fatalf("Ctrl+N completion = %d, want 1", got)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'p', Mod: tea.ModCtrl}))
	if got := model.fields[0].completion; got != 0 {
		t.Fatalf("Ctrl+P completion = %d, want 0", got)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'p', Mod: tea.ModCtrl}))
	if got := model.fields[0].completion; got != 1 {
		t.Fatalf("Ctrl+P did not wrap: completion = %d, want 1", got)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}))
	if got := model.fields[0].completion; got != 0 {
		t.Fatalf("Shift+Tab completion = %d, want 0", got)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}))
	if got := model.fields[0].completion; got != 1 {
		t.Fatalf("Shift+Tab did not wrap: completion = %d, want 1", got)
	}
	if view := ansi.Strip(model.View().Content); !strings.Contains(view, "Ctrl+P/Ctrl+N") || !strings.Contains(view, "Tab/Shift+Tab") {
		t.Fatalf("completion navigation hint is missing: %s", view)
	}
}

func TestEscapeClosesSuggestionsBeforeComposer(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(root, "a")
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{value: prefix, cursor: len([]rune(prefix)), pathCompletion: true}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if model.mode != modeInput || model.fields[0].completionOpen {
		t.Fatalf("first escape should only close suggestions: mode=%v field=%+v", model.mode, model.fields[0])
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if model.mode != modeDashboard {
		t.Fatalf("second escape should close composer: mode=%v", model.mode)
	}
}

func TestTypingFiltersOpenSuggestions(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prefix := root + string(filepath.Separator)
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{value: prefix, cursor: len([]rune(prefix)), pathCompletion: true}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'b', Text: "b"}))
	field := model.fields[0]
	if !field.completionOpen || len(field.completions) != 1 || field.completions[0].label != "beta/" {
		t.Fatalf("typing did not automatically open filtered suggestions: %+v", field)
	}
}

func TestBackspaceOpensFilteredPathSuggestions(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	value := filepath.Join(root, "betax")
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{value: value, cursor: len([]rune(value)), pathCompletion: true}}

	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	field := model.fields[0]
	if field.value != filepath.Join(root, "beta") || !field.completionOpen || len(field.completions) != 1 || field.completions[0].label != "beta/" {
		t.Fatalf("backspace did not open filtered suggestions: %+v", field)
	}
}

func TestPasteOpensPathSuggestions(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{pathCompletion: true}}

	model.Update(tea.PasteMsg{Content: filepath.Join(root, "a")})
	field := model.fields[0]
	if !field.completionOpen || len(field.completions) != 1 || field.completions[0].label != "alpha/" {
		t.Fatalf("paste did not automatically open path suggestions: %+v", field)
	}
}

func TestPathCompletionIncludesHiddenDirectory(t *testing.T) {
	root := t.TempDir()
	hidden := filepath.Join(root, ".claude")
	if err := os.Mkdir(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	prefix := root + string(filepath.Separator)
	options, err := pathCompletions(prefix, len([]rune(prefix)))
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].label != ".claude/" || options[0].value != hidden+string(filepath.Separator) {
		t.Fatalf("options = %+v, want .claude directory", options)
	}
}

func TestPathCompletionOnlySuggestsSupportedImportPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"SKILL.md":  "# Skill\n",
		"script.sh": "#!/bin/sh\n",
		"notes.txt": "notes\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prefix := root + string(filepath.Separator)
	options, err := pathCompletions(prefix, len([]rune(prefix)))
	if err != nil {
		t.Fatal(err)
	}

	labels := make(map[string]bool, len(options))
	for _, option := range options {
		labels[option.label] = true
	}
	if len(options) != 2 || !labels["alpha/"] || !labels["SKILL.md"] {
		t.Fatalf("options = %+v, want directory and SKILL.md only", options)
	}
}

func TestBarePathCompletionSkipsUnsupportedFiles(t *testing.T) {
	home := t.TempDir()
	workingDir := filepath.Join(home, "Developer", "repos", "skill-ledger")
	match := filepath.Join(home, "dotfiles")
	if err := os.MkdirAll(workingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(match, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dotnet-test.sh", "dotnet.pkg", "dotnet.plist"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("unsupported\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	options, err := barePathCompletions("dot", "", workingDir, home)
	if err != nil {
		t.Fatal(err)
	}
	want := match + string(filepath.Separator)
	if len(options) != 1 || options[0].value != want {
		t.Fatalf("options = %+v, want only %q", options, want)
	}
}

func TestPathCompletionContinuesInsideResolvedBareDirectory(t *testing.T) {
	home := t.TempDir()
	workingDir := filepath.Join(home, "Developer", "repos", "skill-ledger")
	hidden := filepath.Join(home, "dotfiles", ".claude")
	for _, path := range []string{workingDir, hidden} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Chdir(workingDir)
	prefix := "dotfiles" + string(filepath.Separator)
	options, err := pathCompletions(prefix, len([]rune(prefix)))
	if err != nil {
		t.Fatal(err)
	}
	want := hidden + string(filepath.Separator)
	if len(options) != 1 || options[0].label != ".claude/" || options[0].value != want {
		t.Fatalf("options = %+v, want resolved hidden directory %q", options, want)
	}
}

func TestPathCompletionCacheReusesBareIndexAcrossEdits(t *testing.T) {
	home := t.TempDir()
	workingDir := filepath.Join(home, "Developer", "repos", "skill-ledger")
	match := filepath.Join(home, "Developer", "repos", "workspace")
	for _, path := range []string{workingDir, match} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := newPathCompletionCacheAt(workingDir, home)

	options, err := cache.complete("w", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].value != match+string(filepath.Separator) {
		t.Fatalf("initial options = %+v", options)
	}
	initialReads := cache.readCount
	if initialReads == 0 {
		t.Fatal("initial completion did not read the filesystem")
	}

	for _, value := range []string{"wo", "wor", "wo", "w"} {
		if _, err := cache.complete(value, len([]rune(value)), true); err != nil {
			t.Fatal(err)
		}
	}
	if cache.readCount != initialReads {
		t.Fatalf("editing repeated filesystem reads: got %d, want %d", cache.readCount, initialReads)
	}
}

func TestPathCompletionCacheReusesDirectDirectoryListing(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := newPathCompletionCacheAt(root, root)
	prefix := root + string(filepath.Separator)

	for _, partial := range []string{"a", "al", "a", "b", ""} {
		value := prefix + partial
		if _, err := cache.complete(value, len([]rune(value)), true); err != nil {
			t.Fatal(err)
		}
	}
	if cache.readCount != 1 {
		t.Fatalf("directory was read %d times, want once", cache.readCount)
	}
}

func TestBarePathCompletionFindsWorkspaceSiblingAsAbsolutePath(t *testing.T) {
	home := t.TempDir()
	repositories := filepath.Join(home, "Developer", "repos")
	workingDir := filepath.Join(repositories, "skill-ledger")
	match := filepath.Join(repositories, "selvbetjening-tricks")
	for _, path := range []string{workingDir, match} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	options, err := barePathCompletions("selvbetjening-tr", "", workingDir, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 {
		t.Fatalf("options = %+v", options)
	}
	want := match + string(filepath.Separator)
	if options[0].value != want || options[0].label != want {
		t.Fatalf("completion = %+v, want %q", options[0], want)
	}
}

func TestBarePathCompletionMatchesExplicitHiddenPrefix(t *testing.T) {
	home := t.TempDir()
	repositories := filepath.Join(home, "Developer", "repos")
	workingDir := filepath.Join(repositories, "skill-ledger")
	match := filepath.Join(repositories, ".claude")
	for _, path := range []string{workingDir, match} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	options, err := barePathCompletions(".cl", "", workingDir, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 || options[0].value != match+string(filepath.Separator) {
		t.Fatalf("options = %+v, want hidden directory %q", options, match)
	}
}

func TestBarePathCompletionFindsNestedWorkspaceSiblingAsAbsolutePath(t *testing.T) {
	home := t.TempDir()
	repositories := filepath.Join(home, "Developer", "repos")
	workingDir := filepath.Join(repositories, "skill-ledger")
	match := filepath.Join(repositories, "kompetanseheving", "wordl")
	for _, path := range []string{workingDir, match} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	options, err := barePathCompletions("wordl", "", workingDir, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 {
		t.Fatalf("options = %+v", options)
	}
	want := match + string(filepath.Separator)
	if options[0].value != want || options[0].label != want {
		t.Fatalf("completion = %+v, want %q", options[0], want)
	}
}

func TestBarePathCompletionSkipsDependencyCacheAndBuildDirectories(t *testing.T) {
	home := t.TempDir()
	repositories := filepath.Join(home, "Developer", "repos")
	workingDir := filepath.Join(repositories, "skill-ledger")
	match := filepath.Join(repositories, "projects", "wordl")
	ignored := []string{
		"node_modules", "bower_components", "jspm_packages",
		"vendor", "__pycache__", "venv", "site-packages",
		"build", "dist", "out", "target", "coverage",
		"Pods", "Carthage", "DerivedData",
	}
	for _, path := range append([]string{workingDir, match}, ignored...) {
		if !filepath.IsAbs(path) {
			path = filepath.Join(repositories, path, "wordl")
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	options, err := barePathCompletions("wordl", "", workingDir, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(options) != 1 {
		t.Fatalf("options = %+v", options)
	}
	want := match + string(filepath.Separator)
	if options[0].value != want {
		t.Fatalf("completion = %+v, want only %q", options, want)
	}
}

func TestGitRemoteDoesNotUsePathCompletion(t *testing.T) {
	value := "https://github.com/org/repo.git"
	model := New(context.Background(), Runtime{})
	model.mode = modeInput
	model.fields = []field{{label: "Git URL or local repository path", value: value, cursor: len(value), pathCompletion: true, allowRemote: true}}
	model.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if model.fields[0].value != value {
		t.Fatalf("remote URL was path-completed: %q", model.fields[0].value)
	}
}

func TestExpandTildePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := expandTildePath("~/skills")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "skills"); got != want {
		t.Fatalf("expanded path = %q, want %q", got, want)
	}
}

func TestAdoptionCollisionChecksOriginalFolderName(t *testing.T) {
	targetPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(targetPath, "alpha"), 0755); err != nil {
		t.Fatal(err)
	}
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha-2", OriginalName: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || !strings.Contains(got.message, "same name") {
		t.Fatalf("original-name collision: %q %v", got.message, command)
	}
}

func TestBatchAdoptionRejectsDuplicateOriginalNames(t *testing.T) {
	model := New(context.Background(), Runtime{Host: config.Host{Targets: []config.Target{{Name: "codex", Path: t.TempDir(), Enabled: true}}}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{
		{Name: "alpha", OriginalName: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
		{Name: "alpha-2", OriginalName: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative},
	}
	model.markedSkills = map[string]bool{"alpha": true, "alpha-2": true}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeDashboard || !strings.Contains(got.message, "same original name") {
		t.Fatalf("batch collision: %q %v", got.message, command)
	}
}

func TestAllBlockedAdoptionTargetsHaveNoHighlight(t *testing.T) {
	root := t.TempDir()
	targets := []config.Target{
		{Name: "claude", Path: filepath.Join(root, "claude"), Enabled: true},
		{Name: "codex", Path: filepath.Join(root, "codex"), Enabled: true},
	}
	for _, target := range targets {
		if err := os.MkdirAll(filepath.Join(target.Path, "alpha"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	model := New(context.Background(), Runtime{Host: config.Host{Targets: targets}})
	model.mode = modeDashboard
	model.statuses = []ledger.SkillStatus{{Name: "alpha-2", OriginalName: "alpha", State: domain.StateNative, Ownership: domain.OwnershipNative}}
	updated, command := model.Update(tea.KeyPressMsg(tea.Key{Code: ' ', Text: " "}))
	got := updated.(*Model)
	if command != nil || got.mode != modeTargets || got.targetCursor != -1 {
		t.Fatalf("blocked picker: mode=%v cursor=%d command=%v", got.mode, got.targetCursor, command)
	}
	for _, key := range []tea.Key{{Code: tea.KeyDown}, {Code: tea.KeyUp}, {Code: ' ', Text: " "}, {Code: 'a', Text: "a"}} {
		got.Update(tea.KeyPressMsg(key))
	}
	if got.targetCursor != -1 {
		t.Fatalf("blocked navigation selected a row: %d", got.targetCursor)
	}
	for _, target := range got.targets {
		if target.selected {
			t.Fatalf("blocked row toggled: %+v", target)
		}
	}
	// A stale cursor must not make a blocked row appear selectable.
	for _, cursor := range []int{-1, 0, 1} {
		got.targetCursor = cursor
		view := got.renderTargetsModal(100).content
		if strings.Contains(ansi.Strip(view), "› ") || strings.Count(view, warning("A skill with the same name already exists")) != 2 {
			t.Fatalf("blocked rows lost their warnings or show a cursor: %s", view)
		}
	}
}

func TestConfirmModalCapsHeightAndScrollsWithScrollbar(t *testing.T) {
	diagnostics := make([]domain.Diagnostic, 0, 30)
	for i := 1; i <= 30; i++ {
		diagnostics = append(diagnostics, domain.Diagnostic{
			Code:     ledger.DiagnosticPackageFileIncluded,
			Severity: domain.SeverityInfo,
			Skill:    "ui-ux-pro-max",
			Message:  fmt.Sprintf("include package file \"data/file-%02d.csv\"", i),
		})
	}
	diagnostics = append(diagnostics, domain.Diagnostic{
		Severity: domain.SeverityWarning,
		Skill:    "ui-ux-pro-max",
		Message:  "upstream notice changed",
	})
	model := New(context.Background(), Runtime{})
	model.mode = modeConfirm
	model.width, model.height = 100, 30
	model.pending = &pendingOperation{
		name: "update ui-ux-pro-max",
		plan: domain.Plan{
			Actions: []domain.Action{{
				Kind: domain.ActionUpdate, Skill: "ui-ux-pro-max", Target: "/ledger/ui-ux-pro-max",
			}},
			Diagnostics: diagnostics,
		},
	}

	topModal := model.renderConfirmModal(model.width).content
	topLines := strings.Split(topModal, "\n")
	wantHeight := model.confirmBodyCapacity() + 4
	if len(topLines) != wantHeight || len(topLines) > model.height-4 {
		t.Fatalf("confirm modal height = %d, want %d (<= %d)", len(topLines), wantHeight, model.height-4)
	}
	topPlain := ansi.Strip(topModal)
	for _, want := range []string{
		"Confirm: update ui-ux-pro-max",
		"Will update:",
		"• ui-ux-pro-max",
		`data/file-01.csv`,
		"↑/↓ scroll · Enter/y apply · n/Esc cancel",
	} {
		if !strings.Contains(topPlain, want) {
			t.Fatalf("top confirm modal missing %q:\n%s", want, topPlain)
		}
	}
	if strings.Contains(topPlain, `data/file-30.csv`) {
		t.Fatalf("top confirm modal unexpectedly shows bottom line:\n%s", topPlain)
	}
	if !regexp.MustCompile(`ui-ux-pro-max — upstream notice changed[^\n]*\n[^\n]*\n[^\n]*Files in ui-ux-pro-max \(30\):[^\n]*\n[^\n]*• data/file-01\.csv[^\n]*\n[^\n]*• data/file-02\.csv`).MatchString(topPlain) {
		t.Fatalf("warning should precede a compact package file list:\n%s", topPlain)
	}
	if !strings.Contains(topModal, scrollbarThumb(true)) || !strings.HasSuffix(topLines[1], scrollbarThumb(true)) {
		t.Fatalf("top confirm modal missing scrollbar thumb at top:\n%q", topModal)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'j', Text: "j"}))
	if model.confirmOffset != 1 {
		t.Fatalf("j did not scroll confirm modal: offset=%d", model.confirmOffset)
	}
	model.Update(tea.KeyPressMsg(tea.Key{Code: 'd', Mod: tea.ModCtrl}))
	if model.confirmOffset <= 1 {
		t.Fatalf("Ctrl+D did not page confirm modal down: offset=%d", model.confirmOffset)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'G', Text: "G"}))
	if model.confirmOffset == 0 || model.confirmOffset != model.maxConfirmOffset() {
		t.Fatalf("G did not reach bottom of confirm modal: offset=%d max=%d", model.confirmOffset, model.maxConfirmOffset())
	}
	bottomModal := model.renderConfirmModal(model.width).content
	bottomLines := strings.Split(bottomModal, "\n")
	bottomPlain := ansi.Strip(bottomModal)
	if !strings.Contains(bottomPlain, `data/file-30.csv`) || !strings.Contains(bottomPlain, "↑/↓ scroll · Enter/y apply · n/Esc cancel") {
		t.Fatalf("bottom confirm modal missing final items or footer:\n%s", bottomPlain)
	}
	lastBodyRow := len(bottomLines) - 4
	if !strings.HasSuffix(bottomLines[lastBodyRow], scrollbarThumb(true)) || strings.HasSuffix(bottomLines[1], scrollbarThumb(true)) {
		t.Fatalf("bottom confirm modal scrollbar thumb is misplaced:\n%q", bottomModal)
	}

	model.Update(tea.KeyPressMsg(tea.Key{Code: 'g', Text: "g"}))
	if model.confirmOffset != 0 {
		t.Fatalf("g did not return to top of confirm modal: offset=%d", model.confirmOffset)
	}
}
