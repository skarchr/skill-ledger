package tui

import "fmt"

const ansiReset = "\x1b[0m"

const (
	mutedForeground      = 8
	keybindingForeground = 4
	successForeground    = 2
	cautionForeground    = 3
	warningForeground    = 1
)

func ansiForegroundCode(index int) int {
	if index >= 8 {
		return 90 + index - 8
	}
	return 30 + index
}

func ansiForeground(value string, foreground int) string {
	return fmt.Sprintf("\x1b[%dm%s%s", ansiForegroundCode(foreground), value, ansiReset)
}

func bold(value string) string {
	return "\x1b[1m" + value + ansiReset
}

func italic(value string) string {
	return "\x1b[3m" + value + ansiReset
}

func underline(value string) string {
	return "\x1b[4m" + value + ansiReset
}

func muted(value string) string {
	return ansiForeground(value, mutedForeground)
}

func keybinding(value string) string {
	return ansiForeground(value, keybindingForeground)
}

func success(value string) string {
	return ansiForeground(value, successForeground)
}

func caution(value string) string {
	return ansiForeground(value, cautionForeground)
}

func warning(value string) string {
	return ansiForeground(value, warningForeground)
}

// ansiStyleWithTerminalBackgroundForeground uses reverse video to make the
// terminal's default background the visible foreground while retaining the
// requested ANSI color as the visible background.
// SGR 49 selects the default background; SGR 7 swaps foreground and background:
// https://invisible-island.net/xterm/ctlseqs/ctlseqs.html#h2-Functions-using-CSI-_-ordered-by-the-final-character_s_
func ansiStyleWithTerminalBackgroundForeground(value string, background int) string {
	return fmt.Sprintf("\x1b[1;%d;49;7m%s%s", ansiForegroundCode(background), value, ansiReset)
}
