package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
)

const backdropDim = "\x1b[2m"

type modalView struct {
	content       string
	cursorX       int
	cursorY       int
	cursorVisible bool
}

type helpRow struct {
	keys        string
	description string
}

func (m *Model) renderModal(viewWidth int) (modalView, bool) {
	switch {
	case m.mode == modeInput && len(m.fields) > 0:
		return m.renderInputModal(viewWidth), true
	case m.mode == modeConfirm && m.pending != nil:
		return m.renderConfirmModal(viewWidth), true
	case m.mode == modeImportSkills:
		return m.renderImportSkillsModal(viewWidth), true
	case m.mode == modeTargets:
		return m.renderTargetsModal(viewWidth), true
	case m.mode == modeHelp:
		return m.renderHelpModal(viewWidth), true
	case m.mode == modeHealth:
		return m.renderHealthModal(viewWidth), true
	case m.mode == modeSkillDocument:
		return m.renderSkillDocumentModal(viewWidth), true
	default:
		return modalView{}, false
	}
}

func (m *Model) renderImportSkillsModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 88)
	capacity := m.importSkillCapacity()
	m.ensureImportCursorVisible()
	end := m.importOffset + capacity
	if end > len(m.importSkills) {
		end = len(m.importSkills)
	}

	selected := 0
	importable := 0
	for _, skill := range m.importSkills {
		if skill.disabledReason == "" {
			importable++
		}
		if skill.selected {
			selected++
		}
	}
	title := fmt.Sprintf("Import skills: %d of %d importable selected", selected, importable)
	lines := []string{"Choose which discovered skills to import:", ""}
	for index := m.importOffset; index < end; index++ {
		skill := m.importSkills[index]
		marker := "  "
		if index == m.importCursor {
			marker = "› "
		}
		if skill.disabledReason != "" {
			prefix := muted(fmt.Sprintf("%s— %-*s ", marker, width-24, skill.name))
			reason := muted(skill.disabledReason)
			if strings.HasPrefix(skill.disabledReason, "name collision") {
				reason = caution(skill.disabledReason)
			}
			lines = append(lines, prefix+reason)
			continue
		}
		indicator := "—"
		if skill.selected {
			indicator = "✓"
		}
		kind := "new"
		if skill.kind == domain.ActionUpdate {
			kind = "update"
		}
		line := fmt.Sprintf("%s%s %-*s %s", marker, indicator, width-24, skill.name, kind)
		if index == m.importCursor {
			line = ansiStyleWithTerminalBackgroundForeground(pad(line, width-2), selectedRowBackground)
		} else if skill.selected {
			line = strings.Replace(line, indicator, success(indicator), 1)
		} else {
			line = strings.Replace(line, indicator, muted(indicator), 1)
		}
		lines = append(lines, line)
	}
	if len(m.importSkills) > capacity {
		lines = append(lines, muted(fmt.Sprintf("Showing %d–%d of %d", m.importOffset+1, end, len(m.importSkills))))
	}
	lines = append(lines, "", keybinding("Space")+" toggle · "+keybinding("M")+" all/none · "+keybinding("↑/↓")+" move · "+keybinding("Enter")+" import · "+keybinding("Esc")+" cancel")
	return modalView{content: modalBox(title, lines, width)}
}

func (m *Model) importSkillCapacity() int {
	capacity := m.viewHeight() - 7 // Border, prompt, spacers, range, and footer.
	if capacity < 1 {
		return 1
	}
	return capacity
}

func (m *Model) ensureImportCursorVisible() {
	capacity := m.importSkillCapacity()
	if m.importCursor < m.importOffset {
		m.importOffset = m.importCursor
	}
	if m.importCursor >= m.importOffset+capacity {
		m.importOffset = m.importCursor - capacity + 1
	}
	maximum := len(m.importSkills) - capacity
	if maximum < 0 {
		maximum = 0
	}
	if m.importOffset > maximum {
		m.importOffset = maximum
	}
	if m.importOffset < 0 {
		m.importOffset = 0
	}
}

func (m *Model) renderHealthModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 88)
	allLines := m.healthLines(width - 2)
	capacity := m.healthBodyCapacity()
	maxOffset := len(allLines) - capacity
	if maxOffset < 0 {
		maxOffset = 0
	}
	offset := m.healthOffset
	if offset > maxOffset {
		offset = maxOffset
	}
	if offset < 0 {
		offset = 0
	}
	end := offset + capacity
	if end > len(allLines) {
		end = len(allLines)
	}

	title := "Configuration health"
	footer := keybinding("Enter/Esc/q") + " close"
	if len(allLines) > capacity {
		title = fmt.Sprintf("Configuration health %d–%d of %d", offset+1, end, len(allLines))
		footer = keybinding("↑/↓") + " scroll · " + footer
	}
	lines := append([]string(nil), allLines[offset:end]...)
	lines = append(lines, "", footer)
	return modalView{content: modalBox(title, lines, width)}
}

func (m *Model) healthLines(width int) []string {
	lines := []string{"Configured paths that need attention:"}
	for _, diagnostic := range m.configDiagnostics {
		message := string(diagnostic.Severity) + ": " + diagnostic.Message
		wrapped := wrapLines([]string{message}, width)
		for index := range wrapped {
			switch diagnostic.Severity {
			case domain.SeverityWarning:
				wrapped[index] = caution(wrapped[index])
			case domain.SeverityError:
				wrapped[index] = warning(wrapped[index])
			}
		}
		lines = append(lines, wrapped...)
	}
	return lines
}

func (m *Model) healthBodyCapacity() int {
	capacity := m.viewHeight() - 4 // Border, spacer, and close hint.
	if capacity < 1 {
		return 1
	}
	return capacity
}

