// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/term"
)

// numpadKeySS3 maps the third byte of the SS3 sequence (ESC O <byte>) of the
// VT220 and xterm "application keypad mode", for the numpad digits and
// Enter. It maps each byte to the plain ASCII byte that bubbletea already
// reads as that key from the main keyboard.
//
// The sequence table of bubbletea (key.go) maps only ESC O A-D (arrows) and
// P-S (F1-F4). A terminal can stay in application keypad mode, for example
// after an ncurses program that did not reset it. On that terminal, a numpad
// digit or Enter becomes unreadable bytes without this map. See
// rewriteNumpadSequences and numpadKeyStdin.
var numpadKeySS3 = map[byte]byte{
	'p': '0', 'q': '1', 'r': '2', 's': '3', 't': '4',
	'u': '5', 'v': '6', 'w': '7', 'x': '8', 'y': '9',
	'M': '\r', // keypad Enter
}

// rewriteNumpadSequences changes each ESC O <byte> sequence in b that
// numpadKeySS3 knows into its one-byte replacement. It makes b shorter in
// place and returns the new length. If a sequence is split across two Read
// calls, it does not change the sequence, and the bubbletea parser handles
// it. A real terminal does not split sequences.
func rewriteNumpadSequences(b []byte) int {
	w := 0
	for r := 0; r < len(b); {
		if b[r] == 0x1b && r+2 < len(b) && b[r+1] == 'O' {
			if repl, ok := numpadKeySS3[b[r+2]]; ok {
				b[w] = repl
				w++
				r += 3
				continue
			}
		}
		b[w] = b[r]
		w++
		r++
	}
	return w
}

// numpadKeyStdin wraps a terminal file and changes numpad SS3 sequences (see
// rewriteNumpadSequences) before the ANSI parser of bubbletea reads them. It
// embeds *os.File, so it still has the io.ReadWriteCloser and Fd()
// interfaces that bubbletea and cancelreader need for raw mode and reads
// that can be cancelled. It replaces only Read.
type numpadKeyStdin struct {
	*os.File
}

func (s numpadKeyStdin) Read(p []byte) (int, error) {
	n, err := s.File.Read(p)
	if n > 0 {
		n = rewriteNumpadSequences(p[:n])
	}
	return n, err
}

// ProgramOptions wraps stdin in numpadKeyStdin only if stdin is a terminal.
// If not, it returns nil, and the default input handling of bubbletea (which
// opens /dev/tty if necessary) applies with no change.
func ProgramOptions() []tea.ProgramOption {
	if term.IsTerminal(os.Stdin.Fd()) {
		return []tea.ProgramOption{tea.WithInput(numpadKeyStdin{os.Stdin})}
	}
	return nil
}
