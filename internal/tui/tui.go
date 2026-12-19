package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
	"github.com/skarchr/skill-ledger/internal/removal"
	gitsource "github.com/skarchr/skill-ledger/internal/source/git"
)

type Runtime struct {
	Host       config.Host
	ConfigFile string
	Ledger     ledger.Service
	Publisher  publish.Service
	Out        io.Writer
}

const diagnosticRemoveUnavailableSource = "remove_unavailable_source_skill"

type mode int

const (
	modeDashboard mode = iota
	modeSearch
	modeInput
	modeImportSkills
	modeTargets
	modeBusy
	modeConfirm
	modeHelp
	modeHealth
	modeSkillDocument
)

type dashboardPane int

const (
	paneSkills dashboardPane = iota
	paneDetails
)

type inputKind int

const (
	inputLocalPath inputKind = iota
	inputGit
	inputLocalSourceIDs
	inputRename
	inputImportNames
)

type field struct {
	label          string
	value          string
	cursor         int
	pathCompletion bool
	allowSkillFile bool
	allowRemote    bool
	completions    []completionOption
	completion     int
	completionOpen bool
}

type pendingOperation struct {
	name               string
	plan               domain.Plan
	apply              func() error
	cleanup            func()
	adoptionSkill      string
	adoptionSkills     []string
	adoptionTargets    []string
	adoptionChoices    map[string][]string
	removalSkills      []string
	overwriteSkill     string
	undoBackup         *ledger.OverwriteBackup
	copySkill          string
	localSources       []config.LocalSource
	localImportPaths   []string
	namesConfirmed     bool
	sourceIDsConfirmed bool
	importPlan         *ledger.ImportPlan
}

type importSkillChoice struct {
	name           string
	kind           domain.ActionKind
	selected       bool
	disabledReason string
}

type targetChoice struct {
	name           string
	path           string
	selected       bool
	mixed          bool
	disabledReason string
}

type Model struct {
	ctx                 context.Context
	runtime             Runtime
	mode                mode
	statuses            []ledger.SkillStatus
	statusesLoaded      bool
	refreshGeneration   int
	refreshCtx          context.Context
	refreshCancel       context.CancelFunc
	pendingChecks       int
	refreshLabel        string
	markedSkills        map[string]bool
	adoptions           map[string][]publish.Adoption
	missingAdoptions    map[string]map[string]bool
	message             string
	err                 error
	renameNames         []string
	fields              []field
	field               int
	inputKind           inputKind
	completionCache     *pathCompletionCache
	pending             *pendingOperation
	width               int
	height              int
	query               string
	queryCursor         int
	stateFilter         domain.State
	sourceFilter        string
	adoptionFilter      string
	repairNeeded        bool
	configDiagnostics   []domain.Diagnostic
	healthOffset        int
	cursor              int
	targetSkill         string
	targetSkills        []string
	targets             []targetChoice
	targetCursor        int
	importSkills        []importSkillChoice
	importCursor        int
	importOffset        int
	confirmOffset       int
	helpOffset          int
	dashboardPane       dashboardPane
	detailOffset        int
	skillDocumentName   string
	skillDocumentSource string
	skillDocumentLines  []string
	skillDocumentWidth  int
	skillDocumentOffset int
}

type statusMsg struct {
	generation        int
	statuses          []ledger.SkillStatus
	adoptions         map[string][]publish.Adoption
	missingAdoptions  map[string]map[string]bool
	repairNeeded      bool
	configDiagnostics []domain.Diagnostic
	label             string
	err               error
}

type sourceStatusMsg struct {
	generation int
	statuses   []ledger.SkillStatus
}

type plannedMsg struct {
	pending *pendingOperation
	err     error
}

type appliedMsg struct {
	label             string
	completionMessage string
	localSources      []config.LocalSource
	err               error
}

type skillDocumentMsg struct {
	name    string
	content string
	err     error
}

func New(ctx context.Context, runtime Runtime) *Model {
	return &Model{ctx: ctx, runtime: runtime, mode: modeBusy, message: "Checking upstream sources…"}
}

func Run(ctx context.Context, runtime Runtime) error {
	program := tea.NewProgram(New(ctx, runtime), tea.WithContext(ctx), tea.WithOutput(runtime.Out))
	_, err := program.Run()
	return err
}

func (m *Model) Init() tea.Cmd { return m.statusCmd() }