func (m *Model) maxHealthOffset() int {
	viewWidth := m.width
	if viewWidth <= 0 {
		viewWidth = 100
	} else if viewWidth < 50 {
		viewWidth = 50
	}
	maximum := len(m.healthLines(modalWidth(viewWidth, 88)-2)) - m.healthBodyCapacity()
	if maximum < 0 {
		return 0
	}
	return maximum
}

func (m *Model) moveHealth(delta int) {
	m.healthOffset += delta
	if m.healthOffset < 0 {
		m.healthOffset = 0
	}
	if maximum := m.maxHealthOffset(); m.healthOffset > maximum {
		m.healthOffset = maximum
	}
}

func (m *Model) renderHelpModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 94)
	allLines := m.helpLines(width - 2)
	capacity := m.helpBodyCapacity()
	maxOffset := len(allLines) - capacity
	if maxOffset < 0 {
		maxOffset = 0
	}
	offset := m.helpOffset
	if offset > maxOffset {
		offset = maxOffset
	}
	if offset < 0 {
		offset = 0
	}
	end := offset + capacity
	if end > len(allLines) {
		end = len(allLines)
	}

	title := "help"
	footer := keybinding("?/Esc/q") + " close"
	if len(allLines) > capacity {
		title = fmt.Sprintf("help %d–%d of %d", offset+1, end, len(allLines))
		footer = keybinding("↑/↓") + " scroll · " + footer
	}
	lines := append([]string(nil), allLines[offset:end]...)
	lines = append(lines, "", footer)
	return modalView{content: modalBox(title, lines, width)}
}

func (m *Model) helpLines(width int) []string {
	moveOne := "Move one skill."
	movePage := "Move half a page up or down."
	moveEdge := "Go to the first or last skill."
	paneKeys := "Enter"
	paneDescription := "Focus details."
	if m.dashboardPane == paneDetails {
		moveOne = "Scroll details by one line."
		movePage = "Scroll details by half a page."
		moveEdge = "Go to the top or bottom of details."
		paneKeys = "Esc"
		paneDescription = "Return focus to the skills list."
	}
	adoption := "Manage where the selected skill is adopted."
	removal := "Remove the selected skill from the ledger and adopted targets."
	if status, ok := m.selectedStatus(); ok {
		adoption = sentenceWithoutKey(m.adoptionHint(status.Name), "Space")
		if status.Source == nil {
			removal = "Delete the selected ledger-only skill and its adoptions."
		}
	} else {
		adoption = "Unavailable because no skill is selected."
		removal = "Unavailable because no skill is selected."
	}
	overwrite := "Available when the selected skill has diverged."
	if m.overwriteAvailable() {
		overwrite = "Replace the selected skill from its source, discarding ledger changes."
	}
	undoOverwrite := "Available after a divergent skill has been overwritten."
	if status, ok := m.selectedStatus(); ok && status.Backup != nil {
		undoOverwrite = "Restore the divergent files saved before the most recent overwrite."
	}
	copyDescription := "Available for an externally sourced skill."
	updateDescription := "Update the selected skill from its configured source."
	if status, ok := m.selectedStatus(); ok && status.Ownership == domain.OwnershipImported && status.Source != nil && status.State != domain.StateConflicted {
		copyDescription = "Keep its current ledger files as your own copy and stop tracking the external source."
	}
	if status, ok := m.selectedStatus(); ok {
		switch {
		case status.State == domain.StateUnbound:
			updateDescription = "Unavailable until the local source ID is configured on this machine."
		case status.State == domain.StateUnavailable && status.Source != nil && status.Source.Kind == domain.SourceLocal:
			updateDescription = "Unavailable because the original source is missing."
		case status.State == domain.StateUnavailable:
			updateDescription = "Unavailable because the configured source cannot be reached."
		case status.State == domain.StateDiverged:
			updateDescription = "Unavailable for a diverged skill; use o to overwrite it."
		default:
			updateDescription = sentenceWithoutKey(updateHint(status), "u")
		}
	}

	sections := []struct {
		title string
		rows  []helpRow
	}{
		{"Navigation", []helpRow{
			{"↑/↓ · j/k", moveOne},
			{"Ctrl+U/Ctrl+D", movePage},
			{"g/G · Home/End", moveEdge},
			{paneKeys, paneDescription},
		}},
		{"Filter & search", []helpRow{
			{"/", "Search skill names."},
			{"t", "Cycle through available states."},
			{"s", "Cycle through available sources."},
			{"a", "Show all, adopted, or not-adopted skills."},
		}},
		{"Mark skills", []helpRow{
			{"Tab", "Toggle the mark on the selected skill."},
			{"M", "Mark all skills, or clear all marks when all are marked."},
		}},
		{"Selected skill", []helpRow{
			{"r", "Rename the selected skill in the ledger."},
			{"v", "Read the selected skill's SKILL.md in a scrollable popup."},
			{"Space", adoption + " Uses marked skills when any are marked."},
			{"c", copyDescription},
			{"x", removal + " Uses marked skills when any are marked."},
			{"o", overwrite},
			{"z", undoOverwrite},
		}},
		{"Import", []helpRow{
			{"l", "Import from a local path."},
			{"e", "Import from an external Git source."},
		}},
		{"Commands", []helpRow{
			{"R", "Refresh local state and check configured sources."},
			{"u", updateDescription},
			{"U", "Update all eligible skills; skip diverged skills."},
			{"Ctrl+R", "Repair adopted links that differ from configured targets."},
		}},
		{"General", []helpRow{
			{"Esc", "In the skills list, clear the search and all filters."},
			{"?", "Open or close this help."},
			{"q · Ctrl+C", "Quit skill-ledger."},
		}},
	}
	lines := make([]string, 0, 25)
	for _, section := range sections {
		lines = append(lines, bold(section.title))
		for _, row := range section.rows {
			lines = append(lines, renderHelpRow(row, width)...)
		}
	}
	return lines
}

