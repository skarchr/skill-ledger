package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

type completionOption struct {
	value  string
	cursor int
	label  string
}

type completionEntry struct {
	name      string
	isDir     bool
	isSymlink bool
}

type cachedDirectory struct {
	entries []completionEntry
	err     error
}

type bareCompletionCandidate struct {
	path  string
	name  string
	isDir bool
}

// pathCompletionCache keeps filesystem work local to one input session. Path
// suggestions are refreshed on every edit, so uncached ReadDir calls make a
// short query repeatedly walk the same trees.
type pathCompletionCache struct {
	workingDir     string
	home           string
	directories    map[string]cachedDirectory
	bareCandidates []bareCompletionCandidate
	bareMatches    map[string][]int
	bareReady      bool
	bareErr        error
	readCount      int
}

func newPathCompletionCache() (*pathCompletionCache, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	return newPathCompletionCacheAt(workingDir, home), nil
}

func newPathCompletionCacheAt(workingDir, home string) *pathCompletionCache {
	return &pathCompletionCache{
		workingDir:  filepath.Clean(workingDir),
		home:        filepath.Clean(home),
		directories: make(map[string]cachedDirectory),
		bareMatches: make(map[string][]int),
	}
}

func insertAt(value string, cursor int, text string) (string, int) {
	runes := []rune(value)
	cursor = clampEditorCursor(cursor, len(runes))
	inserted := []rune(text)
	result := make([]rune, 0, len(runes)+len(inserted))
	result = append(result, runes[:cursor]...)
	result = append(result, inserted...)
	result = append(result, runes[cursor:]...)
	return string(result), cursor + len(inserted)
}

func deleteBefore(value string, cursor int) (string, int) {
	runes := []rune(value)
	cursor = clampEditorCursor(cursor, len(runes))
	if cursor == 0 {
		return value, cursor
	}
	return string(append(runes[:cursor-1], runes[cursor:]...)), cursor - 1
}

func deleteAt(value string, cursor int) string {
	runes := []rune(value)
	cursor = clampEditorCursor(cursor, len(runes))
	if cursor == len(runes) {
		return value
	}
	return string(append(runes[:cursor], runes[cursor+1:]...))
}

func moveCursor(value string, cursor, delta int) int {
	return clampEditorCursor(cursor+delta, utf8.RuneCountInString(value))
}

func clampEditorCursor(cursor, length int) int {
	if cursor < 0 {
		return 0
	}
	if cursor > length {
		return length
	}
	return cursor
}

// editorWindow reserves the final cell for a cursor at the end of the value.
func editorWindow(value string, cursor, width int) (string, int) {
	if width < 1 {
		width = 1
	}
	runes := []rune(value)
	cursor = clampEditorCursor(cursor, len(runes))
	capacity := width - 1
	start := 0
	if cursor > capacity {
		start = cursor - capacity
	}
	end := start + capacity
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[start:end]), cursor - start
}

func sanitizeSingleLine(value string) string {
	var result strings.Builder
	for _, r := range value {
		switch r {
		case '\r', '\n', '\t':
			result.WriteRune(' ')
		default:
			if !unicode.IsControl(r) {
				result.WriteRune(r)
			}
		}
	}
	return result.String()
}

func (m *Model) clearCompletions() {
	for index := range m.fields {
		m.fields[index].completions = nil
		m.fields[index].completion = 0
		m.fields[index].completionOpen = false
	}
}

func (m *Model) completionOpen() bool {
	return m.field >= 0 && m.field < len(m.fields) && m.fields[m.field].completionOpen
}

