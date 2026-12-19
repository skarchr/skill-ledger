package tui

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

// licenseLines reads the ledger copy so the details pane also works when an
// imported skill's original source is unavailable.
func (m *Model) licenseLines(name string, width int, imported bool) []string {
	if m.runtime.Host.LedgerPath == "" {
		return nil
	}
	if width < 4 {
		width = 4
	}
	root := filepath.Join(m.runtime.Host.LedgerPath, name)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var files []string
	for _, entry := range entries {
		if packagefs.IsNoticeName(entry.Name()) && entry.Type().IsRegular() {
			files = append(files, entry.Name())
		}
	}
	attached, err := packagefs.AttachedNoticePaths(root)
	if err == nil {
		for _, file := range attached {
			if packagefs.IsNoticeName(path.Base(file)) {
				files = append(files, file)
			}
		}
	}
	if len(files) == 0 && !imported {
		return nil
	}
	sort.Strings(files)
	lines := []string{"", bold("License")}
	if imported {
		hasLicense := false
		for _, file := range files {
			if packagefs.IsLicenseName(path.Base(file)) {
				hasLicense = true
				break
			}
		}
		if !hasLicense {
			lines = append(lines, "")
			for _, line := range strings.Split(ansi.Wrap(packagefs.MissingLicenseMessage, width, ""), "\n") {
				lines = append(lines, caution(line))
			}
		}
	}
	for _, file := range files {
		fullPath := filepath.Join(root, filepath.FromSlash(file))
		info, err := os.Lstat(fullPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		lines = append(lines, "")
		lines = append(lines, strings.Split(ansi.Wrap(bold(path.Base(file)), width, ""), "\n")...)
		if strings.EqualFold(filepath.Ext(file), ".md") || strings.EqualFold(filepath.Ext(file), ".markdown") {
			lines = append(lines, renderMarkdownDocument(string(data), width, "Empty license file")...)
			continue
		}
		content := strings.ReplaceAll(string(data), "\r\n", "\n")
		content = strings.TrimRight(content, "\n")
		if content == "" {
			lines = append(lines, muted("Empty license file"))
			continue
		}
		for _, line := range strings.Split(content, "\n") {
			if line == "" {
				lines = append(lines, "")
				continue
			}
			lines = append(lines, strings.Split(ansi.Wrap(line, width, ""), "\n")...)
		}
	}
	if len(lines) == 2 {
		return nil
	}
	return lines
}