func (m *Model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.mode == modeSkillDocument {
			m.renderSkillDocument()
		}
		if m.mode == modeConfirm {
			if maximum := m.maxConfirmOffset(); m.confirmOffset > maximum {
				m.confirmOffset = maximum
			}
		}
	case statusMsg:
		if msg.generation != m.refreshGeneration {
			return m, nil
		}
		m.mode = modeDashboard
		m.err = msg.err
		m.statusesLoaded = true
		m.configDiagnostics = msg.configDiagnostics
		m.healthOffset = 0
		if msg.err == nil {
			m.statuses = msg.statuses
			groups := sourceCheckGroups(m.statuses)
			m.pendingChecks = len(groups)
			m.refreshLabel = msg.label
			for i := range m.statuses {
				if m.statuses[i].State == domain.StateUnchecked && m.statuses[i].Source != nil {
					m.statuses[i].State = domain.StateRefreshing
				}
			}
			m.pruneMarkedSkills()
			m.adoptions = msg.adoptions
			m.missingAdoptions = msg.missingAdoptions
			m.repairNeeded = msg.repairNeeded
			m.message = msg.label
			if m.pendingChecks > 0 {
				m.message = fmt.Sprintf("Refreshing %d source group%s…", m.pendingChecks, pluralSuffix(m.pendingChecks))
			}
			m.clampCursor()
			m.detailOffset = 0
			if len(msg.configDiagnostics) > 0 {
				m.mode = modeHealth
			}
			commands := make([]tea.Cmd, 0, len(groups))
			ledgerService := m.runtime.Ledger
			checkCtx := m.refreshCtx
			for _, group := range groups {
				group := group
				generation := msg.generation
				commands = append(commands, func() tea.Msg {
					return sourceStatusMsg{generation: generation, statuses: ledgerService.CheckGroup(checkCtx, group)}
				})
			}
			if len(groups) == 0 && m.refreshCancel != nil {
				m.refreshCancel()
				m.refreshCancel = nil
			}
			return m, tea.Batch(commands...)
		}
		if m.refreshCancel != nil {
			m.refreshCancel()
			m.refreshCancel = nil
		}
	case sourceStatusMsg:
		if msg.generation != m.refreshGeneration {
			return m, nil
		}
		byName := make(map[string]ledger.SkillStatus, len(msg.statuses))
		for _, status := range msg.statuses {
			byName[status.Name] = status
		}
		for i := range m.statuses {
			if status, ok := byName[m.statuses[i].Name]; ok {
				m.statuses[i] = status
			}
		}
		if m.pendingChecks > 0 {
			m.pendingChecks--
		}
		if m.pendingChecks == 0 {
			if m.refreshCancel != nil {
				m.refreshCancel()
				m.refreshCancel = nil
			}
			m.message = m.refreshLabel
			if hasStatusDiagnostic(m.statuses, ledger.DiagnosticSourceCheckTimeout) {
				m.message = "Refresh timed out; completed results are shown"
			}
		} else {
			m.message = fmt.Sprintf("Refreshing %d source group%s…", m.pendingChecks, pluralSuffix(m.pendingChecks))
		}
	case plannedMsg:
		m.err = msg.err
		if msg.err != nil {
			m.mode = modeDashboard
			m.message = "Planning failed"
			return m, nil
		}
		m.pending = msg.pending
		m.confirmOffset = 0
		if msg.pending != nil && len(msg.pending.localSources) > 0 && len(msg.pending.localImportPaths) > 0 && !msg.pending.sourceIDsConfirmed {
			m.openLocalSourceIDComposer(msg.pending)
			return m, nil
		}
		if msg.pending != nil && msg.pending.importPlan != nil {
			if choices := importSkillChoices(*msg.pending.importPlan); len(choices) > 1 {
				m.openImportSkillPicker(choices)
				return m, nil
			}
		}
		if m.openImportNames() {
			return m, nil
		}
		if msg.pending == nil || (!msg.pending.plan.HasChanges() && !msg.pending.plan.HasErrors() && len(msg.pending.localSources) == 0) {
			m.mode = modeDashboard
			m.message = "No changes"
			if msg.pending != nil {
				if skipped := skippedDivergedSkills(msg.pending.plan); len(skipped) > 0 {
					m.message = skippedDivergedMessage(skipped, false)
				} else if skipped := skippedImportSkills(msg.pending.plan); len(skipped) > 0 {
					m.message = skippedImportMessage(skipped, false)
				}
			}
			if msg.pending != nil && msg.pending.cleanup != nil {
				msg.pending.cleanup()
			}
			m.pending = nil
			return m, nil
		}
		if msg.pending.adoptionSkill != "" || len(msg.pending.adoptionSkills) > 0 {
			if !msg.pending.plan.HasErrors() {
				m.mode = modeBusy
				m.message = "Applying adoption…"
				return m, m.applyCmd(msg.pending)
			}
			m.mode = modeConfirm
			m.message = "Adoption is blocked"
			return m, nil
		}
		m.mode = modeConfirm
		m.message = "Review the plan, then confirm"
	case appliedMsg:
		m.pending = nil
		m.confirmOffset = 0
		m.err = msg.err
		if msg.err != nil {
			m.mode = modeDashboard
			m.message = msg.label + " failed"
			return m, nil
		}
		if len(msg.localSources) > 0 {
			m.runtime.Host.LocalSources = append(m.runtime.Host.LocalSources, msg.localSources...)
			m.runtime.Host.Normalize()
			m.runtime.Ledger.LocalSources = append(m.runtime.Ledger.LocalSources, msg.localSources...)
		}
		m.mode = modeBusy
		completionMessage := msg.completionMessage
		if completionMessage == "" {
			completionMessage = msg.label + " complete"
		}
		m.message = completionMessage + "; refreshing…"
		return m, m.statusCmdWithLabel(completionMessage)
	case skillDocumentMsg:
		m.err = msg.err
		if msg.err != nil {
			m.mode = modeDashboard
			m.message = "Could not open " + msg.name + "/SKILL.md"
			return m, nil
		}
		m.mode = modeSkillDocument
		m.skillDocumentName = msg.name
		m.skillDocumentSource = msg.content
		m.skillDocumentOffset = 0
		m.renderSkillDocument()
		m.message = "Viewing " + msg.name + "/SKILL.md"
	case tea.PasteMsg:
		return m.handlePaste(msg.Content)
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) handleKey(key tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	stroke := key.String()
	if stroke == "ctrl+c" {
		m.closePending()
		return m, tea.Quit
	}
	switch m.mode {
	case modeBusy:
		if stroke == "q" {
			return m, tea.Quit
		}
		return m, nil
	case modeSearch:
		switch stroke {
		case "enter", "esc":
			m.mode = modeDashboard
			m.message = fmt.Sprintf("Showing %d matching skills", len(m.filteredStatuses()))
		case "backspace":
			m.query, m.queryCursor = deleteBefore(m.query, m.queryCursor)
			m.clampCursor()
		case "delete":
			m.query = deleteAt(m.query, m.queryCursor)
			m.clampCursor()
		case "left":
			m.queryCursor = moveCursor(m.query, m.queryCursor, -1)
		case "right":
			m.queryCursor = moveCursor(m.query, m.queryCursor, 1)
		case "home":
			m.queryCursor = 0
		case "end":
			m.queryCursor = utf8.RuneCountInString(m.query)
		case "ctrl+u":
			m.query = ""
			m.queryCursor = 0
			m.clampCursor()
		default:
			if text := key.Key().Text; text != "" {
				m.query, m.queryCursor = insertAt(m.query, m.queryCursor, text)
				m.clampCursor()
			}
		}
		return m, nil
	case modeInput:
		completionWasOpen := m.completionOpen()
		textChanged := false
		if completionWasOpen {
			switch stroke {
			case "esc":
				m.clearCompletions()
				m.message = "Path suggestions closed"
				return m, nil
			case "up", "ctrl+p", "shift+tab":
				m.moveCompletion(-1)
				return m, nil
			case "down", "ctrl+n", "tab":
				m.moveCompletion(1)
				return m, nil
			case "enter":
				m.acceptCompletion()
				return m, nil
			}
			m.clearCompletions()
		}
		switch stroke {
		case "esc":
			if m.inputKind == inputLocalSourceIDs || m.inputKind == inputImportNames {
				m.closePending()
			}
			m.mode = modeDashboard
			m.fields = nil
			m.completionCache = nil
			m.message = "Input cancelled"
		case "backspace":
			current := &m.fields[m.field]
			previous := current.value
			current.value, current.cursor = deleteBefore(current.value, current.cursor)
			textChanged = current.value != previous
		case "delete":
			current := &m.fields[m.field]
			previous := current.value
			current.value = deleteAt(current.value, current.cursor)
			textChanged = current.value != previous
		case "left":
			current := &m.fields[m.field]
			current.cursor = moveCursor(current.value, current.cursor, -1)
		case "right":
			current := &m.fields[m.field]
			current.cursor = moveCursor(current.value, current.cursor, 1)
		case "home":
			m.fields[m.field].cursor = 0
		case "end":
			m.fields[m.field].cursor = utf8.RuneCountInString(m.fields[m.field].value)
		case "up":
			if m.field > 0 {
				m.field--
			}
		case "down":
			if m.field+1 < len(m.fields) {
				m.field++
			}
		case "ctrl+u":
			textChanged = m.fields[m.field].value != ""
			m.fields[m.field].value = ""
			m.fields[m.field].cursor = 0
		case "tab":
			m.completeCurrentPath()
		case "enter":
			if m.field+1 < len(m.fields) {
				m.field++
			} else {
				if m.inputKind == inputLocalSourceIDs {
					if err := m.validateLocalSourceIDFields(); err != nil {
						m.err = err
						m.message = "Choose a valid, unique source ID"
						return m, nil
					}
				}
				return m, m.finishInput()
			}
		default:
			if text := key.Key().Text; text != "" {
				current := &m.fields[m.field]
				current.value, current.cursor = insertAt(current.value, current.cursor, text)
				textChanged = true
			}
		}
		if completionWasOpen || (textChanged && m.fields[m.field].pathCompletion) {
			m.completeCurrentPath()
		}
		return m, nil
	case modeTargets:
		switch stroke {
		case "esc":
			m.mode = modeDashboard
			m.targets = nil
			m.targetSkills = nil
			m.message = "Adoption selection cancelled"
		case "up", "k":
			m.moveTargetCursor(-1)
		case "down", "j":
			m.moveTargetCursor(1)
		case " ", "space":
			if m.targetCursor >= 0 && m.targetCursor < len(m.targets) && m.targets[m.targetCursor].disabledReason == "" {
				choice := &m.targets[m.targetCursor]
				if choice.mixed {
					choice.selected = false
					choice.mixed = false
				} else {
					choice.selected = !choice.selected
				}
			}
		case "a":
			allSelected := true
			for _, target := range m.targets {
				if target.disabledReason == "" {
					allSelected = allSelected && target.selected && !target.mixed
				}
			}
			for index := range m.targets {
				if m.targets[index].disabledReason == "" {
					m.targets[index].selected = !allSelected
					m.targets[index].mixed = false
				}
			}
		case "enter":
			selections := m.targetSelections()
			skills := m.targetSkills
			if len(skills) == 0 && m.targetSkill != "" {
				skills = []string{m.targetSkill}
			}
			m.mode, m.message = modeBusy, "Applying adoption…"
			return m, m.adoptionPlanCmdForSkills(skills, selections)
		}
		return m, nil
	case modeImportSkills:
		switch stroke {
		case "esc":
			m.closePending()
			m.mode = modeDashboard
			m.message = "Import selection cancelled"
		case "up", "k":
			m.moveImportCursor(-1)
		case "down", "j":
			m.moveImportCursor(1)
		case " ", "space":
			if len(m.importSkills) > 0 && m.importSkills[m.importCursor].disabledReason == "" {
				m.importSkills[m.importCursor].selected = !m.importSkills[m.importCursor].selected
			}
		case "M":
			allSelected := true
			for _, skill := range m.importSkills {
				if skill.disabledReason == "" {
					allSelected = allSelected && skill.selected
				}
			}
			for index := range m.importSkills {
				if m.importSkills[index].disabledReason == "" {
					m.importSkills[index].selected = !allSelected
				}
			}
		case "enter":
			selected := make(map[string]bool, len(m.importSkills))
			for _, skill := range m.importSkills {
				if skill.selected {
					selected[skill.name] = true
				}
			}
			if len(selected) == 0 {
				m.closePending()
				m.mode = modeDashboard
				m.message = "No skills selected; import cancelled"
				return m, nil
			}
			m.selectImportSkills(selected)
			if m.openImportNames() {
				return m, nil
			}
			if m.pending.plan.HasErrors() {
				m.confirmOffset = 0
				m.mode = modeConfirm
				m.message = "Import is blocked"
				return m, nil
			}
			m.mode = modeBusy
			m.message = "Applying import…"
			return m, m.applyCmd(m.pending)
		}
		return m, nil
	case modeConfirm:
		switch stroke {
		case "y", "enter":
			if m.pending.plan.HasErrors() {
				m.message = "Plan is blocked; resolve its errors or cancel"
				return m, nil
			}
			m.mode = modeBusy
			m.message = "Applying " + m.pending.name + "…"
			return m, m.applyCmd(m.pending)
		case "n", "esc":
			m.closePending()
			m.mode = modeDashboard
			m.message = "Plan cancelled"
		case "q":
			m.closePending()
			return m, tea.Quit
		case "up", "k":
			m.moveConfirm(-1)
		case "down", "j":
			m.moveConfirm(1)
		case "ctrl+u", "pgup":
			m.moveConfirm(-m.confirmPageStep())
		case "ctrl+d", "pgdown":
			m.moveConfirm(m.confirmPageStep())
		case "home", "g":
			m.confirmOffset = 0
		case "end", "G":
			m.confirmOffset = m.maxConfirmOffset()
		}
		return m, nil
	case modeHelp:
		switch stroke {
		case "?", "esc", "q":
			m.mode = modeDashboard
			m.helpOffset = 0
		case "up", "k":
			m.moveHelp(-1)
		case "down", "j":
			m.moveHelp(1)
		case "ctrl+u":
			m.moveHelp(-m.helpPageStep())
		case "ctrl+d":
			m.moveHelp(m.helpPageStep())
		case "home", "g":
			m.helpOffset = 0
		case "end", "G":
			m.helpOffset = m.maxHelpOffset()
		}
		return m, nil
	case modeHealth:
		switch stroke {
		case "enter", "esc", "q":
			m.mode = modeDashboard
			m.healthOffset = 0
		case "up", "k":
			m.moveHealth(-1)
		case "down", "j":
			m.moveHealth(1)
		case "ctrl+u":
			m.moveHealth(-m.healthBodyCapacity() / 2)
		case "ctrl+d":
			m.moveHealth(m.healthBodyCapacity() / 2)
		case "home", "g":
			m.healthOffset = 0
		case "end", "G":
			m.healthOffset = m.maxHealthOffset()
		}
		return m, nil
	case modeSkillDocument:
		switch stroke {
		case "v", "esc", "q":
			m.closeSkillDocument()
		case "up", "k":
			m.moveSkillDocument(-1)
		case "down", "j":
			m.moveSkillDocument(1)
		case "ctrl+u":
			m.moveSkillDocument(-m.skillDocumentPageStep())
		case "ctrl+d":
			m.moveSkillDocument(m.skillDocumentPageStep())
		case "home", "g":
			m.skillDocumentOffset = 0
		case "end", "G":
			m.skillDocumentOffset = m.maxSkillDocumentOffset()
		}
		return m, nil
	}

	m.err = nil
	if m.dashboardPane == paneDetails {
		switch stroke {
		case "esc":
			m.dashboardPane = paneSkills
			m.message = "Skills focused"
			return m, nil
		case "enter", "tab":
			return m, nil
		case "up", "k":
			m.moveDetails(-1)
			return m, nil
		case "down", "j":
			m.moveDetails(1)
			return m, nil
		case "ctrl+u":
			m.moveDetails(-m.detailPageStep())
			return m, nil
		case "ctrl+d":
			m.moveDetails(m.detailPageStep())
			return m, nil
		case "home", "g":
			m.detailOffset = 0
			return m, nil
		case "end", "G":
			m.detailOffset = m.maxDetailOffset()
			return m, nil
		}
	} else if stroke == "enter" {
		m.dashboardPane = paneDetails
		m.message = "Details focused"
		return m, nil
	}
	switch stroke {
	case "q":
		return m, tea.Quit
	case "v":
		status, ok := m.selectedStatus()
		if !ok {
			m.message = "No skill selected"
			return m, nil
		}
		m.mode = modeBusy
		m.message = "Opening " + status.Name + "/SKILL.md…"
		return m, m.skillDocumentCmd(status.Name)
	case "?":
		m.mode = modeHelp
		m.helpOffset = 0
	case "r":
		status, ok := m.selectedStatus()
		if !ok {
			m.message = "No skill selected"
			return m, nil
		}
		m.inputKind = inputRename
		m.renameNames = []string{status.Name}
		m.fields = []field{{label: "Ledger name", value: status.Name, cursor: utf8.RuneCountInString(status.Name)}}
		m.field, m.mode, m.err = 0, modeInput, nil
	case "R":
		m.mode, m.message = modeBusy, "Refreshing state…"
		return m, m.statusCmd()
	case "c":
		status, ok := m.selectedStatus()
		if !ok {
			m.message = "No skill selected"
			return m, nil
		}
		if status.Ownership != domain.OwnershipImported || status.Source == nil || status.State == domain.StateConflicted {
			m.message = "Copy is only available for a valid externally sourced skill"
			return m, nil
		}
		m.mode, m.message = modeBusy, "Planning ledger-owned copy…"
		return m, m.copyPlanCmd(status.Name)
	case "ctrl+r":
		if !m.repairNeeded {
			m.message = "No adoption repairs needed"
			return m, nil
		}
		m.mode, m.message = modeBusy, "Planning adoption repairs…"
		return m, m.repairPlanCmd()
	case " ", "space":
		return m.startAdoption()
	case "tab":
		m.toggleMarkedSkill()
		if m.cursor+1 < len(m.filteredStatuses()) {
			m.cursor++
			m.detailOffset = 0
		}
	case "M":
		m.toggleAllMarkedSkills()
	case "u":
		status, ok := m.selectedStatus()
		if !ok {
			m.message = "No skill selected"
			return m, nil
		}
		if status.Ownership != domain.OwnershipImported || status.Source == nil {
			m.message = status.Name + " has no configured source to update from"
			return m, nil
		}
		if sourceCannotUpdate(status.State) {
			m.message = status.Name + " cannot be updated because " + unavailableSourceReason(status)
			return m, nil
		}
		if status.State == domain.StateDiverged {
			m.message = skippedDivergedMessage([]string{status.Name}, false)
			return m, nil
		}
		m.mode, m.message = modeBusy, "Planning update for "+status.Name+"…"
		return m, m.updatePlanCmd([]string{status.Name}, false)
	case "U":
		m.mode, m.message = modeBusy, "Planning updates for all skills…"
		return m, m.updatePlanCmd(nil, false)
	case "o":
		status, ok := m.selectedStatus()
		if !ok || status.State != domain.StateDiverged {
			m.message = "Overwrite is only available for a diverged skill"
			return m, nil
		}
		m.mode, m.message = modeBusy, "Planning explicit overwrite…"
		return m, m.updatePlanCmd([]string{status.Name}, true)
	case "z":
		status, ok := m.selectedStatus()
		if !ok || status.Backup == nil {
			m.message = "Undo overwrite is only available for a skill with a backup"
			return m, nil
		}
		m.mode, m.message = modeBusy, "Planning overwrite undo…"
		return m, m.undoOverwritePlanCmd(status.Name)
	case "l":
		m.completionCache = nil
		m.inputKind = inputLocalPath
		m.mode, m.fields, m.field = modeInput, []field{{pathCompletion: true, allowSkillFile: true}}, 0
		m.message = "Enter a local skill root, directory, or SKILL.md path"
	case "e":
		m.completionCache = nil
		m.inputKind = inputGit
		m.mode, m.fields, m.field = modeInput, []field{
			{label: "Git URL or local repository path", pathCompletion: true, allowRemote: true},
			{label: "Ref kind (branch/tag/commit; blank for HEAD)"},
			{label: "Ref (blank for HEAD)"},
			{label: "Repository subpath (blank for .)"},
		}, 0
		m.message = "Enter Git import details"
	case "/":
		m.mode = modeSearch
		m.queryCursor = utf8.RuneCountInString(m.query)
		m.message = "Type to search by skill name"
	case "t":
		m.cycleStateFilter()
		m.clampCursor()
	case "s":
		m.cycleSourceFilter()
		m.clampCursor()
	case "a":
		m.cycleAdoptionFilter()
		m.clampCursor()
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
			m.detailOffset = 0
		}
	case "down", "j":
		if m.cursor+1 < len(m.filteredStatuses()) {
			m.cursor++
			m.detailOffset = 0
		}
	case "ctrl+u":
		step := m.visibleTableRows() / 2
		if step < 1 {
			step = 1
		}
		m.cursor -= step
		m.clampCursor()
	case "ctrl+d":
		step := m.visibleTableRows() / 2
		if step < 1 {
			step = 1
		}
		m.cursor += step
		m.clampCursor()
	case "home", "g":
		m.cursor = 0
		m.detailOffset = 0
	case "end", "G":
		if count := len(m.filteredStatuses()); count > 0 {
			m.cursor = count - 1
			m.detailOffset = 0
		}
	case "esc":
		m.query, m.stateFilter, m.sourceFilter, m.adoptionFilter, m.cursor, m.queryCursor = "", "", "", "", 0, 0
		m.detailOffset = 0
		m.message = "Search and filters cleared"
	case "x":
		statuses := m.actionStatuses()
		if len(statuses) == 0 {
			m.message = "No skill selected"
			break
		}
		message := "Planning deletion…"
		if len(statuses) > 1 {
			message = fmt.Sprintf("Planning removal of %d skills…", len(statuses))
		}
		m.mode, m.message = modeBusy, message
		return m, m.removePlanCmdForStatuses(statuses)
	}
	return m, nil
}

