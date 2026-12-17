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

func detectOutputCapabilities(out io.Writer) outputCapabilities {
	capabilities := outputCapabilities{width: defaultOutputWidth}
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