func (m *Model) completeCurrentPath() {
	if m.field < 0 || m.field >= len(m.fields) {
		return
	}
	field := &m.fields[m.field]
	if !field.pathCompletion || (field.allowRemote && looksLikeRemote(field.value)) {
		m.message = "Path completion is not available for this field"
		return
	}
	if !field.completionOpen {
		if m.completionCache == nil {
			cache, err := newPathCompletionCache()
			if err != nil {
				m.message = "Path completion failed: " + err.Error()
				return
			}
			m.completionCache = cache
		}
		options, err := m.completionCache.complete(field.value, field.cursor, field.allowSkillFile)
		if err != nil {
			m.message = "Path completion failed: " + err.Error()
			return
		}
		if len(options) == 0 {
			m.message = "No matching paths"
			return
		}
		field.completions = options
		field.completion = 0
		field.completionOpen = true
	}
	m.message = fmt.Sprintf("%d path suggestion(s)", len(field.completions))
}

func (m *Model) moveCompletion(delta int) {
	if !m.completionOpen() {
		return
	}
	field := &m.fields[m.field]
	field.completion = (field.completion + delta + len(field.completions)) % len(field.completions)
	m.message = fmt.Sprintf("Path suggestion %d/%d", field.completion+1, len(field.completions))
}

func (m *Model) acceptCompletion() {
	if !m.completionOpen() {
		return
	}
	field := &m.fields[m.field]
	selected := field.completions[field.completion]
	field.value, field.cursor = selected.value, selected.cursor
	field.completions = nil
	field.completion = 0
	field.completionOpen = false
	m.message = "Path completed"
}

func pathCompletions(value string, cursor int) ([]completionOption, error) {
	cache, err := newPathCompletionCache()
	if err != nil {
		return nil, err
	}
	return cache.complete(value, cursor, true)
}

func (c *pathCompletionCache) complete(value string, cursor int, allowSkillFile bool) ([]completionOption, error) {
	runes := []rune(value)
	cursor = clampEditorCursor(cursor, len(runes))
	prefix, suffix := string(runes[:cursor]), string(runes[cursor:])
	separator := string(filepath.Separator)
	separatorIndex := strings.LastIndex(prefix, separator)
	if separatorIndex < 0 && prefix != "" {
		return c.barePathCompletions(prefix, suffix, allowSkillFile)
	}
	displayDir, partial := "", prefix
	if separatorIndex >= 0 {
		displayDir, partial = prefix[:separatorIndex+1], prefix[separatorIndex+1:]
	}
	lookupDir := displayDir
	if lookupDir == "" {
		lookupDir = "."
	}
	expandedDir, err := expandTildePath(lookupDir)
	if err != nil {
		return nil, err
	}
	entries, err := c.readDirectory(expandedDir)
	if err != nil && !filepath.IsAbs(expandedDir) {
		resolvedDir, resolveErr := c.resolveBareCompletionDirectory(displayDir)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if resolvedDir != "" {
			expandedDir = resolvedDir
			displayDir = resolvedDir + separator
			entries, err = c.readDirectory(expandedDir)
		}
	}
	if err != nil {
		return nil, err
	}
	options := make([]completionOption, 0)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.name, partial) || !isSupportedCompletionEntry(entry, allowSkillFile) {
			continue
		}
		completedPrefix := displayDir + entry.name
		if entry.isDir {
			completedPrefix += separator
		}
		label := entry.name
		if entry.isDir {
			label += separator
		}
		options = append(options, completionOption{
			value: completedPrefix + suffix, cursor: utf8.RuneCountInString(completedPrefix), label: label,
		})
	}
	return options, nil
}

func (c *pathCompletionCache) readDirectory(path string) ([]completionEntry, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.workingDir, path)
	}
	if cached, ok := c.directories[path]; ok {
		return cached.entries, cached.err
	}

	directoryEntries, err := os.ReadDir(path)
	c.readCount++
	if err != nil {
		c.directories[path] = cachedDirectory{err: err}
		return nil, err
	}
	entries := make([]completionEntry, 0, len(directoryEntries))
	for _, entry := range directoryEntries {
		isSymlink := entry.Type()&os.ModeSymlink != 0
		isDir := entry.IsDir()
		if !isDir && isSymlink {
			if info, statErr := os.Stat(filepath.Join(path, entry.Name())); statErr == nil {
				isDir = info.IsDir()
			}
		}
		entries = append(entries, completionEntry{name: entry.Name(), isDir: isDir, isSymlink: isSymlink})
	}
	c.directories[path] = cachedDirectory{entries: entries}
	return entries, nil
}