func (m *Model) View() tea.View {
	var builder strings.Builder
	width := m.width
	if width <= 0 {
		width = 100
	} else if width < 50 {
		width = 50
	}
	builder.WriteString(m.renderDashboard())
	if m.err != nil {
		builder.WriteString("\nError: " + m.err.Error() + "\n")
	}
	builder.WriteString("\n\n\n" + m.message + "\n")

	content := builder.String()
	cursorX, cursorY, cursorVisible := m.viewCursor(width)
	if modal, ok := m.renderModal(width); ok {
		var left, top int
		content, left, top = overlayModal(content, modal.content, width, m.viewHeight())
		if modal.cursorVisible {
			cursorX, cursorY, cursorVisible = left+modal.cursorX, top+modal.cursorY, true
		} else {
			cursorVisible = false
		}
	}

	view := tea.NewView(content)
	view.AltScreen = true
	if cursorVisible {
		view.Cursor = tea.NewCursor(cursorX, cursorY)
		view.Cursor.Shape = tea.CursorBlock
	}
	return view
}

func (m *Model) handlePaste(content string) (tea.Model, tea.Cmd) {
	content = sanitizeSingleLine(content)
	if content == "" {
		return m, nil
	}
	switch m.mode {
	case modeSearch:
		m.query, m.queryCursor = insertAt(m.query, m.queryCursor, content)
		m.clampCursor()
	case modeInput:
		if len(m.fields) > 0 {
			m.clearCompletions()
			current := &m.fields[m.field]
			current.value, current.cursor = insertAt(current.value, current.cursor, content)
			if current.pathCompletion {
				m.completeCurrentPath()
			}
		}
	}
	return m, nil
}

