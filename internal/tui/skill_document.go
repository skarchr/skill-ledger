package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"

	tea "charm.land/bubbletea/v2"
)

var markdownLinkPattern = regexp.MustCompile(`\[([^]]+)\]\(([^)]+)\)`)
var orderedListPattern = regexp.MustCompile(`^(\s*)([0-9]+[.)])\s+(.*)$`)

func (m *Model) skillDocumentCmd(name string) tea.Cmd {
	path := filepath.Join(m.runtime.Host.LedgerPath, name, "SKILL.md")
	return func() tea.Msg {
		if err := m.ctx.Err(); err != nil {
			return skillDocumentMsg{name: name, err: err}
		}
		info, err := os.Lstat(path)
		if err != nil {
			return skillDocumentMsg{name: name, err: fmt.Errorf("read %s/SKILL.md: %w", name, err)}
		}
		if !info.Mode().IsRegular() {
			return skillDocumentMsg{name: name, err: fmt.Errorf("read %s/SKILL.md: file is not regular", name)}
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return skillDocumentMsg{name: name, err: fmt.Errorf("read %s/SKILL.md: %w", name, err)}
		}
		return skillDocumentMsg{name: name, content: string(contents)}
	}
}

func (m *Model) renderSkillDocument() {
	width := skillDocumentModalWidth(m.width) - 4
	if width < 4 {
		width = 4
	}
	m.skillDocumentLines = renderSkillMarkdown(m.skillDocumentSource, width)
	m.skillDocumentWidth = width
	if maximum := m.maxSkillDocumentOffset(); m.skillDocumentOffset > maximum {
		m.skillDocumentOffset = maximum
	}
}

func renderSkillMarkdown(source string, width int) []string {
	return renderMarkdownDocument(source, width, "Empty SKILL.md")
}

func renderMarkdownDocument(source string, width int, emptyMessage string) []string {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	source = strings.TrimPrefix(source, "\ufeff")
	rawLines := strings.Split(source, "\n")
	for len(rawLines) > 0 && rawLines[len(rawLines)-1] == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	if len(rawLines) == 0 {
		return []string{muted(emptyMessage)}
	}

	lines := make([]string, 0, len(rawLines)+4)
	inFrontMatter := strings.TrimSpace(rawLines[0]) == "---"
	inCodeBlock := false
	codeFence := ""
	for index, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if inFrontMatter {
			if index == 0 {
				lines = append(lines, bold("Metadata"))
			}
			lines = appendMarkdownWrapped(lines, ansiForeground(raw, 6), width)
			if index > 0 && (trimmed == "---" || trimmed == "...") {
				inFrontMatter = false
				lines = append(lines, "")
			}
			continue
		}

		if fence := markdownFence(trimmed); fence != "" {
			if !inCodeBlock {
				inCodeBlock = true
				codeFence = fence
			} else if fence == codeFence {
				inCodeBlock = false
				codeFence = ""
			}
			lines = appendMarkdownWrapped(lines, ansiForeground(raw, 6), width)
			continue
		}
		if inCodeBlock {
			lines = appendMarkdownWrapped(lines, ansiForeground(raw, 6), width)
			continue
		}
		lines = appendMarkdownWrapped(lines, renderMarkdownLine(raw, width), width)
	}
	return lines
}

func markdownFence(line string) string {
	if strings.HasPrefix(line, "```") {
		return "```"
	}
	if strings.HasPrefix(line, "~~~") {
		return "~~~"
	}
	return ""
}

func renderMarkdownLine(line string, width int) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	if trimmed == "---" || trimmed == "***" || trimmed == "___" {
		return muted(strings.Repeat("─", width))
	}
	if strings.HasPrefix(trimmed, "#") {
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level <= 6 && level < len(trimmed) && trimmed[level] == ' ' {
			heading := renderMarkdownInline(strings.TrimSpace(trimmed[level:]))
			if level == 1 {
				return underline(bold(heading))
			}
			return bold(heading)
		}
	}
	if strings.HasPrefix(trimmed, ">") {
		quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
		return muted("│ ") + italic(renderMarkdownInline(quote))
	}
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	content := strings.TrimSpace(line)
	if strings.HasPrefix(content, "- ") || strings.HasPrefix(content, "* ") || strings.HasPrefix(content, "+ ") {
		return indent + success("•") + " " + renderMarkdownInline(strings.TrimSpace(content[2:]))
	}
	if match := orderedListPattern.FindStringSubmatch(line); match != nil {
		return match[1] + success(match[2]) + " " + renderMarkdownInline(match[3])
	}
	return renderMarkdownInline(line)
}

func renderMarkdownInline(line string) string {
	line = markdownLinkPattern.ReplaceAllStringFunc(line, func(match string) string {
		parts := markdownLinkPattern.FindStringSubmatch(match)
		return underline(parts[1]) + muted(" ("+parts[2]+")")
	})
	line = renderDelimited(line, "`", func(value string) string { return ansiForeground(value, 6) })
	line = renderDelimited(line, "**", bold)
	line = renderDelimited(line, "__", bold)
	line = renderDelimited(line, "~~", muted)
	line = renderDelimited(line, "*", italic)
	return line
}