func resolveBareCompletionDirectory(displayDir, workingDir, home string) (string, error) {
	return newPathCompletionCacheAt(workingDir, home).resolveBareCompletionDirectory(displayDir)
}

func (c *pathCompletionCache) resolveBareCompletionDirectory(displayDir string) (string, error) {
	separator := string(filepath.Separator)
	cleaned := filepath.Clean(displayDir)
	if cleaned == "." || filepath.IsAbs(cleaned) {
		return "", nil
	}
	parts := strings.Split(cleaned, separator)
	if len(parts) == 0 || parts[0] == "" || parts[0] == "." || parts[0] == ".." {
		return "", nil
	}
	options, err := c.barePathCompletions(parts[0], "", false)
	if err != nil {
		return "", err
	}
	for _, option := range options {
		if !strings.HasSuffix(option.value, separator) {
			continue
		}
		root := strings.TrimSuffix(option.value, separator)
		if filepath.Base(root) != parts[0] {
			continue
		}
		resolved := filepath.Join(append([]string{root}, parts[1:]...)...)
		if len(parts) == 1 {
			return resolved, nil
		}
		if _, readErr := c.readDirectory(resolved); readErr == nil {
			return resolved, nil
		}
	}
	return "", nil
}

const (
	bareCompletionAncestorLimit   = 8
	bareCompletionDescendantDepth = 3
)

// barePathCompletions makes repository names useful without requiring callers
// to type their full absolute prefix.
func barePathCompletions(partial, suffix, workingDir, home string) ([]completionOption, error) {
	return newPathCompletionCacheAt(workingDir, home).barePathCompletions(partial, suffix, true)
}

func (c *pathCompletionCache) barePathCompletions(partial, suffix string, allowSkillFile bool) ([]completionOption, error) {
	if err := c.buildBareCandidates(); err != nil {
		return nil, err
	}
	matching := c.matchingBareCandidates(partial)
	separator := string(filepath.Separator)
	options := make([]completionOption, 0, len(matching))
	for _, index := range matching {
		candidate := c.bareCandidates[index]
		if !candidate.isDir && !allowSkillFile {
			continue
		}
		value := candidate.path
		if candidate.isDir {
			value += separator
		}
		options = append(options, completionOption{
			value: value + suffix, cursor: utf8.RuneCountInString(value), label: value,
		})
	}
	return options, nil
}