func (m *Model) statusCmd() tea.Cmd {
	return m.statusCmdWithLabel("")
}

func (m *Model) statusCmdWithLabel(successLabel string) tea.Cmd {
	if m.refreshCancel != nil {
		m.refreshCancel()
	}
	m.refreshCtx, m.refreshCancel = context.WithCancel(m.ctx)
	m.refreshGeneration++
	generation := m.refreshGeneration
	refreshCtx := m.refreshCtx
	return func() tea.Msg {
		configDiagnostics := config.HealthCheck(m.runtime.Host)
		statuses, err := m.runtime.Ledger.Status(refreshCtx)
		label := "Refresh complete"
		if hasStatusDiagnostic(statuses, ledger.DiagnosticSourceCheckTimeout) {
			label = "Refresh timed out; completed results are shown"
		}
		var adoptions map[string][]publish.Adoption
		var missingAdoptions map[string]map[string]bool
		repairNeeded := false
		if err == nil {
			adoptions, err = m.runtime.Publisher.Adoptions()
		}
		if err == nil {
			var missing map[string][]publish.Adoption
			missing, err = m.runtime.Publisher.MissingAdoptions(m.runtime.Host.Targets)
			missingAdoptions = adoptionTargetSet(missing)
		}
		if err == nil {
			var repairPlan publish.Plan
			repairPlan, err = m.runtime.Publisher.Plan(m.ctx, m.runtime.Host.Targets, publish.Options{RepairOnly: true})
			repairNeeded = repairPlan.HasChanges() || repairPlan.HasErrors()
		}
		if successLabel != "" && err == nil {
			label = successLabel
		}
		if len(configDiagnostics) > 0 && err == nil {
			label += fmt.Sprintf("; %d configuration warning%s", len(configDiagnostics), pluralSuffix(len(configDiagnostics)))
		}
		return statusMsg{generation: generation, statuses: statuses, adoptions: adoptions, missingAdoptions: missingAdoptions, repairNeeded: repairNeeded, configDiagnostics: configDiagnostics, label: label, err: err}
	}
}