func renderHelpRow(row helpRow, width int) []string {
	keyWidth := 19
	if width < 62 {
		keyWidth = 15
	}
	descriptionWidth := width - keyWidth - 4
	if descriptionWidth < 8 {
		descriptionWidth = 8
	}
	descriptionLines := strings.Split(ansi.Wrap(row.description, descriptionWidth, ""), "\n")
	lines := make([]string, 0, len(descriptionLines))
	for index, description := range descriptionLines {
		keys := ""
		if index == 0 {
			keys = keybinding(row.keys)
		}
		lines = append(lines, "  "+pad(keys, keyWidth)+"  "+description)
	}
	return lines
}

func sentenceWithoutKey(value, key string) string {
	value = strings.TrimSpace(strings.TrimPrefix(value, key))
	if value == "" {
		return value
	}
	runes := []rune(value)
	if runes[0] >= 'a' && runes[0] <= 'z' {
		runes[0] -= 'a' - 'A'
	}
	return string(runes)
}

func (m *Model) helpBodyCapacity() int {
	capacity := m.viewHeight() - 4 // Border, spacer, and close hint.
	if capacity < 1 {
		return 1
	}
	return capacity
}

func (m *Model) maxHelpOffset() int {
	viewWidth := m.width
	if viewWidth <= 0 {
		viewWidth = 100
	} else if viewWidth < 50 {
		viewWidth = 50
	}
	maximum := len(m.helpLines(modalWidth(viewWidth, 94)-2)) - m.helpBodyCapacity()
	if maximum < 0 {
		return 0
	}
	return maximum
}

func (m *Model) helpPageStep() int {
	step := m.helpBodyCapacity() / 2
	if step < 1 {
		return 1
	}
	return step
}

func (m *Model) moveHelp(delta int) {
	m.helpOffset += delta
	if m.helpOffset < 0 {
		m.helpOffset = 0
	}
	if maximum := m.maxHelpOffset(); m.helpOffset > maximum {
		m.helpOffset = maximum
	}
}

func (m *Model) renderInputModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 88)
	lines := make([]string, 0, len(m.fields)+10)
	cursorY := 1 + m.field
	for index, field := range m.fields {
		marker := "  "
		if index == m.field {
			marker = activeComposerMarker
		}
		prefix := marker
		if field.label != "" {
			prefix += field.label + ": "
		}
		available := width - 2 - utf8.RuneCountInString(prefix)
		display, _ := editorWindow(field.value, field.cursor, available)
		lines = append(lines, prefix+display)
		if index == m.field && field.completionOpen {
			lines = append(lines, completionLines(field, width-2, 7)...)
		}
	}
	if (m.inputKind == inputLocalSourceIDs || m.inputKind == inputRename || m.inputKind == inputImportNames) && m.err != nil {
		lines = append(lines, "")
		for _, line := range wrappedFlushStatement("Error: "+m.err.Error(), width-2, true) {
			lines = append(lines, line)
		}
	}
	if m.completionOpen() {
		lines = append(lines, "", keybinding("↑/↓")+" / "+keybinding("Ctrl+P/Ctrl+N")+" select · "+keybinding("Tab/Shift+Tab")+" cycle · "+keybinding("Enter")+" accept · "+keybinding("Esc")+" close suggestions")
	} else if m.inputKind == inputLocalSourceIDs || m.inputKind == inputRename || m.inputKind == inputImportNames {
		lines = append(lines, "", keybinding("←/→")+" edit · "+keybinding("↑/↓")+" fields · "+keybinding("Enter")+" continue · "+keybinding("Esc")+" cancel")
	} else {
		lines = append(lines, "", "Type for suggestions · "+keybinding("Tab")+" reopen · "+keybinding("←/→")+" edit · "+keybinding("↑/↓")+" fields · "+keybinding("Enter")+" next · "+keybinding("Esc")+" cancel")
	}
	field := m.fields[m.field]
	prefixWidth := 2
	if field.label != "" {
		prefixWidth += utf8.RuneCountInString(field.label) + 2
	}
	available := width - 2 - prefixWidth
	_, cursorColumn := editorWindow(field.value, field.cursor, available)
	title := "Import from local path:"
	if m.inputKind == inputRename || m.inputKind == inputImportNames {
		title = "Choose ledger name (2–64 characters):"
	}
	if m.inputKind == inputGit {
		title = "import external"
	} else if m.inputKind == inputLocalSourceIDs {
		title = "Choose local source ID:"
	}
	return modalView{
		content:       modalBox(title, lines, width),
		cursorX:       1 + prefixWidth + cursorColumn,
		cursorY:       cursorY,
		cursorVisible: true,
	}
}

const maxConfirmBodyLines = 20

func (m *Model) renderConfirmModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 88)
	title, allLines, borderColor := m.confirmTitleAndLines(width)
	capacity := m.confirmBodyCapacity()
	offset := clampScrollOffset(m.confirmOffset, len(allLines), capacity)
	visible := visibleLines(allLines, offset, capacity)

	footer := keybinding("Enter/y") + " apply · " + keybinding("n/Esc") + " cancel"
	if m.pending.plan.HasErrors() {
		footer = "Blocked by errors · " + keybinding("n/Esc") + " return"
	}
	if len(allLines) > capacity {
		footer = keybinding("↑/↓") + " scroll · " + footer
	}
	return modalView{content: confirmModalBox(title, visible, footer, width, len(allLines), offset, borderColor)}
}