func (c *pathCompletionCache) buildBareCandidates() error {
	if c.bareReady {
		return c.bareErr
	}
	c.bareReady = true
	current := c.workingDir
	seenPaths := make(map[string]struct{})
	seenDirs := make(map[string]struct{})
	// Bound filesystem work during typing; searching above home would also
	// include unrelated users' directories when starting inside it.
	for depth := 0; depth < bareCompletionAncestorLimit; depth++ {
		matches, err := c.barePathCandidates(current, bareCompletionDescendantDepth, seenPaths, seenDirs)
		if err != nil {
			c.bareErr = err
			return err
		}
		c.bareCandidates = append(c.bareCandidates, matches...)
		if current == c.home {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		separator := string(filepath.Separator)
		if strings.HasPrefix(current, c.home+separator) && !strings.HasPrefix(parent, c.home) {
			break
		}
		current = parent
	}
	return nil
}

func (c *pathCompletionCache) matchingBareCandidates(partial string) []int {
	if matches, ok := c.bareMatches[partial]; ok {
		return matches
	}

	var source []int
	longestPrefix := -1
	for cachedPrefix, matches := range c.bareMatches {
		if len(cachedPrefix) > longestPrefix && strings.HasPrefix(partial, cachedPrefix) {
			longestPrefix = len(cachedPrefix)
			source = matches
		}
	}
	if source == nil {
		source = make([]int, len(c.bareCandidates))
		for index := range c.bareCandidates {
			source[index] = index
		}
	}

	matches := make([]int, 0)
	for _, index := range source {
		if strings.HasPrefix(c.bareCandidates[index].name, partial) {
			matches = append(matches, index)
		}
	}
	c.bareMatches[partial] = matches
	return matches
}

func (c *pathCompletionCache) barePathCandidates(root string, maxDepth int, seenPaths, seenDirs map[string]struct{}) ([]bareCompletionCandidate, error) {
	type directory struct {
		path  string
		depth int
	}

	queue := []directory{{path: root}}
	options := make([]bareCompletionCandidate, 0)
	for next := 0; next < len(queue); next++ {
		current := queue[next]
		if _, ok := seenDirs[current.path]; ok {
			continue
		}
		seenDirs[current.path] = struct{}{}

		entries, err := c.readDirectory(current.path)
		if err != nil {
			if current.depth > 0 {
				continue
			}
			return nil, err
		}
		for _, entry := range entries {
			completedPrefix := filepath.Join(current.path, entry.name)
			if entry.isDir && isIgnoredCompletionDirectory(entry.name) {
				continue
			}
			if isSupportedCompletionEntry(entry, true) {
				if _, ok := seenPaths[completedPrefix]; !ok {
					seenPaths[completedPrefix] = struct{}{}
					options = append(options, bareCompletionCandidate{
						path: completedPrefix, name: entry.name, isDir: entry.isDir,
					})
				}
			}
			if entry.isDir && !strings.HasPrefix(entry.name, ".") && !entry.isSymlink && current.depth+1 < maxDepth {
				queue = append(queue, directory{path: completedPrefix, depth: current.depth + 1})
			}
		}
	}
	return options, nil
}

func isSupportedCompletionEntry(entry completionEntry, allowSkillFile bool) bool {
	return entry.isDir || (allowSkillFile && entry.name == "SKILL.md" && !entry.isSymlink)
}

func isIgnoredCompletionDirectory(name string) bool {
	switch name {
	case "node_modules", "bower_components", "jspm_packages",
		"vendor", "__pycache__", "venv", "site-packages",
		"build", "dist", "out", "target", "coverage",
		"Pods", "Carthage", "DerivedData":
		return true
	default:
		return false
	}
}

func completionLines(field field, width, limit int) []string {
	if !field.completionOpen || len(field.completions) == 0 {
		return nil
	}
	if limit < 1 {
		limit = 1
	}
	start := 0
	if field.completion >= limit {
		start = field.completion - limit + 1
	}
	end := start + limit
	if end > len(field.completions) {
		end = len(field.completions)
	}
	lines := make([]string, 0, end-start)
	for index := start; index < end; index++ {
		marker := "  "
		if index == field.completion {
			marker = "› "
		}
		line := marker + truncate(field.completions[index].label, width-2)
		if index == field.completion {
			line = ansiStyleWithTerminalBackgroundForeground(pad(line, width), selectedRowBackground)
		}
		lines = append(lines, line)
	}
	return lines
}

func expandTildePath(value string) (string, error) {
	if value != "~" && !strings.HasPrefix(value, "~/") {
		return value, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if value == "~" {
		return home, nil
	}
	return filepath.Join(home, strings.TrimPrefix(value, "~/")), nil
}

func looksLikeRemote(value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, ".") || strings.HasPrefix(trimmed, "~") {
		return false
	}
	return strings.Contains(trimmed, ":")
}

func (m *Model) viewCursor(width int) (int, int, bool) {
	switch m.mode {
	case modeSearch:
		available := m.searchPanelWidth(width) - 6
		_, column := editorWindow(m.query, m.queryCursor, available)
		return 5 + column, 2, true
	default:
		return 0, 0, false
	}
}