func renderDelimited(value, delimiter string, style func(string) string) string {
	var out strings.Builder
	for {
		start := strings.Index(value, delimiter)
		if start < 0 {
			out.WriteString(value)
			return out.String()
		}
		end := strings.Index(value[start+len(delimiter):], delimiter)
		if end < 0 {
			out.WriteString(value)
			return out.String()
		}
		end += start + len(delimiter)
		out.WriteString(value[:start])
		out.WriteString(style(value[start+len(delimiter) : end]))
		value = value[end+len(delimiter):]
	}
}

func appendMarkdownWrapped(lines []string, line string, width int) []string {
	if ansi.StringWidth(line) == 0 {
		return append(lines, "")
	}
	wrapped := strings.Split(ansi.Wrap(line, width, ""), "\n")
	for _, current := range wrapped {
		lines = append(lines, strings.TrimRight(current, " \t\r"))
	}
	return lines
}

func skillDocumentModalWidth(viewWidth int) int {
	if viewWidth <= 0 {
		viewWidth = 100
	} else if viewWidth < 50 {
		viewWidth = 50
	}
	return modalWidth(viewWidth, 100)
}

func (m *Model) skillDocumentModalHeight() int {
	height := m.viewHeight() - 4
	if height < 6 {
		return 6
	}
	return height
}

func (m *Model) skillDocumentBodyCapacity() int {
	return m.skillDocumentModalHeight() - 3 // Top and bottom borders plus the fixed footer.
}

func (m *Model) maxSkillDocumentOffset() int {
	return maximumScrollOffset(len(m.skillDocumentLines), m.skillDocumentBodyCapacity())
}

func (m *Model) skillDocumentPageStep() int {
	step := m.skillDocumentBodyCapacity() / 2
	if step < 1 {
		return 1
	}
	return step
}

func (m *Model) moveSkillDocument(delta int) {
	m.skillDocumentOffset += delta
	if m.skillDocumentOffset < 0 {
		m.skillDocumentOffset = 0
	}
	if maximum := m.maxSkillDocumentOffset(); m.skillDocumentOffset > maximum {
		m.skillDocumentOffset = maximum
	}
}

func (m *Model) closeSkillDocument() {
	name := m.skillDocumentName
	m.mode = modeDashboard
	m.skillDocumentName = ""
	m.skillDocumentSource = ""
	m.skillDocumentLines = nil
	m.skillDocumentWidth = 0
	m.skillDocumentOffset = 0
	m.message = "Closed " + name + "/SKILL.md"
}

func (m *Model) renderSkillDocumentModal(viewWidth int) modalView {
	width := skillDocumentModalWidth(viewWidth)
	expectedWidth := width - 4
	if m.skillDocumentWidth != expectedWidth {
		// WindowSizeMsg normally keeps this cache current. This also covers tests
		// and the first render before a terminal size event arrives.
		m.renderSkillDocument()
	}
	height := m.skillDocumentModalHeight()
	capacity := m.skillDocumentBodyCapacity()
	offset := clampScrollOffset(m.skillDocumentOffset, len(m.skillDocumentLines), capacity)
	visible := visibleLines(m.skillDocumentLines, offset, capacity)
	title := m.skillDocumentName + " — SKILL.md"
	return modalView{content: skillDocumentBox(title, visible, width, height, len(m.skillDocumentLines), offset)}
}

func skillDocumentBox(title string, lines []string, width, height, total, offset int) string {
	if width < 8 {
		width = 8
	}
	if height < 6 {
		height = 6
	}
	bodyRows := height - 3
	topLabel := "─ " + title + " "
	if ansi.StringWidth(topLabel) > width-2 {
		topLabel = "─"
	}
	top := "┌" + topLabel + strings.Repeat("─", width-2-ansi.StringWidth(topLabel)) + "┐"

	var out strings.Builder
	out.WriteString(borderStyle(top, true))
	for row := 0; row < bodyRows; row++ {
		line := ""
		if row < len(lines) {
			line = lines[row]
		}
		out.WriteByte('\n')
		out.WriteString(borderStyle("│", true) + pad(line, width-2) + scrollBorder(row, bodyRows, total, offset, true))
	}

	start, end := 0, 0
	if total > 0 {
		start = offset + 1
		end = offset + len(lines)
	}
	footer := fmt.Sprintf(" %d–%d/%d · %s scroll · %s half-page · %s top/bottom · %s close",
		start, end, total, keybinding("↑/↓"), keybinding("Ctrl+U/Ctrl+D"), keybinding("g/G"), keybinding("v/Esc/q"))
	out.WriteByte('\n')
	out.WriteString(borderStyle("│", true) + pad(footer, width-2) + borderStyle("│", true))
	out.WriteByte('\n')
	out.WriteString(borderStyle("└"+strings.Repeat("─", width-2)+"┘", true))
	return out.String()
}