func (m *Model) confirmTitleAndLines(width int) (string, []string, int) {
	title := "Confirm: " + m.pending.name
	lines := renderPlanLines(m.pending.plan, width-2)
	ledgerOnly := hasDiagnostic(m.pending.plan, "remove_ledger_only_skill")
	unavailableSource := hasDiagnostic(m.pending.plan, diagnosticRemoveUnavailableSource)
	diverged := hasDiagnostic(m.pending.plan, ledger.DiagnosticRemoveDiverged)
	removalSkills := m.pending.removalSkills
	if len(removalSkills) == 0 {
		removalSkills = removalSkillsFromPlan(m.pending.plan)
	}
	if m.pending.adoptionSkill != "" {
		title = "Confirm: adopt " + m.pending.adoptionSkill
		lines = m.renderAdoptionSummary(m.pending.adoptionSkill, m.pending.adoptionTargets, m.pending.plan, width-2)
	} else if len(m.pending.adoptionSkills) > 1 {
		title = fmt.Sprintf("Confirm: adopt %d skills", len(m.pending.adoptionSkills))
		lines = renderBatchAdoptionSummary(m.pending.adoptionSkills, m.pending.adoptionChoices, m.pending.plan, width-2)
	} else if m.pending.overwriteSkill != "" {
		title = "Confirm: overwrite " + m.pending.overwriteSkill
		lines = renderOverwriteSummary(m.pending.plan, width-2)
	} else if m.pending.undoBackup != nil {
		title = "Confirm: undo overwrite " + m.pending.undoBackup.Name
		lines = renderUndoOverwriteSummary(*m.pending.undoBackup, width-2)
	} else if m.pending.copySkill != "" {
		title = "Confirm: copy " + m.pending.copySkill
		lines = renderCopySummary(m.pending.copySkill, width-2)
	} else if m.pending.name == "update all" || strings.HasPrefix(m.pending.name, "update ") {
		lines = renderUpdateSummary(m.pending.plan, width-2)
	} else if m.pending.name == "import" {
		lines = renderImportSummary(m.pending.plan, width-2)
		lines = appendLocalSourceSummary(lines, m.pending.localSources, width-2)
	} else if m.pending.name == "repair" {
		lines = m.renderRepairSummary(m.pending.plan, width-2)
	} else if len(removalSkills) > 0 {
		if len(removalSkills) == 1 {
			skill := removalSkills[0]
			verb := "remove"
			if hasSkillDiagnostic(m.pending.plan, "remove_ledger_only_skill", skill) {
				verb = "delete"
			}
			title = "Confirm: " + verb + " " + skill
			lines = m.renderRemovalSummary(skill, m.pending.plan, width-2, verb == "delete")
		} else {
			title = fmt.Sprintf("Confirm: remove %d skills", len(removalSkills))
			lines = m.renderBatchRemovalSummary(removalSkills, m.pending.plan, width-2)
		}
	}
	borderColor := keybindingForeground
	if ledgerOnly || unavailableSource || diverged || m.pending.overwriteSkill != "" {
		borderColor = warningForeground
	}
	return title, lines, borderColor
}

func (m *Model) confirmBodyCapacity() int {
	capacity := m.viewHeight() - 8 // Top/bottom margin (4) plus borders, spacer, and footer (4).
	if capacity > maxConfirmBodyLines {
		capacity = maxConfirmBodyLines
	}
	if capacity < 1 {
		return 1
	}
	return capacity
}

func (m *Model) maxConfirmOffset() int {
	if m.pending == nil {
		return 0
	}
	viewWidth := m.width
	if viewWidth <= 0 {
		viewWidth = 100
	} else if viewWidth < 50 {
		viewWidth = 50
	}
	_, lines, _ := m.confirmTitleAndLines(modalWidth(viewWidth, 88))
	return maximumScrollOffset(len(lines), m.confirmBodyCapacity())
}

func (m *Model) confirmPageStep() int {
	step := m.confirmBodyCapacity() / 2
	if step < 1 {
		return 1
	}
	return step
}

func (m *Model) moveConfirm(delta int) {
	m.confirmOffset += delta
	if m.confirmOffset < 0 {
		m.confirmOffset = 0
	}
	if maximum := m.maxConfirmOffset(); m.confirmOffset > maximum {
		m.confirmOffset = maximum
	}
}

func (m *Model) renderRepairSummary(plan domain.Plan, width int) []string {
	type actionGroup struct {
		heading string
		items   []string
	}
	groups := []actionGroup{
		{heading: "Will create missing links:"},
		{heading: "Will repair links:"},
		{heading: "Will remove obsolete links:"},
		{heading: "Will forget missing links:"},
	}
	current := 0
	for _, action := range plan.Actions {
		if action.Kind == domain.ActionNoop {
			current++
			continue
		}
		item := action.Skill
		if action.Target != "" {
			destination := m.targetNameForLink(action.Target)
			if destination == "" {
				destination = filepath.Dir(filepath.Clean(action.Target))
			}
			item += " → " + destination
		}
		group := 1
		switch action.Kind {
		case domain.ActionCreate:
			group = 0
		case domain.ActionRemove:
			group = 2
			if strings.Contains(action.Detail, "forget missing") {
				group = 3
			}
		}
		groups[group].items = append(groups[group].items, item)
	}

	lines := make([]string, 0, len(plan.Actions)+len(plan.Diagnostics)+8)
	for _, group := range groups {
		if len(group.items) == 0 {
			continue
		}
		sort.Strings(group.items)
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, group.heading)
		for _, item := range group.items {
			lines = append(lines, wrappedFlushBullet(item, width)...)
		}
	}
	if current > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		label := "links"
		if current == 1 {
			label = "link"
		}
		lines = append(lines, muted(fmt.Sprintf("Already correct: %d %s.", current, label)))
	}
	for _, diagnostic := range plan.Diagnostics {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		message := diagnostic.Message
		if diagnostic.Skill != "" {
			message = diagnostic.Skill + " — " + message
		}
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		wrapped := wrappedFlushStatement(label+message, width, diagnostic.Severity == domain.SeverityError)
		if diagnostic.Severity == domain.SeverityWarning {
			for index := range wrapped {
				wrapped[index] = caution(wrapped[index])
			}
		}
		lines = append(lines, wrapped...)
	}
	return lines
}

