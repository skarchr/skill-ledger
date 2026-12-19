package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
)

var stateFilters = []domain.State{
	"", domain.StateCurrent, domain.StateRefreshing, domain.StateUnchecked, domain.StateNative,
	domain.StateOutdated, domain.StateDiverged, domain.StateUnbound, domain.StateUnavailable, domain.StateConflicted,
}

var sourceFilters = []string{"", "ledger", string(domain.SourceLocal), string(domain.SourceGit)}

const selectedRowBackground = 4
const footerGroupWidth = len("Navigation")
const activeComposerMarker = "> "
const markColumnWidth = 6

func footerGroupLabel(label string) string {
	return muted(fmt.Sprintf("%-*s:", footerGroupWidth, label))
}

func (m *Model) filteredStatuses() []ledger.SkillStatus {
	query := strings.ToLower(strings.TrimSpace(m.query))
	filtered := make([]ledger.SkillStatus, 0, len(m.statuses))
	for _, status := range m.statuses {
		if query != "" && !strings.Contains(strings.ToLower(status.Name), query) {
			continue
		}
		if m.stateFilter != "" && status.State != m.stateFilter {
			continue
		}
		if m.sourceFilter != "" && sourceLabel(status) != m.sourceFilter {
			continue
		}
		adopted := len(m.adoptions[status.Name]) > 0
		if m.adoptionFilter == "yes" && !adopted {
			continue
		}
		if m.adoptionFilter == "no" && adopted {
			continue
		}
		filtered = append(filtered, status)
	}
	return filtered
}

func (m *Model) selectedStatus() (ledger.SkillStatus, bool) {
	filtered := m.filteredStatuses()
	if len(filtered) == 0 {
		return ledger.SkillStatus{}, false
	}
	index := m.cursor
	if index < 0 {
		index = 0
	}
	if index >= len(filtered) {
		index = len(filtered) - 1
	}
	return filtered[index], true
}

