package cli

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/hinshun/vt10x"
	"github.com/mattn/go-runewidth"
)

// VirtualTerminal is a user-space terminal screen. It accepts the same bytes
// as a terminal, including ANSI control sequences, and exposes only the latest
// rendered text frame to non-streaming adapters.
type VirtualTerminal struct {
	terminal vt10x.Terminal
	width    int
	height   int
	mu       sync.Mutex
	pending  []byte
}

// NewVirtualTerminal creates an interactive terminal with a fixed screen size.
func NewVirtualTerminal(width, height int) (*VirtualTerminal, error) {
	if width < 1 || height < 1 {
		return nil, fmt.Errorf("terminal dimensions must be positive, got %dx%d", width, height)
	}
	terminal := vt10x.New(vt10x.WithSize(width, height))
	// A real PTY normally performs ONLCR output processing. Enable the
	// equivalent terminal newline mode so Go's \n output starts at column zero.
	if _, err := terminal.Write([]byte("\x1b[20h")); err != nil {
		return nil, fmt.Errorf("initialize virtual terminal: %w", err)
	}
	return &VirtualTerminal{terminal: terminal, width: width, height: height}, nil
}

// Write feeds terminal output into the emulator without exposing raw ANSI
// bytes to callers. Incomplete UTF-8 runes are retained across writes because
// vt10x itself does not preserve them.
func (t *VirtualTerminal) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data := make([]byte, 0, len(t.pending)+len(p))
	data = append(data, t.pending...)
	data = append(data, p...)
	t.pending = nil
	complete := data
	if !utf8.Valid(data) {
		for start := len(data) - 1; start >= 0 && len(data)-start < utf8.UTFMax; start-- {
			if !utf8.RuneStart(data[start]) {
				continue
			}
			if !utf8.FullRune(data[start:]) {
				complete = data[:start]
				t.pending = append(t.pending, data[start:]...)
			}
			break
		}
	}
	if len(complete) > 0 {
		if _, err := t.terminal.Write(complete); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// TerminalSize implements TerminalSizer.
func (t *VirtualTerminal) TerminalSize() (width, height int) {
	return t.width, t.height
}

// LatestFrame returns the visible screen as plain text. SGR attributes such as
// color and bold are intentionally rendered as text without escape sequences.
// Right padding and blank rows below the used screen are omitted.
func (t *VirtualTerminal) LatestFrame() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(t.terminal.String(), "\n")
	wrapped := make([]string, 0, len(lines))
	for index := range lines {
		lines[index] = strings.TrimRight(lines[index], " ")
		wrapped = append(wrapped, wrapTerminalLine(lines[index], t.width)...)
	}
	lines = wrapped
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > t.height {
		lines = lines[len(lines)-t.height:]
	}
	return strings.Join(lines, "\n")
}

func wrapTerminalLine(line string, width int) []string {
	if width <= 0 || line == "" {
		return []string{""}
	}
	lines := make([]string, 0, 1)
	var current strings.Builder
	column := 0
	for _, r := range line {
		runeWidth := runewidth.RuneWidth(r)
		if runeWidth < 0 {
			runeWidth = 0
		}
		if column > 0 && column+runeWidth > width {
			lines = append(lines, current.String())
			current.Reset()
			column = 0
		}
		current.WriteRune(r)
		column += runeWidth
		if column >= width {
			lines = append(lines, current.String())
			current.Reset()
			column = 0
		}
	}
	if current.Len() > 0 || len(lines) == 0 {
		lines = append(lines, current.String())
	}
	return lines
}