func sourceCheckGroups(statuses []ledger.SkillStatus) [][]ledger.SkillStatus {
	groups := make([][]ledger.SkillStatus, 0)
	gitGroups := make(map[string]int)
	for _, status := range statuses {
		if status.State != domain.StateUnchecked || status.Source == nil {
			continue
		}
		if status.Source.Kind != domain.SourceGit {
			groups = append(groups, []ledger.SkillStatus{status})
			continue
		}
		source := status.Source
		ref, kind := source.Ref, source.RefKind
		if kind == domain.RefTag || kind == domain.RefCommit {
			ref, kind = source.Revision, domain.RefCommit
		}
		key := source.URL + "\x00" + string(kind) + "\x00" + ref
		index, ok := gitGroups[key]
		if !ok {
			index = len(groups)
			gitGroups[key] = index
			groups = append(groups, nil)
		}
		groups[index] = append(groups[index], status)
	}
	return groups
}

func adoptionTargetSet(adoptions map[string][]publish.Adoption) map[string]map[string]bool {
	result := make(map[string]map[string]bool, len(adoptions))
	for skill, skillAdoptions := range adoptions {
		result[skill] = make(map[string]bool, len(skillAdoptions))
		for _, adoption := range skillAdoptions {
			result[skill][adoption.TargetName] = true
		}
	}
	return result
}