func appendLocalSourceSummary(lines []string, sources []config.LocalSource, width int) []string {
	if len(sources) == 0 {
		return lines
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	lines = append(lines, "Will add to this machine's host config:")
	for _, source := range sources {
		lines = append(lines, wrappedFlushBullet(source.ID+" — "+source.Path, width)...)
	}
	return lines
}

func renderBatchAdoptionSummary(skills []string, selections map[string][]string, plan domain.Plan, width int) []string {
	sorted := append([]string(nil), skills...)
	sort.Strings(sorted)
	lines := []string{"Adoption settings for marked skills:"}
	for _, skill := range sorted {
		targets := append([]string(nil), selections[skill]...)
		sort.Strings(targets)
		value := skill + " — not adopted"
		if len(targets) > 0 {
			value = skill + " — " + strings.Join(targets, ", ")
		}
		lines = append(lines, wrappedFlushBullet(value, width)...)
	}
	for _, diagnostic := range plan.Diagnostics {
		message := diagnostic.Message
		if diagnostic.Skill != "" {
			message = diagnostic.Skill + " — " + message
		}
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		lines = append(lines, "")
		lines = append(lines, wrappedFlushStatement(label+message, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func renderCopySummary(skill string, width int) []string {
	paragraphs := []string{
		"Keep the current ledger files for " + skill + " as your own copy.",
		"Its external source will be removed. Future updates will no longer be available from that source.",
		"Existing adoptions will remain unchanged.",
	}
	lines := make([]string, 0, len(paragraphs)+2)
	for index, paragraph := range paragraphs {
		if index > 0 {
			lines = append(lines, "")
		}
		wrapped := wrappedFlushStatement(paragraph, width, false)
		if index == 1 {
			for line := range wrapped {
				wrapped[line] = caution(wrapped[line])
			}
		}
		lines = append(lines, wrapped...)
	}
	return lines
}

func renderImportSummary(plan domain.Plan, width int) []string {
	created := make([]string, 0)
	updated := make([]string, 0)
	current := 0
	for _, action := range plan.Actions {
		switch action.Kind {
		case domain.ActionCreate:
			label := action.Skill
			if strings.HasPrefix(action.Detail, "import package ") {
				original := strings.TrimPrefix(action.Detail, "import package ")
				if original != action.Skill {
					label += " (target name: " + original + ")"
				}
			}
			created = append(created, label)
		case domain.ActionUpdate:
			updated = append(updated, action.Skill)
		case domain.ActionNoop:
			current++
		}
	}
	sort.Strings(created)
	sort.Strings(updated)

	lines := make([]string, 0, len(created)+len(updated)+8)
	appendSkills := func(label string, skills []string) {
		if len(skills) == 0 {
			return
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, label+":")
		for _, skill := range skills {
			lines = append(lines, wrappedFlushBullet(skill, width)...)
		}
	}
	appendSkills("Will import", created)
	appendSkills("Will update", updated)
	if current > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		label := "skills"
		if current == 1 {
			label = "skill"
		}
		lines = append(lines, muted(fmt.Sprintf("Already current: %d %s.", current, label)))
	}

	skipped := make([]domain.Diagnostic, 0)
	remaining := make([]domain.Diagnostic, 0)
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == ledger.DiagnosticImportSkippedConflict {
			skipped = append(skipped, diagnostic)
		} else {
			remaining = append(remaining, diagnostic)
		}
	}
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].Skill < skipped[j].Skill })
	if len(skipped) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, caution("Skipped:"))
		for _, diagnostic := range skipped {
			value := diagnostic.Skill + " — " + readableImportConflict(diagnostic.Message)
			for _, line := range wrappedFlushBullet(value, width) {
				lines = append(lines, caution(line))
			}
		}
	}
	for _, diagnostic := range remaining {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		message := diagnostic.Message
		if diagnostic.Skill != "" {
			message = diagnostic.Skill + " — " + message
		}
		styled := wrappedFlushStatement(message, width, false)
		if diagnostic.Severity == domain.SeverityWarning {
			for index := range styled {
				styled[index] = caution(styled[index])
			}
		}
		lines = append(lines, styled...)
	}
	return lines
}

func readableImportConflict(message string) string {
	switch {
	case strings.Contains(message, "different provenance"):
		return "already tracked from another source"
	case strings.Contains(message, "unmanaged or native"):
		return "already exists in the ledger"
	case strings.Contains(message, "diverged"):
		return "has ledger changes; overwrite is required"
	case strings.Contains(message, "tracked but missing"):
		return "tracked ledger copy is missing"
	case strings.Contains(message, "is invalid"):
		return "existing ledger copy is invalid"
	default:
		return message
	}
}