func (m *Model) actionStatuses() []ledger.SkillStatus {
	if len(m.markedSkills) == 0 {
		if status, ok := m.selectedStatus(); ok {
			return []ledger.SkillStatus{status}
		}
		return nil
	}
	statuses := make([]ledger.SkillStatus, 0, len(m.markedSkills))
	for _, status := range m.statuses {
		if m.markedSkills[status.Name] {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

func (m *Model) toggleMarkedSkill() {
	status, ok := m.selectedStatus()
	if !ok {
		m.message = "No skill selected"
		return
	}
	if m.markedSkills == nil {
		m.markedSkills = make(map[string]bool)
	}
	if m.markedSkills[status.Name] {
		delete(m.markedSkills, status.Name)
		m.message = "Unmarked " + status.Name
		return
	}
	m.markedSkills[status.Name] = true
	m.message = "Marked " + status.Name
}

func (m *Model) toggleAllMarkedSkills() {
	if len(m.statuses) == 0 {
		m.message = "No skills to mark"
		return
	}
	allMarked := true
	for _, status := range m.statuses {
		if !m.markedSkills[status.Name] {
			allMarked = false
			break
		}
	}
	if allMarked {
		m.markedSkills = nil
		m.message = "Cleared all marks"
		return
	}
	m.markedSkills = make(map[string]bool, len(m.statuses))
	for _, status := range m.statuses {
		m.markedSkills[status.Name] = true
	}
	m.message = fmt.Sprintf("Marked all %d skills", len(m.statuses))
}

func (m *Model) pruneMarkedSkills() {
	if len(m.markedSkills) == 0 {
		return
	}
	available := make(map[string]bool, len(m.statuses))
	for _, status := range m.statuses {
		available[status.Name] = true
	}
	for skill := range m.markedSkills {
		if !available[skill] {
			delete(m.markedSkills, skill)
		}
	}
}

func (m *Model) clampCursor() {
	count := len(m.filteredStatuses())
	if count == 0 {
		m.cursor = 0
	} else if m.cursor >= count {
		m.cursor = count - 1
	} else if m.cursor < 0 {
		m.cursor = 0
	}
	m.detailOffset = 0
}

func (m *Model) cycleStateFilter() {
	available := map[domain.State]bool{}
	for _, status := range m.statuses {
		available[status.State] = true
	}
	options := []domain.State{""}
	for _, filter := range stateFilters[1:] {
		if available[filter] {
			options = append(options, filter)
		}
	}
	index := 0
	for i, filter := range options {
		if filter == m.stateFilter {
			index = (i + 1) % len(options)
			break
		}
	}
	m.stateFilter = options[index]
	m.cursor = 0
	m.detailOffset = 0
	m.message = "State filter: " + filterLabel(string(m.stateFilter))
}

func (m *Model) cycleSourceFilter() {
	available := map[string]bool{}
	for _, status := range m.statuses {
		available[sourceLabel(status)] = true
	}
	options := []string{""}
	for _, filter := range sourceFilters[1:] {
		if available[filter] {
			options = append(options, filter)
		}
	}
	index := 0
	for i, filter := range options {
		if filter == m.sourceFilter {
			index = (i + 1) % len(options)
			break
		}
	}
	m.sourceFilter = options[index]
	m.cursor = 0
	m.detailOffset = 0
	m.message = "Source filter: " + filterLabel(m.sourceFilter)
}

func (m *Model) cycleAdoptionFilter() {
	switch m.adoptionFilter {
	case "":
		m.adoptionFilter = "yes"
	case "yes":
		m.adoptionFilter = "no"
	default:
		m.adoptionFilter = ""
	}
	m.cursor = 0
	m.detailOffset = 0
	m.message = "Adopted filter: " + filterLabel(m.adoptionFilter)
}

func sourceLabel(status ledger.SkillStatus) string {
	if status.Source == nil {
		return "ledger"
	}
	return string(status.Source.Kind)
}

func stateLabel(status ledger.SkillStatus) string {
	if status.State == domain.StateUnavailable && status.Source != nil && status.Source.Kind == domain.SourceLocal {
		return "source missing"
	}
	return string(status.State)
}

func tableStateLabel(status ledger.SkillStatus) string {
	if status.State == domain.StateUnavailable && status.Source != nil && status.Source.Kind == domain.SourceLocal {
		return "missing"
	}
	return string(status.State)
}

func filterLabel(value string) string {
	if value == "" {
		return "all"
	}
	return value
}

func (m *Model) renderDashboard() string {
	width, height := m.width, m.height
	if width <= 0 {
		width = 100
	} else if width < 50 {
		width = 50
	}
	if height <= 0 {
		height = 30
	} else if height < 16 {
		height = 16
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Skill-ledger  %s\n", m.runtime.Host.LedgerPath)
	filterText := m.filterText()
	searchWidth := m.searchPanelWidth(width)
	search := m.query
	if m.mode == modeSearch {
		search, _ = editorWindow(m.query, m.queryCursor, searchWidth-6)
	} else if search == "" {
		search = muted("Search skills…")
	}
	searchPrefix := "  " + keybinding("/") + " "
	if m.mode == modeSearch {
		searchPrefix = "  " + activeComposerMarker
	}
	if m.filtersStacked(width) {
		out.WriteString(boxFocused("Search", []string{searchPrefix + search}, searchWidth, m.mode == modeSearch))
		out.WriteByte('\n')
		out.WriteString(box("Filters", []string{filterText}, searchWidth))
	} else {
		out.WriteString(joinHorizontal(
			boxFocused("Search", []string{searchPrefix + search}, searchWidth, m.mode == modeSearch),
			box("Filters", []string{filterText}, width-searchWidth-1),
		))
	}
	out.WriteByte('\n')

	contentHeight := height - 14
	if width < 100 {
		contentHeight = height - 18
	}
	if contentHeight < 8 {
		contentHeight = 8
	}
	if width >= 100 {
		tableWidth := width * 2 / 3
		detailWidth := width - tableWidth - 1
		filteredCount := len(m.filteredStatuses())
		columns := m.tableColumns(tableWidth - 2)
		tableRows := contentHeight - 2
		tableStart := m.tableStart(tableRows)
		details := m.detailLines(detailWidth - 2)
		detailStart := clampScrollOffset(m.detailOffset, len(details), contentHeight-2)
		out.WriteString(joinHorizontal(
			tableBox(m.tableLines(tableRows, tableWidth-2), tableWidth, contentHeight, filteredCount, len(m.statuses), m.skillsHaveFocus(), columns, tableStart, m.skillsHaveFocus()),
			scrollBox("Details", visibleLines(details, detailStart, contentHeight-2), detailWidth, contentHeight, len(details), detailStart, m.detailsHaveFocus()),
		))
	} else {
		panelHeight := contentHeight / 2
		if panelHeight < 4 {
			panelHeight = 4
		}
		columns := m.tableColumns(width - 2)
		tableRows := panelHeight - 2
		tableStart := m.tableStart(tableRows)
		out.WriteString(tableBox(m.tableLines(tableRows, width-2), width, panelHeight, len(m.filteredStatuses()), len(m.statuses), m.skillsHaveFocus(), columns, tableStart, m.skillsHaveFocus()))
		out.WriteByte('\n')
		details := m.detailLines(width - 2)
		detailStart := clampScrollOffset(m.detailOffset, len(details), panelHeight-2)
		out.WriteString(scrollBox("Details", visibleLines(details, detailStart, panelHeight-2), width, panelHeight, len(details), detailStart, m.detailsHaveFocus()))
	}
	out.WriteByte('\n')
	switch m.mode {
	case modeSearch:
		out.WriteString("Type to search · " + keybinding("←/→") + " move · " + keybinding("Home/End") + " · " + keybinding("Backspace/Delete") + " · " + keybinding("Enter/Esc") + " finish · " + keybinding("Cmd+V") + " paste")
	case modeBusy:
		out.WriteString("Working… · " + keybinding("q") + " quit")
	default:
		out.WriteString(m.renderNavigationHints() + "\n")
		out.WriteString(m.renderSelectionHints() + "\n")
		out.WriteString(footerGroupLabel("Import") + " " + keybinding("l") + " local · " + keybinding("e") + " external\n")
		commands := footerGroupLabel("Commands") + " " + keybinding("M") + " mark all · " + keybinding("R") + " refresh · " + keybinding("U") + " update all"
		if m.repairNeeded {
			commands += " · " + keybinding("Ctrl+R") + " repair"
		}
		out.WriteString(commands)
	}
	return out.String()
}

func (m *Model) renderNavigationHints() string {
	if m.detailsHaveFocus() {
		return footerGroupLabel("Navigation") + " " + keybinding("↑/↓") + " / " + keybinding("j/k") + " scroll · " + keybinding("Ctrl+U/Ctrl+D") + " half-page · " + keybinding("g/G") + " top/bottom · " + keybinding("Esc") + " skills · " + keybinding("?") + " help · " + keybinding("q") + " quit"
	}
	return footerGroupLabel("Navigation") + " " + keybinding("↑/↓") + " / " + keybinding("j/k") + " move · " + keybinding("Ctrl+U/Ctrl+D") + " half-page · " + keybinding("g/G") + " first/last · " + keybinding("Enter") + " details · " + keybinding("?") + " help · " + keybinding("q") + " quit"
}

func (m *Model) renderSelectionHints() string {
	if count := len(m.markedSkills); count > 0 {
		hints := []string{keybinding("r") + " rename", keybinding("v") + " view", keybinding("Space") + " adoption", keybinding("x") + " remove"}
		if status, ok := m.selectedStatus(); ok && status.Backup != nil {
			hints = append(hints, keybinding("z")+" undo overwrite")
		}
		if !m.detailsHaveFocus() {
			hints = append(hints, keybinding("Tab")+" toggle")
		}
		return footerGroupLabel("Selection") + fmt.Sprintf(" %d marked · ", count) + strings.Join(hints, " · ")
	}
	status, ok := m.selectedStatus()
	if !ok {
		return footerGroupLabel("Selection") + " " + muted("no skill selected")
	}
	hints := []string{keybinding("r") + " rename", keybinding("v") + " view", keybinding("Space") + " " + m.adoptionActionLabel(status.Name)}
	if status.Ownership == domain.OwnershipImported && status.Source != nil {
		if status.State != domain.StateConflicted {
			hints = append(hints, keybinding("c")+" copy")
		}
		if status.State == domain.StateDiverged {
			hints = append(hints, keybinding("o")+" overwrite")
		} else if !sourceCannotUpdate(status.State) {
			hints = append(hints, keybinding("u")+" update")
		}
	}
	if status.Backup != nil {
		hints = append(hints, keybinding("z")+" undo overwrite")
	}
	removeLabel := "remove"
	if status.Source == nil {
		removeLabel = "delete"
	}
	hints = append(hints, keybinding("x")+" "+removeLabel)
	if !m.detailsHaveFocus() {
		hints = append(hints, keybinding("Tab")+" mark")
	}
	return footerGroupLabel("Selection") + " " + strings.Join(hints, " · ")
}

func (m *Model) adoptionActionLabel(skill string) string {
	enabled := make([]config.Target, 0, len(m.runtime.Host.Targets))
	for _, target := range m.runtime.Host.Targets {
		if target.Enabled {
			enabled = append(enabled, target)
		}
	}
	if len(enabled) == 0 {
		return "adoption unavailable"
	}
	adopted := make(map[string]bool, len(m.adoptions[skill]))
	for _, adoption := range m.adoptions[skill] {
		adopted[adoption.TargetName] = true
	}
	if len(enabled) == 1 {
		if adopted[enabled[0].Name] {
			return "remove from " + enabled[0].Name
		}
		return "adopt to " + enabled[0].Name
	}
	for _, target := range enabled {
		if adopted[target.Name] {
			return "change adoption"
		}
	}
	return "choose adoption"
}

func (m *Model) overwriteAvailable() bool {
	status, ok := m.selectedStatus()
	return ok && status.State == domain.StateDiverged
}

func (m *Model) skillsHaveFocus() bool {
	return m.mode == modeDashboard && m.dashboardPane == paneSkills
}

func (m *Model) detailsHaveFocus() bool {
	return m.mode == modeDashboard && m.dashboardPane == paneDetails
}

func (m *Model) visibleTableRows() int {
	width, height := m.width, m.height
	if width <= 0 {
		width = 100
	} else if width < 50 {
		width = 50
	}
	if height <= 0 {
		height = 30
	} else if height < 16 {
		height = 16
	}
	contentHeight := height - 14
	if width < 100 {
		contentHeight = height - 18
		panelHeight := contentHeight / 2
		if panelHeight < 4 {
			panelHeight = 4
		}
		return panelHeight - 2
	}
	if contentHeight < 8 {
		contentHeight = 8
	}
	return contentHeight - 2
}

func (m *Model) detailViewport() (width, rows int) {
	terminalWidth, terminalHeight := m.width, m.height
	if terminalWidth <= 0 {
		terminalWidth = 100
	} else if terminalWidth < 50 {
		terminalWidth = 50
	}
	if terminalHeight <= 0 {
		terminalHeight = 30
	} else if terminalHeight < 16 {
		terminalHeight = 16
	}
	contentHeight := terminalHeight - 14
	if terminalWidth < 100 {
		contentHeight = terminalHeight - 18
		panelHeight := contentHeight / 2
		if panelHeight < 4 {
			panelHeight = 4
		}
		return terminalWidth - 2, panelHeight - 2
	}
	if contentHeight < 8 {
		contentHeight = 8
	}
	tableWidth := terminalWidth * 2 / 3
	return terminalWidth - tableWidth - 3, contentHeight - 2
}

func (m *Model) maxDetailOffset() int {
	width, rows := m.detailViewport()
	return maximumScrollOffset(len(m.detailLines(width)), rows)
}

func (m *Model) detailPageStep() int {
	_, rows := m.detailViewport()
	step := rows / 2
	if step < 1 {
		return 1
	}
	return step
}

func (m *Model) moveDetails(delta int) {
	m.detailOffset += delta
	if m.detailOffset < 0 {
		m.detailOffset = 0
	}
	if maximum := m.maxDetailOffset(); m.detailOffset > maximum {
		m.detailOffset = maximum
	}
}

func (m *Model) searchPanelWidth(width int) int {
	filterText := m.filterText()
	searchWidth := width - ansi.StringWidth(filterText) - 7
	if searchWidth < 24 {
		return width - 4
	}
	return searchWidth
}

func (m *Model) filtersStacked(width int) bool {
	return width-ansi.StringWidth(m.filterText())-7 < 24
}

func (m *Model) filterText() string {
	state := "s" + keybinding("t") + "ate"
	source := keybinding("s") + "ource"
	adopted := keybinding("a") + "dopted"
	return fmt.Sprintf("%s: %s  %s: %s  %s: %s", state, filterLabel(string(m.stateFilter)), source, filterLabel(m.sourceFilter), adopted, filterLabel(m.adoptionFilter))
}

func (m *Model) tableLines(maxRows, width int) []string {
	if maxRows < 1 {
		maxRows = 1
	}
	filtered := m.filteredStatuses()
	columns := m.tableColumns(width)
	if len(filtered) == 0 {
		if !m.statusesLoaded {
			return []string{"  Loading skills…"}
		}
		if len(m.statuses) == 0 {
			return []string{"  No skills found."}
		}
		return []string{"  No skills match the current search and filters."}
	}
	lines := make([]string, 0, maxRows)
	rowCount := maxRows
	start := 0
	if m.cursor >= rowCount {
		start = m.cursor - rowCount + 1
	}
	end := start + rowCount
	if end > len(filtered) {
		end = len(filtered)
	}
	for index := start; index < end; index++ {
		status := filtered[index]
		marker := " "
		if index == m.cursor {
			marker = "›"
		}
		stateValue := tableStateLabel(status)
		state := pad(stateValue, columns.state)
		selectedHighlight := index == m.cursor && m.skillsHaveFocus()
		if !selectedHighlight {
			if status.State == domain.StateUnbound {
				state = muted(state)
			} else if isCautionState(stateValue) {
				state = caution(state)
			}
		}
		name := marker + " "
		if columns.marked {
			symbol := "○"
			if m.markedSkills[status.Name] {
				symbol = "●"
			}
			name += "  " + symbol + "   "
		}
		parts := []string{name + pad(status.Name, columns.name), state, pad(sourceLabel(status), 9), pad(m.adoptionIndicators(status.Name, selectedHighlight), columns.adopted)}
		if columns.description > 0 {
			description := status.Description
			if description == "" {
				description = "—"
			}
			parts = []string{parts[0], pad(description, columns.description), parts[1], parts[2], parts[3]}
		}
		lines = append(lines, strings.Join(parts, "  "))
	}
	return lines
}

func (m *Model) adoptionIndicators(skill string, selectedHighlight bool) string {
	adopted := make(map[string]bool, len(m.adoptions[skill]))
	for _, adoption := range m.adoptions[skill] {
		adopted[adoption.TargetName] = true
	}
	indicators := make([]string, 0, len(m.runtime.Host.Targets))
	for _, target := range m.runtime.Host.Targets {
		indicator := "—"
		if adopted[target.Name] {
			indicator = "✓"
			if !selectedHighlight {
				indicator = success(indicator)
			}
		} else if m.missingAdoptions[skill][target.Name] {
			indicator = "×"
			if !selectedHighlight {
				indicator = warning(indicator)
			}
		} else if !selectedHighlight {
			indicator = muted(indicator)
		}
		indicators = append(indicators, indicator)
	}
	return strings.Join(indicators, " ")
}

func (m *Model) tableStart(rowCount int) int {
	if rowCount < 1 {
		rowCount = 1
	}
	start := 0
	if m.cursor >= rowCount {
		start = m.cursor - rowCount + 1
	}
	maximum := maximumScrollOffset(len(m.filteredStatuses()), rowCount)
	if start > maximum {
		return maximum
	}
	return start
}

func isCautionState(state string) bool {
	return state == "missing" || state == string(domain.StateDiverged) || state == string(domain.StateOutdated)
}

type tableColumnLayout struct {
	name        int
	description int
	state       int
	adopted     int
	marked      bool
}

func (m *Model) tableColumns(contentWidth int) tableColumnLayout {
	preferredName := len("name")
	for _, status := range m.statuses {
		if width := ansi.StringWidth(status.Name); width > preferredName {
			preferredName = width
		}
	}
	if preferredName < 12 {
		preferredName = 12
	} else if preferredName > 30 {
		preferredName = 30
	}
	stateWidth := len("State")
	for _, status := range m.statuses {
		if width := ansi.StringWidth(tableStateLabel(status)); width > stateWidth {
			stateWidth = width
		}
	}
	adoptedWidth := len("Adopted")
	if indicatorWidth := len(m.runtime.Host.Targets)*2 - 1; indicatorWidth > adoptedWidth {
		adoptedWidth = indicatorWidth
	}
	marked := len(m.markedSkills) > 0
	if marked {
		contentWidth -= markColumnWidth
	}
	columns := calculateTableColumnsWithWidths(contentWidth, preferredName, stateWidth, adoptedWidth)
	columns.marked = marked
	return columns
}

func calculateTableColumns(contentWidth, preferredName int) tableColumnLayout {
	return calculateTableColumnsWithWidths(contentWidth, preferredName, len("unbound"), len("Adopted"))
}

func calculateTableColumnsWithWidths(contentWidth, preferredName, stateWidth, adoptedWidth int) tableColumnLayout {
	const (
		descriptionSeparator   = 2
		minimumDescriptionSize = len("description")
		minimumNameSize        = 8
		rightPadding           = 2
	)
	fixedWidth := 17 + stateWidth + adoptedWidth + rightPadding
	remaining := contentWidth - fixedWidth - preferredName
	if remaining >= descriptionSeparator+minimumDescriptionSize {
		return tableColumnLayout{name: preferredName, description: remaining - descriptionSeparator, state: stateWidth, adopted: adoptedWidth}
	}
	nameWidth := contentWidth - fixedWidth
	if nameWidth < minimumNameSize {
		nameWidth = minimumNameSize
	}
	return tableColumnLayout{name: nameWidth, state: stateWidth, adopted: adoptedWidth}
}

func tableBox(lines []string, width, height, shown, total int, highlightSelection bool, columns tableColumnLayout, scrollOffset int, active bool) string {
	if width < 8 {
		width = 8
	}
	if height < 3 {
		height = 3
	}
	top := borderRunes(width, '┌', '┐')
	nameStart := 2
	if columns.marked {
		nameStart += markColumnWidth
	}
	overlayBorderLegend(top, nameStart, "Name")
	stateStart := columns.name + 4
	if columns.marked {
		stateStart += markColumnWidth
	}
	if columns.description > 0 {
		overlayBorderLegend(top, columns.name+4+nameStart-2, "Description")
		stateStart += columns.description + 2
	}
	overlayBorderLegend(top, stateStart, "State")
	sourceStart := stateStart + columns.state + 2
	overlayBorderLegend(top, sourceStart, "Source")
	overlayBorderLegend(top, sourceStart+11, "Adopted")
	bottom := borderRunes(width, '└', '┘')
	count := fmt.Sprintf("Skills %d/%d", shown, total)
	overlayBorderLegend(bottom, width-1-utf8.RuneCountInString(count)-2, count)

	var out strings.Builder
	out.WriteString(borderStyle(string(top), active))
	out.WriteByte('\n')
	for index := 0; index < height-2; index++ {
		line := ""
		if index < len(lines) {
			line = lines[index]
		}
		row := pad(line, width-2)
		if highlightSelection && strings.HasPrefix(line, "›") {
			row = ansiStyleWithTerminalBackgroundForeground(row, selectedRowBackground)
		}
		out.WriteString(borderStyle("│", active) + row + scrollBorder(index, height-2, shown, scrollOffset, active))
		if index < height-3 {
			out.WriteByte('\n')
		}
	}
	out.WriteByte('\n')
	out.WriteString(borderStyle(string(bottom), active))
	return out.String()
}

func borderRunes(width int, left, right rune) []rune {
	line := []rune(strings.Repeat("─", width))
	line[0], line[width-1] = left, right
	return line
}

func overlayBorderLegend(line []rune, start int, label string) {
	legend := []rune(" " + label + " ")
	if start < 1 {
		start = 1
	}
	if start+len(legend) > len(line)-1 {
		start = len(line) - 1 - len(legend)
	}
	if start < 1 {
		return
	}
	copy(line[start:], legend)
}

func (m *Model) detailLines(width int) []string {
	status, ok := m.selectedStatus()
	if !ok {
		return []string{"Select a skill to see its details."}
	}
	lines := []string{status.Name}
	if statusTargetName(status) != status.Name {
		lines = append(lines, "Target name: "+statusTargetName(status))
	}
	if status.Description != "" {
		lines = append(lines, "", "Description", status.Description)
	}
	lines = append(lines,
		"",
		"State      "+stateLabel(status),
		"Source     "+sourceLabel(status),
		"Ownership  "+string(status.Ownership),
	)
	if status.Source != nil {
		switch status.Source.Kind {
		case domain.SourceLocal:
			lines = append(lines, "", "Source ID", status.Source.SourceID, "Package path", status.Source.PackagePath)
			if status.ResolvedSourcePath != "" {
				lines = append(lines, "", "Resolved path", status.ResolvedSourcePath)
			}
			switch status.State {
			case domain.StateUnbound:
				lines = append(lines,
					"",
					"Ledger copy     available",
					"Source not configured on this machine",
					"",
					"The ledger copy can still be used and adopted.",
					"Add the source ID to the host config to check or update it.",
				)
			case domain.StateUnavailable:
				lines = append(lines,
					"",
					"Ledger copy     available",
					"Original source missing",
					"",
					"The ledger copy can still be used and adopted.",
					"Checking and updating require the original source.",
				)
			}
		case domain.SourceGit:
			lines = append(lines, "", "Origin", status.Source.URL, fmt.Sprintf("%s: %s", status.Source.RefKind, status.Source.Ref))
		}
	}
	if status.LocalHash != "" {
		lines = append(lines, "", "Content hash", shortHash(status.LocalHash))
	}
	lines = append(lines, "", "Adopted locations")
	if len(m.adoptions[status.Name]) == 0 {
		lines = append(lines, "Not adopted on this machine")
	} else {
		for _, adoption := range m.adoptions[status.Name] {
			lines = append(lines, adoption.TargetName, adoption.Path)
		}
	}
	if len(status.Diagnostics) > 0 {
		lines = append(lines, "", "Diagnostics")
		for _, diagnostic := range status.Diagnostics {
			lines = append(lines, string(diagnostic.Severity)+": "+diagnostic.Message)
		}
	}
	if status.State == domain.StateDiverged || sourceCannotUpdate(status.State) {
		lines = append(lines, "", updateHint(status))
	}
	wrapped := wrapLines(lines, width)
	updateWarningStart := -1
	if status.State == domain.StateDiverged || sourceCannotUpdate(status.State) {
		for index := len(wrapped) - 1; index >= 0; index-- {
			if wrapped[index] == "" {
				updateWarningStart = index + 1
				break
			}
		}
	}
	inDiagnostics := false
	diagnosticSeverity := domain.Severity("")
	for index, line := range wrapped {
		if updateWarningStart >= 0 && index >= updateWarningStart {
			if status.State == domain.StateUnbound {
				wrapped[index] = muted(line)
			} else {
				wrapped[index] = caution(line)
			}
			continue
		}
		if line == "Diagnostics" {
			inDiagnostics = true
			diagnosticSeverity = ""
			wrapped[index] = bold(line)
			continue
		}
		if inDiagnostics {
			if line == "" {
				inDiagnostics = false
				diagnosticSeverity = ""
				continue
			}
			switch {
			case strings.HasPrefix(line, string(domain.SeverityWarning)+":"):
				diagnosticSeverity = domain.SeverityWarning
			case strings.HasPrefix(line, string(domain.SeverityError)+":"):
				diagnosticSeverity = domain.SeverityError
			case strings.HasPrefix(line, string(domain.SeverityInfo)+":"):
				diagnosticSeverity = domain.SeverityInfo
			}
			switch diagnosticSeverity {
			case domain.SeverityWarning:
				wrapped[index] = caution(line)
			case domain.SeverityError:
				wrapped[index] = warning(line)
			}
			continue
		}
		switch {
		case index == 0:
			wrapped[index] = bold(line)
		case isDetailHeading(line):
			wrapped[index] = bold(line)
		case strings.HasPrefix(line, "State      "):
			value := strings.TrimPrefix(line, "State      ")
			if status.State == domain.StateUnbound {
				value = muted(value)
			} else if isCautionState(tableStateLabel(status)) {
				value = caution(value)
			}
			wrapped[index] = bold("State") + "      " + value
		case strings.HasPrefix(line, "Source     "):
			wrapped[index] = bold("Source") + "     " + strings.TrimPrefix(line, "Source     ")
		case strings.HasPrefix(line, "Ownership  "):
			wrapped[index] = bold("Ownership") + "  " + strings.TrimPrefix(line, "Ownership  ")
		case strings.HasPrefix(line, "Ledger copy     "):
			wrapped[index] = bold("Ledger copy") + "     " + strings.TrimPrefix(line, "Ledger copy     ")
		case line == "Not adopted on this machine":
			wrapped[index] = muted(line)
		case line == "Source not configured on this machine":
			wrapped[index] = muted(line)
		case line == "Original source missing":
			wrapped[index] = bold(caution(line))
		}
	}
	wrapped = append(wrapped, m.licenseLines(status.Name, width, status.Ownership == domain.OwnershipImported)...)
	return wrapped
}

func isDetailHeading(line string) bool {
	switch line {
	case "Description", "Origin", "Source ID", "Package path", "Resolved path", "Content hash", "Adopted locations", "Diagnostics":
		return true
	default:
		return false
	}
}

func updateHint(status ledger.SkillStatus) string {
	if status.Ownership != domain.OwnershipImported || status.Source == nil {
		return "u cannot update this skill because it has no configured source."
	}
	if status.State == domain.StateUnbound {
		return "This local source is not configured on this machine; bind its source ID in the host config, or use c to copy it and make it your own."
	}
	if status.State == domain.StateUnavailable {
		if status.Source.Kind == domain.SourceLocal {
			return "A skill with a missing source cannot be updated; restore its source, or use c to copy it and make it your own."
		}
		return "A skill with an unavailable source cannot be updated; restore access to its source, or use c to copy it and make it your own."
	}
	if status.State == domain.StateDiverged {
		return "A divergent skill cannot be updated; use o to overwrite it from its source, or c to copy it and make it your own."
	}
	return "u updates this skill from its configured source."
}

func unavailableSourceReason(status ledger.SkillStatus) string {
	if status.State == domain.StateUnbound {
		return "its local source is not configured on this machine"
	}
	if status.Source != nil && status.Source.Kind == domain.SourceLocal {
		return "its original source is missing"
	}
	return "its configured source is unavailable"
}

func sourceCannotUpdate(state domain.State) bool {
	return state == domain.StateUnbound || state == domain.StateUnavailable
}

func (m *Model) adoptionHint(skill string) string {
	enabled := make([]config.Target, 0, len(m.runtime.Host.Targets))
	for _, target := range m.runtime.Host.Targets {
		if target.Enabled {
			enabled = append(enabled, target)
		}
	}
	if len(enabled) == 0 {
		return "Space cannot adopt this skill because no targets are enabled."
	}
	adopted := make(map[string]bool, len(m.adoptions[skill]))
	for _, adoption := range m.adoptions[skill] {
		adopted[adoption.TargetName] = true
	}
	if len(enabled) == 1 {
		if adopted[enabled[0].Name] {
			return fmt.Sprintf("Space removes this skill from %s.", enabled[0].Name)
		}
		return fmt.Sprintf("Space adopts this skill to %s.", enabled[0].Name)
	}
	for _, target := range enabled {
		if adopted[target.Name] {
			return "Space changes which targets adopt this skill."
		}
	}
	return "Space chooses where to adopt this skill."
}

func shortHash(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12] + "…"
}

func box(title string, lines []string, width int) string {
	return boxFocused(title, lines, width, false)
}

func boxFocused(title string, lines []string, width int, active bool) string {
	return scrollBox(title, lines, width, len(lines)+2, len(lines), 0, active)
}

func boxFixed(title string, lines []string, width, height int) string {
	return scrollBox(title, visibleLines(lines, 0, height-2), width, height, len(lines), 0, false)
}

func scrollBox(title string, lines []string, width, height, total, offset int, active bool) string {
	if width < 8 {
		width = 8
	}
	if height < 3 {
		height = 3
	}
	topLabel := "─ " + title + " "
	if utf8.RuneCountInString(topLabel) > width-2 {
		topLabel = "─"
	}
	var out strings.Builder
	top := "┌" + topLabel + strings.Repeat("─", width-2-utf8.RuneCountInString(topLabel)) + "┐"
	out.WriteString(borderStyle(top, active) + "\n")
	for index := 0; index < height-2; index++ {
		line := ""
		if index < len(lines) {
			line = lines[index]
		}
		out.WriteString(borderStyle("│", active) + pad(line, width-2) + scrollBorder(index, height-2, total, offset, active))
		if index < height-3 {
			out.WriteByte('\n')
		}
	}
	out.WriteString("\n" + borderStyle("└"+strings.Repeat("─", width-2)+"┘", active))
	return out.String()
}

func borderStyle(value string, active bool) string {
	if active {
		return keybinding(value)
	}
	return value
}

func scrollBorder(row, visible, total, offset int, active bool) string {
	if active {
		return scrollBorderWithColor(row, visible, total, offset, keybindingForeground)
	}
	return scrollBorderWithColor(row, visible, total, offset, -1)
}

func scrollBorderWithColor(row, visible, total, offset, borderColor int) string {
	border := "│"
	if borderColor >= 0 {
		border = ansiForeground("│", borderColor)
	}
	if total <= visible || visible < 1 {
		return border
	}
	thumbSize := visible * visible / total
	if thumbSize < 1 {
		thumbSize = 1
	}
	if thumbSize > visible {
		thumbSize = visible
	}
	travel := visible - thumbSize
	maximum := maximumScrollOffset(total, visible)
	thumbStart := 0
	if maximum > 0 {
		thumbStart = clampScrollOffset(offset, total, visible) * travel / maximum
	}
	if row >= thumbStart && row < thumbStart+thumbSize {
		return scrollbarThumb(borderColor >= 0)
	}
	return border
}

func scrollbarThumb(_ bool) string {
	return ansiForeground("┃", 15)
}

func maximumScrollOffset(total, visible int) int {
	maximum := total - visible
	if maximum < 0 {
		return 0
	}
	return maximum
}

func clampScrollOffset(offset, total, visible int) int {
	if offset < 0 {
		return 0
	}
	if maximum := maximumScrollOffset(total, visible); offset > maximum {
		return maximum
	}
	return offset
}

func visibleLines(lines []string, offset, visible int) []string {
	offset = clampScrollOffset(offset, len(lines), visible)
	end := offset + visible
	if end > len(lines) {
		end = len(lines)
	}
	return lines[offset:end]
}

func joinHorizontal(left, right string) string {
	leftLines, rightLines := strings.Split(left, "\n"), strings.Split(right, "\n")
	count := len(leftLines)
	if len(rightLines) < count {
		count = len(rightLines)
	}
	var out strings.Builder
	for i := 0; i < count; i++ {
		out.WriteString(leftLines[i] + " " + rightLines[i])
		if i+1 < count {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func pad(value string, width int) string {
	value = truncate(value, width)
	return value + strings.Repeat(" ", width-ansi.StringWidth(value))
}

func truncate(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(value) <= width {
		return value
	}
	if width == 1 {
		return "…"
	}
	return ansi.Truncate(value, width-1, "") + "…"
}

func wrapLines(lines []string, width int) []string {
	if width < 4 {
		width = 4
	}
	var wrapped []string
	for _, line := range lines {
		if line == "" {
			wrapped = append(wrapped, "")
			continue
		}
		for utf8.RuneCountInString(line) > width {
			runes := []rune(line)
			cut := width
			for i := width; i > 0; i-- {
				if runes[i-1] == ' ' {
					cut = i - 1
					break
				}
			}
			if cut == 0 {
				cut = width
			}
			wrapped = append(wrapped, string(runes[:cut]))
			line = strings.TrimSpace(string(runes[cut:]))
		}
		wrapped = append(wrapped, line)
	}
	return wrapped
}
