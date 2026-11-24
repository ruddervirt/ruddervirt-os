// SPDX-License-Identifier: GPL-3.0-only

package tui

import "strings"

// bigTitleGlyphs is a block-letter font with 5 rows. It has only the letters
// that "RUDDERVIRT" needs.
var bigTitleGlyphs = map[rune][5]string{
	'R': {"████ ", "█   █", "████ ", "█  █ ", "█   █"},
	'U': {"█   █", "█   █", "█   █", "█   █", " ███ "},
	'D': {"████ ", "█   █", "█   █", "█   █", "████ "},
	'E': {"█████", "█    ", "████ ", "█    ", "█████"},
	'V': {"█   █", "█   █", "█   █", " █ █ ", "  █  "},
	'I': {"█████", "  █  ", "  █  ", "  █  ", "█████"},
	'T': {"█████", "  █  ", "  █  ", "  █  ", "  █  "},
}

const bigTitleText = "RUDDERVIRT"

// bigTitleWidth is the width in columns of BigTitle. Each glyph is 5 columns
// wide, with a gap of 1 column between letters and no gap at the end.
var bigTitleWidth = len(bigTitleText)*6 - 1

// BigTitle renders the title of the home screen as a large block-letter
// banner when the terminal is wide enough. If not, it uses the plain bold
// title of the other screens. termWidth 0 (no tea.WindowSizeMsg yet) counts
// as wide enough, like the other width defaults in this package.
func BigTitle(termWidth int) string {
	if termWidth > 0 && termWidth < bigTitleWidth+4 {
		return TitleStyle.Render("RudderVirt")
	}
	rows := make([]string, 5)
	for i, ch := range bigTitleText {
		g := bigTitleGlyphs[ch]
		for r := 0; r < 5; r++ {
			rows[r] += g[r]
			if i < len(bigTitleText)-1 {
				rows[r] += " "
			}
		}
	}
	return TitleStyle.Render(strings.Join(rows, "\n"))
}