func pluralSuffix(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

func hasStatusDiagnostic(statuses []ledger.SkillStatus, code string) bool {
	for _, status := range statuses {
		for _, diagnostic := range status.Diagnostics {
			if diagnostic.Code == code {
				return true
			}
		}
	}
	return false
}

func (m *Model) removePlanCmd(status ledger.SkillStatus) tea.Cmd {
	return m.removePlanCmdForStatuses([]ledger.SkillStatus{status})
}

func (m *Model) removePlanCmdForStatuses(statuses []ledger.SkillStatus) tea.Cmd {
	return func() tea.Msg {
		service := removal.Service{Ledger: m.runtime.Ledger, Publisher: m.runtime.Publisher, Targets: m.runtime.Host.Targets}
		names := make([]string, 0, len(statuses))
		for _, status := range statuses {
			names = append(names, status.Name)
		}
		plan, err := service.Plan(m.ctx, names)
		if err != nil {
			return plannedMsg{err: err}
		}
		for _, status := range statuses {
			if sourceCannotUpdate(status.State) && status.Source != nil {
				message := "The configured source is unavailable. Removing this skill may delete the only available copy."
				if status.State == domain.StateUnbound {
					message = "The local source is not configured on this machine. Removing this skill deletes this machine's ledger copy."
				} else if status.Source.Kind == domain.SourceLocal {
					message = "The recorded original source is missing. Removing this skill may delete the only available copy."
				}
				plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
					Code: diagnosticRemoveUnavailableSource, Severity: domain.SeverityWarning,
					Skill: status.Name, Message: message,
				})
			}
		}
		name := "remove " + fmt.Sprintf("%d skills", len(names))
		if len(names) == 1 {
			name = "Delete " + names[0]
		}
		pending := &pendingOperation{name: name, plan: plan.Plan, removalSkills: append([]string(nil), names...), apply: func() error {
			return service.Apply(m.ctx, plan, true)
		}}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) copyPlanCmd(name string) tea.Cmd {
	return func() tea.Msg {
		plan, err := m.runtime.Ledger.PlanCopy(m.ctx, name)
		if err != nil {
			return plannedMsg{err: err}
		}
		pending := &pendingOperation{
			name: "copy " + name, plan: plan.Plan, copySkill: name,
			apply: func() error { return m.runtime.Ledger.ApplyCopy(m.ctx, plan, true) },
		}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) repairPlanCmd() tea.Cmd {
	return func() tea.Msg {
		plan, err := m.runtime.Publisher.Plan(m.ctx, m.runtime.Host.Targets, publish.Options{RepairOnly: true})
		if err != nil {
			return plannedMsg{err: err}
		}
		pending := &pendingOperation{name: "repair", plan: plan.Plan, apply: func() error {
			return m.runtime.Publisher.Apply(m.ctx, plan, true)
		}}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) adoptionPlanCmd(skill string, targets []string) tea.Cmd {
	return m.adoptionPlanCmdForSkills([]string{skill}, map[string][]string{skill: targets})
}

func (m *Model) adoptionPlanCmdForSkills(skills []string, selections map[string][]string) tea.Cmd {
	return func() tea.Msg {
		skills = append([]string(nil), skills...)
		sort.Strings(skills)
		plan, err := m.runtime.Publisher.Plan(m.ctx, m.runtime.Host.Targets, publish.Options{
			AdoptExact: true, OnlySkills: skills, SkillTargets: selections,
		})
		if err != nil {
			return plannedMsg{err: err}
		}
		name := fmt.Sprintf("adopt %d skills", len(skills))
		adoptionSkill := ""
		var adoptionTargets []string
		if len(skills) == 1 {
			adoptionSkill = skills[0]
			adoptionTargets = append([]string(nil), selections[skills[0]]...)
			name = "Adopt " + skills[0]
		}
		pending := &pendingOperation{
			name:            name,
			plan:            plan.Plan,
			adoptionSkill:   adoptionSkill,
			adoptionSkills:  append([]string(nil), skills...),
			adoptionTargets: adoptionTargets,
			adoptionChoices: cloneTargetSelections(selections),
			apply: func() error {
				return m.runtime.Publisher.Apply(m.ctx, plan, true)
			},
		}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) startAdoption() (tea.Model, tea.Cmd) {
	statuses := m.actionStatuses()
	if len(statuses) == 0 {
		m.message = "No skill selected"
		return m, nil
	}
	skills := make([]string, 0, len(statuses))
	adoptedBySkill := make(map[string]map[string]bool, len(statuses))
	for _, status := range statuses {
		skills = append(skills, status.Name)
		adopted := make(map[string]bool)
		for _, adoption := range m.adoptions[status.Name] {
			adopted[adoption.TargetName] = true
		}
		adoptedBySkill[status.Name] = adopted
	}
	choices := make([]targetChoice, 0, len(m.runtime.Host.Targets))
	for _, target := range m.runtime.Host.Targets {
		if target.Enabled {
			adoptedCount := 0
			choice := targetChoice{name: target.Name, path: target.Path}
			claimed := make(map[string]bool)
			for _, status := range statuses {
				name := statusTargetName(status)
				if claimed[name] {
					choice.disabledReason = "Selected skills have the same original name"
				}
				claimed[name] = true
				if adoptedBySkill[status.Name][target.Name] {
					adoptedCount++
					continue
				}
				if _, err := os.Lstat(filepath.Join(target.Path, statusTargetName(status))); err == nil {
					choice.disabledReason = "A skill with the same name already exists"
				} else if !os.IsNotExist(err) {
					choice.disabledReason = "The destination could not be checked"
				}
			}
			choice.selected = adoptedCount == len(statuses)
			choice.mixed = adoptedCount > 0 && adoptedCount < len(statuses)
			if choice.mixed {
				// A mixed target must remain selectable so the existing
				// adoptions can be removed, even if another marked skill has
				// an unmanaged entry at that target.
				choice.disabledReason = ""
			}
			choices = append(choices, choice)
		}
	}
	if len(choices) == 0 {
		m.message = "No enabled adoption targets are configured"
		return m, nil
	}
	if len(choices) == 1 && !choices[0].mixed {
		if choices[0].disabledReason != "" {
			label := skills[0]
			if len(skills) > 1 {
				label = fmt.Sprintf("%d marked skills", len(skills))
			}
			m.message = fmt.Sprintf("Cannot adopt %s to %s: %s", label, choices[0].name, choices[0].disabledReason)
			return m, nil
		}
		selections := make(map[string][]string, len(skills))
		for _, skill := range skills {
			if !choices[0].selected {
				selections[skill] = []string{choices[0].name}
			} else {
				selections[skill] = nil
			}
		}
		m.mode, m.message = modeBusy, "Applying adoption…"
		return m, m.adoptionPlanCmdForSkills(skills, selections)
	}
	m.mode = modeTargets
	m.targetSkill = skills[0]
	m.targetSkills = append([]string(nil), skills...)
	m.targets = choices
	m.targetCursor = -1
	for index, choice := range choices {
		if choice.disabledReason == "" {
			m.targetCursor = index
			break
		}
	}
	m.message = "Choose adoption targets"
	return m, nil
}

func (m *Model) targetSelections() map[string][]string {
	skills := m.targetSkills
	if len(skills) == 0 && m.targetSkill != "" {
		skills = []string{m.targetSkill}
	}
	selections := make(map[string][]string, len(skills))
	for _, skill := range skills {
		// Keep an explicit empty selection so deselecting every target
		// removes existing adoptions instead of preserving them.
		selections[skill] = nil
		existing := make(map[string]bool)
		for _, adoption := range m.adoptions[skill] {
			existing[adoption.TargetName] = true
		}
		for _, target := range m.targets {
			selected := target.selected
			if target.mixed || target.disabledReason != "" {
				selected = existing[target.name]
			}
			if selected {
				selections[skill] = append(selections[skill], target.name)
			}
		}
	}
	return selections
}

func cloneTargetSelections(source map[string][]string) map[string][]string {
	cloned := make(map[string][]string, len(source))
	for skill, targets := range source {
		cloned[skill] = append([]string(nil), targets...)
	}
	return cloned
}

func (m *Model) moveTargetCursor(step int) {
	for index := m.targetCursor + step; index >= 0 && index < len(m.targets); index += step {
		if m.targets[index].disabledReason == "" {
			m.targetCursor = index
			return
		}
	}
}

func (m *Model) updatePlanCmd(names []string, overwrite bool) tea.Cmd {
	return func() tea.Msg {
		plan, err := m.runtime.Ledger.PlanUpdates(m.ctx, names, ledger.ImportOptions{OverwriteDiverged: overwrite})
		if err != nil {
			return plannedMsg{err: err}
		}
		name := "update all"
		if len(names) == 1 {
			name = "update " + names[0]
		}
		overwriteSkill := ""
		if overwrite && len(names) == 1 {
			name = "overwrite " + names[0]
			overwriteSkill = names[0]
		}
		pending := &pendingOperation{name: name, plan: plan.Plan, cleanup: plan.Close, overwriteSkill: overwriteSkill, apply: func() error {
			return m.runtime.Ledger.ApplyImport(m.ctx, plan, true)
		}}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) undoOverwritePlanCmd(name string) tea.Cmd {
	return func() tea.Msg {
		plan, err := m.runtime.Ledger.PlanUndoOverwrite(m.ctx, name)
		if err != nil {
			return plannedMsg{err: err}
		}
		backup := plan.Backup
		pending := &pendingOperation{
			name: "undo overwrite " + name, plan: plan.Plan, undoBackup: &backup,
			apply: func() error { return m.runtime.Ledger.ApplyUndoOverwrite(m.ctx, plan, true) },
		}
		return plannedMsg{pending: pending}
	}
}

func (m *Model) finishInput() tea.Cmd {
	if m.inputKind == inputRename || m.inputKind == inputImportNames {
		return m.finishNameInput()
	}
	fields := append([]field(nil), m.fields...)
	kind := m.inputKind
	pending := m.pending
	m.fields = nil
	m.completionCache = nil
	if kind == inputLocalSourceIDs {
		m.pending = nil
	}
	m.mode = modeBusy
	m.message = "Planning import…"
	return func() tea.Msg {
		var plan ledger.ImportPlan
		var err error
		switch kind {
		case inputLocalPath:
			path, expandErr := expandTildePath(strings.TrimSpace(fields[0].value))
			if expandErr != nil {
				return plannedMsg{err: expandErr}
			}
			plan, err = m.runtime.Ledger.PlanLocalImport(m.ctx, []string{path}, ledger.ImportOptions{})
			if err != nil {
				return plannedMsg{err: err}
			}
			return plannedMsg{pending: m.localImportPending(plan, []string{path}, false)}
		case inputLocalSourceIDs:
			if pending == nil || len(fields) != len(pending.localSources) {
				return plannedMsg{err: fmt.Errorf("local source proposal is no longer available")}
			}
			proposed := append([]config.LocalSource(nil), pending.localSources...)
			for index := range fields {
				proposed[index].ID = strings.TrimSpace(fields[index].value)
			}
			if pending.cleanup != nil {
				pending.cleanup()
			}
			plan, err = m.runtime.Ledger.PlanLocalImport(m.ctx, pending.localImportPaths, ledger.ImportOptions{ProposedLocalSources: proposed})
			if err != nil {
				return plannedMsg{err: err}
			}
			return plannedMsg{pending: m.localImportPending(plan, pending.localImportPaths, true)}
		case inputGit:
			subpath := strings.TrimSpace(fields[3].value)
			if subpath == "" {
				subpath = "."
			}
			gitURL, expandErr := expandTildePath(strings.TrimSpace(fields[0].value))
			if expandErr != nil {
				return plannedMsg{err: expandErr}
			}
			plan, err = m.runtime.Ledger.PlanGitImport(m.ctx, gitsource.Request{
				URL: gitURL, RefKind: domain.RefKind(strings.TrimSpace(fields[1].value)),
				Ref: strings.TrimSpace(fields[2].value), Subpath: subpath,
			}, ledger.ImportOptions{})
		default:
			return plannedMsg{err: fmt.Errorf("unknown import input")}
		}
		if err != nil {
			return plannedMsg{err: err}
		}
		return plannedMsg{pending: m.importPending(plan, nil, nil, true)}
	}
}

func (m *Model) localImportPending(plan ledger.ImportPlan, paths []string, sourceIDsConfirmed bool) *pendingOperation {
	return m.importPending(plan, paths, func(selected *ledger.ImportPlan) error {
		if len(selected.LocalSources) > 0 {
			configFile := m.runtime.ConfigFile
			if configFile == "" {
				defaultPaths, pathErr := config.DefaultPaths()
				if pathErr != nil {
					return pathErr
				}
				configFile = defaultPaths.ConfigFile
			}
			if _, saveErr := config.AddLocalSources(configFile, m.runtime.Host, selected.LocalSources); saveErr != nil {
				return fmt.Errorf("save local source binding: %w", saveErr)
			}
			selected.LocalSources = nil
		}
		return m.runtime.Ledger.ApplyImport(m.ctx, *selected, true)
	}, sourceIDsConfirmed)
}

func (m *Model) importPending(plan ledger.ImportPlan, paths []string, apply func(*ledger.ImportPlan) error, sourceIDsConfirmed bool) *pendingOperation {
	selectedPlan := plan
	pending := &pendingOperation{
		name:               "import",
		plan:               plan.Plan,
		localSources:       append([]config.LocalSource(nil), plan.LocalSources...),
		localImportPaths:   append([]string(nil), paths...),
		sourceIDsConfirmed: sourceIDsConfirmed,
		importPlan:         &selectedPlan,
	}
	pending.cleanup = selectedPlan.Close
	if apply == nil {
		apply = func(selected *ledger.ImportPlan) error {
			return m.runtime.Ledger.ApplyImport(m.ctx, *selected, true)
		}
	}
	pending.apply = func() error { return apply(pending.importPlan) }
	return pending
}

func importSkillChoices(plan ledger.ImportPlan) []importSkillChoice {
	choices := make([]importSkillChoice, 0, len(plan.Actions)+len(plan.Diagnostics))
	seen := make(map[string]bool, len(plan.Actions)+len(plan.Diagnostics))
	for _, action := range plan.Actions {
		choice := importSkillChoice{name: action.Skill, kind: action.Kind, selected: action.Kind != domain.ActionNoop}
		if action.Kind == domain.ActionNoop {
			choice.disabledReason = "already imported"
		}
		choices = append(choices, choice)
		seen[action.Skill] = true
	}
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code != ledger.DiagnosticImportSkippedConflict || seen[diagnostic.Skill] {
			continue
		}
		choices = append(choices, importSkillChoice{
			name: diagnostic.Skill, disabledReason: "name collision",
		})
		seen[diagnostic.Skill] = true
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].name < choices[j].name })
	return choices
}

func (m *Model) openImportSkillPicker(choices []importSkillChoice) {
	m.importSkills = choices
	m.importCursor = 0
	for index, choice := range choices {
		if choice.disabledReason == "" {
			m.importCursor = index
			break
		}
	}
	m.importOffset = 0
	m.mode = modeImportSkills
	m.message = "Choose skills to import"
}

func (m *Model) moveImportCursor(step int) {
	for index := m.importCursor + step; index >= 0 && index < len(m.importSkills); index += step {
		if m.importSkills[index].disabledReason == "" {
			m.importCursor = index
			m.ensureImportCursorVisible()
			return
		}
	}
}

func (m *Model) selectImportSkills(selected map[string]bool) {
	if m.pending == nil || m.pending.importPlan == nil {
		return
	}
	filtered := *m.pending.importPlan
	filtered.Actions = filterImportActions(filtered.Actions, selected)
	filtered.Candidates = filterImportCandidates(filtered.Candidates, selected)
	filtered.Diagnostics = filterImportDiagnostics(filtered.Diagnostics, selected, m.importSkills)
	*m.pending.importPlan = filtered
	m.pending.plan = filtered.Plan
	m.pending.localSources = append([]config.LocalSource(nil), filtered.LocalSources...)
	m.importSkills = nil
	m.importCursor = 0
	m.importOffset = 0
}

func filterImportActions(actions []domain.Action, selected map[string]bool) []domain.Action {
	filtered := make([]domain.Action, 0, len(actions))
	for _, action := range actions {
		if action.Kind == domain.ActionNoop || selected[action.Skill] {
			filtered = append(filtered, action)
		}
	}
	return filtered
}

func filterImportCandidates(candidates []ledger.ImportCandidate, selected map[string]bool) []ledger.ImportCandidate {
	filtered := make([]ledger.ImportCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if selected[candidate.Skill.Name] {
			filtered = append(filtered, candidate)
		}
	}
	return filtered
}

func filterImportDiagnostics(diagnostics []domain.Diagnostic, selected map[string]bool, choices []importSkillChoice) []domain.Diagnostic {
	selectable := make(map[string]bool, len(choices))
	for _, choice := range choices {
		if choice.disabledReason == "" {
			selectable[choice.name] = true
		}
	}
	filtered := make([]domain.Diagnostic, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if !selectable[diagnostic.Skill] || selected[diagnostic.Skill] {
			filtered = append(filtered, diagnostic)
		}
	}
	return filtered
}

func (m *Model) openLocalSourceIDComposer(pending *pendingOperation) {
	m.inputKind = inputLocalSourceIDs
	m.fields = make([]field, len(pending.localSources))
	for index, source := range pending.localSources {
		m.fields[index] = field{value: source.ID, cursor: utf8.RuneCountInString(source.ID)}
	}
	m.field = 0
	m.mode = modeInput
	m.message = "Confirm or edit the portable local source ID"
}

func (m *Model) validateLocalSourceIDFields() error {
	if m.pending == nil || len(m.fields) != len(m.pending.localSources) {
		return fmt.Errorf("local source proposal is no longer available")
	}
	seen := make(map[string]bool, len(m.runtime.Host.LocalSources)+len(m.fields))
	for _, source := range m.runtime.Host.LocalSources {
		seen[source.ID] = true
	}
	for _, sourceField := range m.fields {
		id := strings.TrimSpace(sourceField.value)
		if err := domain.ValidateSkillName(id); err != nil {
			return fmt.Errorf("invalid source ID %q", id)
		}
		if seen[id] {
			return fmt.Errorf("source ID %q is already configured", id)
		}
		seen[id] = true
	}
	return nil
}

func (m *Model) applyCmd(pending *pendingOperation) tea.Cmd {
	return func() tea.Msg {
		err := pending.apply()
		if pending.cleanup != nil {
			pending.cleanup()
		}
		completionMessage := ""
		if skipped := skippedDivergedSkills(pending.plan); len(skipped) > 0 {
			completionMessage = skippedDivergedMessage(skipped, true)
		} else if skipped := skippedImportSkills(pending.plan); len(skipped) > 0 {
			completionMessage = skippedImportMessage(skipped, true)
		}
		return appliedMsg{label: pending.name, completionMessage: completionMessage, localSources: pending.localSources, err: err}
	}
}

func skippedDivergedSkills(plan domain.Plan) []string {
	skipped := make([]string, 0)
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == ledger.DiagnosticUpdateSkippedDiverged {
			skipped = append(skipped, diagnostic.Skill)
		}
	}
	sort.Strings(skipped)
	return skipped
}

