package cli

import (
	"io"
	"os"

	"golang.org/x/term"
)

const defaultOutputWidth = 80

type outputCapabilities struct {
	interactive bool
	width       int
}

// TerminalSizer lets an in-memory or remote terminal declare its dimensions.
// Implementing this interface marks the writer as interactive; height is used
// by virtual terminals to bound their screen, while renderers use the width.
type TerminalSizer interface {
	TerminalSize() (width, height int)
}

func detectOutputCapabilities(out io.Writer) outputCapabilities {
	capabilities := outputCapabilities{width: defaultOutputWidth}
	if terminal, ok := out.(TerminalSizer); ok {
		width, _ := terminal.TerminalSize()
		if width > 0 {
			capabilities.width = width
		}
		capabilities.interactive = true
		return capabilities
	}
	file, ok := out.(*os.File)
	if !ok {
		return capabilities
	}
	fd := int(file.Fd())
	if !term.IsTerminal(fd) {
		return capabilities
	}
	capabilities.interactive = true
	if width, _, err := term.GetSize(fd); err == nil && width > 0 {
		capabilities.width = width
	}
	return capabilities
}