func renderUpdateSummary(plan domain.Plan, width int) []string {
	updates := make([]string, 0)
	current := 0
	for _, action := range plan.Actions {
		switch action.Kind {
		case domain.ActionUpdate:
			updates = append(updates, action.Skill)
		case domain.ActionNoop:
			current++
		}
	}
	sort.Strings(updates)

	lines := make([]string, 0, len(updates)+8)
	if len(updates) > 0 {
		lines = append(lines, "Will update:")
		for _, skill := range updates {
			lines = append(lines, wrappedFlushBullet(skill, width)...)
		}
	}
	if current > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		label := "skills"
		if current == 1 {
			label = "skill"
		}
		lines = append(lines, muted(fmt.Sprintf("Already current: %d %s.", current, label)))
	}

	var overwrite, unavailable []domain.Diagnostic
	var remaining []domain.Diagnostic
	packageFiles := make(map[string][]string)
	var packageSkills []string
	for _, diagnostic := range plan.Diagnostics {
		if file, ok := ledger.PackageFileFromDiagnostic(diagnostic); ok {
			if _, seen := packageFiles[diagnostic.Skill]; !seen {
				packageSkills = append(packageSkills, diagnostic.Skill)
			}
			packageFiles[diagnostic.Skill] = append(packageFiles[diagnostic.Skill], file)
			continue
		}
		switch diagnostic.Code {
		case ledger.DiagnosticUpdateSkippedDiverged:
			overwrite = append(overwrite, diagnostic)
		case "source_unavailable", "local_source_unconfigured":
			unavailable = append(unavailable, diagnostic)
		default:
			remaining = append(remaining, diagnostic)
		}
	}
	sort.Slice(overwrite, func(i, j int) bool { return overwrite[i].Skill < overwrite[j].Skill })
	sort.Slice(unavailable, func(i, j int) bool { return unavailable[i].Skill < unavailable[j].Skill })

	if len(overwrite) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, caution("Requires overwrite:"))
		for _, diagnostic := range overwrite {
			bullet := wrappedFlushBullet(diagnostic.Skill+" — use o to overwrite it from its source", width)
			for _, line := range bullet {
				lines = append(lines, caution(line))
			}
		}
	}
	if len(unavailable) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, caution("Source unavailable:"))
		for _, diagnostic := range unavailable {
			bullet := wrappedFlushBullet(diagnostic.Skill+" — "+diagnostic.Message, width)
			for _, line := range bullet {
				lines = append(lines, caution(line))
			}
		}
	}
	for _, diagnostic := range remaining {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		message := diagnostic.Message
		if diagnostic.Skill != "" {
			message = diagnostic.Skill + " — " + message
		}
		styled := wrappedFlushStatement(message, width, false)
		if diagnostic.Severity == domain.SeverityWarning {
			for index := range styled {
				styled[index] = caution(styled[index])
			}
		}
		lines = append(lines, styled...)
	}
	// Package files come last and without blank lines between them: a large
	// package would otherwise push warnings out of view.
	sort.Strings(packageSkills)
	for _, skill := range packageSkills {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		files := packageFiles[skill]
		lines = append(lines, wrappedFlushStatement(fmt.Sprintf("Files in %s (%d):", skill, len(files)), width, false)...)
		for _, file := range files {
			lines = append(lines, wrappedFlushBullet(file, width)...)
		}
	}
	return lines
}