func skippedImportSkills(plan domain.Plan) []string {
	skipped := make([]string, 0)
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == ledger.DiagnosticImportSkippedConflict {
			skipped = append(skipped, diagnostic.Skill)
		}
	}
	sort.Strings(skipped)
	return skipped
}

func skippedImportMessage(skills []string, completed bool) string {
	if len(skills) == 1 {
		if completed {
			return fmt.Sprintf("Import complete; skipped %s because it conflicts with the ledger", skills[0])
		}
		return fmt.Sprintf("No skills imported; skipped %s because it conflicts with the ledger", skills[0])
	}
	if completed {
		return fmt.Sprintf("Import complete; skipped %d skills that conflict with the ledger", len(skills))
	}
	return fmt.Sprintf("No skills imported; skipped %d skills that conflict with the ledger", len(skills))
}

func skippedDivergedMessage(skills []string, completed bool) string {
	if len(skills) == 1 {
		if completed {
			return fmt.Sprintf("Update complete; skipped %s — use o to overwrite it from its source", skills[0])
		}
		return fmt.Sprintf("%s is diverged; use o to overwrite it from its source", skills[0])
	}
	if completed {
		return fmt.Sprintf("Update complete; skipped %d diverged skills — use o on each to overwrite them", len(skills))
	}
	return fmt.Sprintf("%d skills are diverged; use o on each to overwrite them", len(skills))
}

func (m *Model) closePending() {
	if m.pending != nil && m.pending.cleanup != nil {
		m.pending.cleanup()
	}
	m.pending = nil
	m.confirmOffset = 0
	m.importSkills = nil
	m.importCursor = 0
	m.importOffset = 0
}

func renderPlan(plan domain.Plan) string {
	var builder strings.Builder
	for _, action := range plan.Actions {
		fmt.Fprintf(&builder, "  %s %s", action.Kind, action.Skill)
		if action.Target != "" {
			fmt.Fprintf(&builder, " → %s", action.Target)
		}
		if action.Detail != "" {
			fmt.Fprintf(&builder, " (%s)", action.Detail)
		}
		builder.WriteByte('\n')
	}
	for _, diagnostic := range plan.Diagnostics {
		line := fmt.Sprintf("  %s %s: %s", diagnostic.Severity, diagnostic.Skill, diagnostic.Message)
		if diagnostic.Severity == domain.SeverityWarning {
			line = warning(line)
		}
		builder.WriteString(line + "\n")
	}
	return builder.String()
}

func statusTargetName(status ledger.SkillStatus) string {
	if status.OriginalName != "" {
		return status.OriginalName
	}
	return status.Name
}
