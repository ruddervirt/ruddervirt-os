// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// Color palette. AdaptiveColor selects the Light or the Dark value from the
// background that the terminal reports. Thus the TUI is easy to read on a
// light or a dark SSH client, with no user configuration.
var (
	colorPrimary = lipgloss.AdaptiveColor{Light: "#0552B5", Dark: "#7AA2F7"}
	colorAccent  = lipgloss.AdaptiveColor{Light: "#8250DF", Dark: "#BB9AF7"}
	colorSuccess = lipgloss.AdaptiveColor{Light: "#1A7F37", Dark: "#9ECE6A"}
	colorWarning = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#E0AF68"}
	colorDanger  = lipgloss.AdaptiveColor{Light: "#CF222E", Dark: "#F7768E"}
	colorMuted   = lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#565F89"}
	colorBorder  = lipgloss.AdaptiveColor{Light: "#D0D7DE", Dark: "#3B4261"}
)

var (
	TitleStyle    = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	HelpStyle     = lipgloss.NewStyle().Foreground(colorMuted)
	ErrorStyle    = lipgloss.NewStyle().Bold(true).Foreground(colorDanger)
	SuccessStyle  = lipgloss.NewStyle().Foreground(colorSuccess)
	WarningStyle  = lipgloss.NewStyle().Foreground(colorWarning)
	LinkStyle     = lipgloss.NewStyle().Foreground(colorAccent).Underline(true)
	CursorStyle   = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	SelectedStyle = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	borderStyle   = lipgloss.NewStyle().Foreground(colorBorder)
	MenuKeyStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	PromptStyle   = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)

	// ctaStyle, ctaSelectedStyle, and ctaBorderStyle style the Apply action
	// bar of the Settings and Update screens. The bar has its own green
	// color, which is different from the usual row selection.
	ctaStyle         = lipgloss.NewStyle().Bold(true).Foreground(colorSuccess)
	ctaSelectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(colorSuccess)
	ctaBorderStyle   = lipgloss.NewStyle().Foreground(colorSuccess)

	// toggleStyle colors the ▶ or ▼ at the start of a row that can collapse,
	// so the row looks expandable also when it is not selected.
	toggleStyle = lipgloss.NewStyle().Foreground(colorAccent)
)

// ColorToggleArrow colors only the first rune of s (the ▶ or ▼ at the start
// of a settings row label) with toggleStyle. The rest stays plain. The full
// row has no style here, because SelectedStyle styles it when it is the
// cursor row.
func ColorToggleArrow(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return toggleStyle.Render(string(r[0])) + string(r[1:])
}

// RenderApplyBar renders the fixed action bar at the bottom of the Settings
// and Update screens. It is a centered button with a border, below the
// table. It is tableWidth columns wide, the same as the outer width of the
// table, and it is filled when selected.
func RenderApplyBar(tableWidth int, label string, selected bool) string {
	inner := tableWidth - 2
	text := "▶  " + label
	if pad := inner - runewidth.StringWidth(text); pad > 0 {
		left := pad / 2
		text = strings.Repeat(" ", left) + text + strings.Repeat(" ", pad-left)
	}
	content := ctaStyle.Render(text)
	if selected {
		content = ctaSelectedStyle.Render(text)
	}
	s := "\n" + ctaBorderStyle.Render("╭"+strings.Repeat("─", inner)+"╮") + "\n"
	s += ctaBorderStyle.Render("│") + content + ctaBorderStyle.Render("│") + "\n"
	s += ctaBorderStyle.Render("╰"+strings.Repeat("─", inner)+"╯") + "\n"
	return s
}

// HintBar renders a list of keys at the bottom of the screen. For example,
// HintBar([2]string{"Enter", "edit"}, [2]string{"Esc", "cancel"}) gives
// "Enter edit  •  Esc cancel". Each key is bold, and the rest is gray.
func HintBar(pairs ...[2]string) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = MenuKeyStyle.Render(p[0]) + " " + HelpStyle.Render(p[1])
	}
	return strings.Join(parts, HelpStyle.Render("  •  "))
}