func renderOverwriteSummary(plan domain.Plan, width int) []string {
	lines := wrappedFlushStatement("Ledger changes will be replaced.", width, true)
	lines = append(lines, wrappedFlushStatement("The skill will be replaced from its configured source.", width, false)...)
	lines = append(lines, wrappedFlushStatement("The divergent version can be restored for 7 days with z.", width, false)...)
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == "overwrite_diverged" {
			continue
		}
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		lines = append(lines, "")
		lines = append(lines, wrappedFlushStatement(label+diagnostic.Message, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func renderUndoOverwriteSummary(backup ledger.OverwriteBackup, width int) []string {
	when := backup.OverwrittenAt.Local().Format("Jan 2, 2006 at 15:04 MST")
	lines := wrappedFlushStatement("The divergent skill was overwritten on "+when+".", width, false)
	lines = append(lines, wrappedFlushStatement("Its saved divergent files will be restored and the backup will be removed.", width, false)...)
	lines = append(lines, "")
	lines = append(lines, wrappedFlushStatement("After restoring, consider using c to copy the skill and make it your own.", width, false)...)
	return lines
}

func (m *Model) renderAdoptionSummary(skill string, targets []string, plan domain.Plan, width int) []string {
	selected := append([]string(nil), targets...)
	sort.Strings(selected)
	lines := make([]string, 0, len(selected)+4)
	if len(selected) > 0 {
		lines = append(lines, "Available to:")
		for _, target := range selected {
			lines = append(lines, wrappedFlushBullet(target, width)...)
		}
	}

	selectedSet := make(map[string]bool, len(selected))
	for _, target := range selected {
		selectedSet[target] = true
	}
	removed := make([]string, 0)
	for _, adoption := range m.adoptions[skill] {
		if adoption.TargetName != "" && !selectedSet[adoption.TargetName] {
			removed = append(removed, adoption.TargetName)
		}
	}
	sort.Strings(removed)
	if len(removed) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "Removed from:")
		for _, target := range removed {
			lines = append(lines, wrappedFlushBullet(target, width)...)
		}
	}

	for _, diagnostic := range plan.Diagnostics {
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, wrappedFlushStatement(label+diagnostic.Message, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func hasDiagnostic(plan domain.Plan, code string) bool {
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func removalSkillsFromPlan(plan domain.Plan) []string {
	seen := make(map[string]bool)
	skills := make([]string, 0)
	for _, action := range plan.Actions {
		if action.Kind == domain.ActionRemove && strings.Contains(action.Detail, "package") && strings.Contains(action.Detail, "ledger") && !seen[action.Skill] {
			skills = append(skills, action.Skill)
			seen[action.Skill] = true
		}
	}
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == "remove_ledger_only_skill" && diagnostic.Skill != "" && !seen[diagnostic.Skill] {
			skills = append(skills, diagnostic.Skill)
			seen[diagnostic.Skill] = true
		}
	}
	sort.Strings(skills)
	return skills
}

func hasSkillDiagnostic(plan domain.Plan, code, skill string) bool {
	for _, diagnostic := range plan.Diagnostics {
		if diagnostic.Code == code && diagnostic.Skill == skill {
			return true
		}
	}
	return false
}

func (m *Model) renderRemovalSummary(skill string, plan domain.Plan, width int, ledgerOnly bool) []string {
	verb := "removed"
	if ledgerOnly {
		verb = "deleted"
	}
	lines := wrappedFlushStatement("The ledger package will be "+verb+".", width, false)

	destinations := m.removalDestinations(skill, plan)
	if len(destinations) > 0 {
		lines = append(lines, "", "Will also be removed from:")
		for _, destination := range destinations {
			lines = append(lines, wrappedFlushBullet(destination, width)...)
		}
	}
	for _, diagnostic := range plan.Diagnostics {
		message := diagnostic.Message
		if diagnostic.Code == "remove_ledger_only_skill" {
			message = "No external source is recorded. Removing this skill may delete the only available copy."
		}
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		lines = append(lines, "")
		lines = append(lines, wrappedFlushStatement(label+message, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func (m *Model) renderBatchRemovalSummary(skills []string, plan domain.Plan, width int) []string {
	sorted := append([]string(nil), skills...)
	sort.Strings(sorted)
	lines := []string{"The following ledger packages will be removed:"}
	for _, skill := range sorted {
		lines = append(lines, wrappedFlushBullet(skill, width)...)
	}

	destinations := make([]string, 0)
	for _, skill := range sorted {
		for _, destination := range m.removalDestinations(skill, plan) {
			destinations = append(destinations, skill+" — "+destination)
		}
	}
	if len(destinations) > 0 {
		lines = append(lines, "", "Will also be removed from:")
		for _, destination := range destinations {
			lines = append(lines, wrappedFlushBullet(destination, width)...)
		}
	}

	for _, diagnostic := range plan.Diagnostics {
		message := diagnostic.Message
		if diagnostic.Code == "remove_ledger_only_skill" {
			message = "No external source is recorded. Removing this skill may delete the only available copy."
		}
		if diagnostic.Skill != "" {
			message = diagnostic.Skill + " — " + message
		}
		severity := string(diagnostic.Severity)
		if severity == "" {
			severity = "note"
		}
		label := strings.ToUpper(severity[:1]) + severity[1:] + ": "
		lines = append(lines, "")
		lines = append(lines, wrappedFlushStatement(label+message, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func (m *Model) removalDestinations(skill string, plan domain.Plan) []string {
	destinations := make([]string, 0)
	seenLabels := make(map[string]bool)
	seenPaths := make(map[string]bool)
	for _, adoption := range m.adoptions[skill] {
		path := filepath.Clean(adoption.Path)
		seenPaths[path] = true
		if adoption.TargetName != "" && !seenLabels[adoption.TargetName] {
			destinations = append(destinations, adoption.TargetName)
			seenLabels[adoption.TargetName] = true
		}
	}
	for _, action := range plan.Actions {
		if action.Skill != skill || action.Target == "" || !strings.Contains(action.Detail, "managed link") {
			continue
		}
		path := filepath.Clean(action.Target)
		if seenPaths[path] {
			continue
		}
		label := m.targetNameForLink(path)
		if label == "" {
			label = path
		}
		if !seenLabels[label] {
			destinations = append(destinations, label)
			seenLabels[label] = true
		}
		seenPaths[path] = true
	}
	sort.Strings(destinations)
	return destinations
}

func (m *Model) targetNameForLink(path string) string {
	parent := filepath.Dir(filepath.Clean(path))
	for _, target := range m.runtime.Host.Targets {
		if filepath.Clean(target.Path) == parent {
			return target.Name
		}
	}
	return ""
}

func wrappedFlushStatement(value string, width int, useWarningColor bool) []string {
	wrapped := strings.Split(ansi.Wrap(value, width-4, "/"), "\n")
	if useWarningColor {
		for index := range wrapped {
			wrapped[index] = warning(wrapped[index])
		}
	}
	return wrapped
}

func wrappedFlushBullet(value string, width int) []string {
	wrapped := strings.Split(ansi.Wrap(value, width-6, "/"), "\n")
	for index, line := range wrapped {
		prefix := "    "
		if index == 0 {
			prefix = "  • "
		}
		wrapped[index] = prefix + line
	}
	return wrapped
}

func renderPlanLines(plan domain.Plan, width int) []string {
	if width < 8 {
		width = 8
	}
	lines := make([]string, 0, len(plan.Actions)+len(plan.Diagnostics))
	for _, action := range plan.Actions {
		line := fmt.Sprintf("%s %s", action.Kind, action.Skill)
		if action.Target != "" {
			line += " → " + action.Target
		}
		if action.Detail != "" {
			line += " (" + action.Detail + ")"
		}
		lines = append(lines, wrappedPlanLines(line, width, false)...)
	}
	for _, diagnostic := range plan.Diagnostics {
		line := fmt.Sprintf("%s %s: %s", diagnostic.Severity, diagnostic.Skill, diagnostic.Message)
		lines = append(lines, wrappedPlanLines(line, width, diagnostic.Severity == domain.SeverityWarning)...)
	}
	return lines
}

func wrappedPlanLines(value string, width int, useWarningColor bool) []string {
	// Leave room for a two-cell continuation indent. Slashes are useful wrap
	// points for the long filesystem paths that commonly appear in plans.
	wrapped := strings.Split(ansi.Wrap(value, width-4, "/"), "\n")
	for index, line := range wrapped {
		prefix := "  "
		if index == 0 {
			prefix = ""
		}
		wrapped[index] = prefix + line
		if useWarningColor {
			wrapped[index] = warning(wrapped[index])
		}
	}
	return wrapped
}

func (m *Model) renderTargetsModal(viewWidth int) modalView {
	width := modalWidth(viewWidth, 88)
	skills := m.targetSkills
	if len(skills) == 0 && m.targetSkill != "" {
		skills = []string{m.targetSkill}
	}
	prompt := "Choose where this skill should be adopted:"
	title := "Adopt: " + m.targetSkill
	if len(skills) > 1 {
		prompt = fmt.Sprintf("Choose where %d marked skills should be adopted:", len(skills))
		title = fmt.Sprintf("Adopt: %d skills", len(skills))
	}
	lines := []string{prompt, ""}
	for index, target := range m.targets {
		marker := "  "
		if index == m.targetCursor && target.disabledReason == "" {
			marker = "› "
		}
		if target.disabledReason != "" {
			line := muted(fmt.Sprintf("%s— %-12s ", marker, target.name)) + warning(target.disabledReason)
			lines = append(lines, strings.Split(ansi.Wrap(line, width-2, ""), "\n")...)
			continue
		}
		indicator := "—"
		if target.mixed {
			indicator = "≈"
		} else if target.selected {
			indicator = "✓"
		}
		line := fmt.Sprintf("%s%s %-12s %s", marker, indicator, target.name, target.path)
		if index == m.targetCursor && target.disabledReason == "" {
			line = ansiStyleWithTerminalBackgroundForeground(pad(line, width-2), selectedRowBackground)
		} else if target.selected {
			line = strings.Replace(line, indicator, success(indicator), 1)
		} else if target.mixed {
			line = strings.Replace(line, indicator, caution(indicator), 1)
		} else {
			line = strings.Replace(line, indicator, muted(indicator), 1)
		}
		lines = append(lines, line)
	}
	lines = append(lines, "", keybinding("Space")+" toggle · "+keybinding("a")+" all/none · "+keybinding("↑/↓")+" move · "+keybinding("Enter")+" apply · "+keybinding("Esc")+" cancel")
	return modalView{content: modalBox(title, lines, width)}
}

func modalWidth(viewWidth, preferred int) int {
	width := preferred
	if width > viewWidth-4 {
		width = viewWidth - 4
	}
	if width < 8 {
		width = 8
	}
	return width
}

func modalBox(title string, lines []string, width int) string {
	return modalBoxWithBorder(title, lines, width, keybindingForeground)
}

func modalBoxWithBorder(title string, lines []string, width, borderColor int) string {
	if width < 8 {
		width = 8
	}
	topLabel := "─ " + title + " "
	if utf8.RuneCountInString(topLabel) > width-2 {
		topLabel = "─"
	}
	top := "┌" + topLabel + strings.Repeat("─", width-2-utf8.RuneCountInString(topLabel)) + "┐"
	bottom := "└" + strings.Repeat("─", width-2) + "┘"
	var out strings.Builder
	out.WriteString(ansiForeground(top, borderColor))
	for _, line := range lines {
		out.WriteByte('\n')
		out.WriteString(ansiForeground("│", borderColor) + pad(line, width-2) + ansiForeground("│", borderColor))
	}
	out.WriteByte('\n')
	out.WriteString(ansiForeground(bottom, borderColor))
	return out.String()
}

func confirmModalBox(title string, bodyLines []string, footer string, width, total, offset, borderColor int) string {
	if width < 8 {
		width = 8
	}
	topLabel := "─ " + title + " "
	if utf8.RuneCountInString(topLabel) > width-2 {
		topLabel = "─"
	}
	top := "┌" + topLabel + strings.Repeat("─", width-2-utf8.RuneCountInString(topLabel)) + "┐"
	bottom := "└" + strings.Repeat("─", width-2) + "┘"
	border := ansiForeground("│", borderColor)

	var out strings.Builder
	out.WriteString(ansiForeground(top, borderColor))
	for row, line := range bodyLines {
		out.WriteByte('\n')
		out.WriteString(border + pad(line, width-2) + scrollBorderWithColor(row, len(bodyLines), total, offset, borderColor))
	}
	out.WriteByte('\n')
	out.WriteString(border + pad("", width-2) + border)
	out.WriteByte('\n')
	out.WriteString(border + pad(footer, width-2) + border)
	out.WriteByte('\n')
	out.WriteString(ansiForeground(bottom, borderColor))
	return out.String()
}

func overlayModal(background, modal string, width, height int) (string, int, int) {
	backgroundLines := strings.Split(strings.TrimSuffix(background, "\n"), "\n")
	if height < len(backgroundLines) {
		height = len(backgroundLines)
	}
	for len(backgroundLines) < height {
		backgroundLines = append(backgroundLines, "")
	}
	modalLines := strings.Split(modal, "\n")
	modalWidth := 0
	for _, line := range modalLines {
		if lineWidth := ansi.StringWidth(line); lineWidth > modalWidth {
			modalWidth = lineWidth
		}
	}
	left := (width - modalWidth) / 2
	if left < 0 {
		left = 0
	}
	top := (height - len(modalLines)) / 2
	if top < 0 {
		top = 0
	}

	for row := range backgroundLines {
		line := pad(ansi.Truncate(backgroundLines[row], width, ""), width)
		if row >= top && row < top+len(modalLines) {
			modalLine := pad(modalLines[row-top], modalWidth)
			backgroundLines[row] = dimBackdrop(ansi.Cut(line, 0, left)) + modalLine + dimBackdrop(ansi.Cut(line, left+modalWidth, width))
			continue
		}
		backgroundLines[row] = dimBackdrop(line)
	}
	return strings.Join(backgroundLines, "\n"), left, top
}

func dimBackdrop(value string) string {
	// Dashboard styles reset all attributes, which would otherwise leave
	// parts of the modal backdrop undimmed.
	value = strings.ReplaceAll(value, ansiReset, ansiReset+backdropDim)
	return backdropDim + value + ansiReset
}

func (m *Model) viewHeight() int {
	if m.height <= 0 {
		return 30
	}
	if m.height < 16 {
		return 16
	}
	return m.height
}