// ColorBorders colors each box-drawing character in s. Table rows that mix
// plain content with "│" separators use it, because a style on the full row
// also colors the content.
func ColorBorders(s string) string {
	return replaceAllRunes(s, "─│┌┬┐├┼┤└┴┘", borderStyle)
}

func replaceAllRunes(s, runes string, style lipgloss.Style) string {
	out := []rune(s)
	set := map[rune]bool{}
	for _, r := range runes {
		set[r] = true
	}
	var b []byte
	for _, r := range out {
		if set[r] {
			b = append(b, []byte(style.Render(string(r)))...)
		} else {
			b = append(b, []byte(string(r))...)
		}
	}
	return string(b)
}

// ColorUpdateIcon colors only the first rune of s with WarningStyle. That
// rune is the ↑ or the space at the start of an Update screen row, which
// shows if an upgrade is available (see updateRowIconPrefix in view.go). It
// has the same shape as ColorToggleArrow, but it is amber, which means "look
// at this", and not the purple of the toggle.
func ColorUpdateIcon(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return WarningStyle.Render(string(r[0])) + string(r[1:])
}

// WrapHelp renders text in HelpStyle, wrapped to width. lipgloss wraps the
// text when a style has a Width. The picker and edit-value screens use it
// for the stabilizer and aileron setting descriptions, because a description
// can have two sentences or more. If termWidth <= 0 (not known yet), it uses
// 80 columns, like the other width defaults in view.go.
func WrapHelp(text string, termWidth int) string {
	if termWidth <= 0 {
		termWidth = 80
	}
	width := termWidth - 2
	if width < 20 {
		width = 20
	}
	return HelpStyle.Width(width).Render(text)
}

// WrapIndented wraps text to termWidth and puts indent spaces before each
// line, also before wrapped lines. The Status block of the home screen uses
// it, because its service and system lines are plain strings joined with
// spaces, with no width handling.
//
// It changes only the width, not the color, on purpose. The text can have
// its own ANSI style on parts of it (the "●" of StateBullet and the
// percentages of StyleUsagePercent). The wrap in lipgloss keeps those
// styles, but a Foreground here replaces them.
func WrapIndented(text string, indent, termWidth int) string {
	if termWidth <= 0 {
		termWidth = 80
	}
	// Width is the outer width. lipgloss subtracts the padding of the style
	// when it wraps, which is the same box model that RenderApplyBar uses.
	// Do not subtract indent again here.
	width := termWidth - 1
	if width < indent+20 {
		width = indent + 20
	}
	return lipgloss.NewStyle().Width(width).PaddingLeft(indent).Render(text)
}

// StateBullet is the colored "●" before the name of a service. It uses the
// same colors as styleState. It is a separate function, so callers can put
// the dot before a name column that has a fixed width and left alignment.
func StateBullet(state string) string {
	switch state {
	case "running", "ready":
		return SuccessStyle.Render("●")
	case "not running", "not ready":
		return ErrorStyle.Render("●")
	default:
		return HelpStyle.Render("●")
	}
}

// styleState colors a status word of a service or row. Green is healthy, red
// or yellow is a problem, and gray means that the state is not known.
func styleState(state string) string {
	switch state {
	case "running", "ready":
		return SuccessStyle.Render(state)
	case "not running", "not ready":
		return ErrorStyle.Render(state)
	case "unknown":
		return HelpStyle.Render(state)
	default:
		return state
	}
}

// StyleUsagePercent colors a CPU or memory load percentage in the "System"
// summary of the home screen. It is green below 75%, yellow up to 90%, and
// red above 90%. Thus a host at full load is easy to see.
func StyleUsagePercent(pct float64) string {
	text := fmt.Sprintf("%.0f%%", pct)
	switch {
	case pct >= 90:
		return ErrorStyle.Render(text)
	case pct >= 75:
		return WarningStyle.Render(text)
	default:
		return SuccessStyle.Render(text)
	}
}

// CursorArrow renders the fixed-width cursor column ("   " or " > ") of the
// settings and pick-list tables. Only the arrow has a color.
func CursorArrow(selected bool) string {
	if !selected {
		return "   "
	}
	return " " + CursorStyle.Render(">") + " "
}
