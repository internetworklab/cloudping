package cli

import (
	"fmt"
	"strings"
	"testing"
)

func TestVirtualTerminalReturnsOnlyLatestRenderedFrame(t *testing.T) {
	terminal, err := NewVirtualTerminal(32, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(terminal, "header\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(terminal, "\x1b7\x1b[?25lold frame"); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(terminal, "\x1b8\x1b[0J\x1b[1;31mnew frame\x1b[0m\x1b[?25h"); err != nil {
		t.Fatal(err)
	}
	frame := terminal.LatestFrame()
	if frame != "header\nnew frame" {
		t.Fatalf("latest frame = %q", frame)
	}
	if strings.Contains(frame, "old frame") || strings.Contains(frame, "\x1b") {
		t.Fatalf("raw or stale terminal output leaked: %q", frame)
	}
	capabilities := detectOutputCapabilities(terminal)
	if !capabilities.interactive || capabilities.width != 32 {
		t.Fatalf("injected capabilities = %+v", capabilities)
	}
}

func TestVirtualTerminalHandlesNewlinesAndScrollsAtDeclaredHeight(t *testing.T) {
	terminal, err := NewVirtualTerminal(20, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(terminal, "one\ntwo\nthree\nfour"); err != nil {
		t.Fatal(err)
	}
	if got := terminal.LatestFrame(); got != "two\nthree\nfour" {
		t.Fatalf("scrolled frame = %q", got)
	}
}

func TestVirtualTerminalRejectsInvalidDimensions(t *testing.T) {
	if _, err := NewVirtualTerminal(0, 20); err == nil {
		t.Fatal("zero terminal width was accepted")
	}
	if _, err := NewVirtualTerminal(80, -1); err == nil {
		t.Fatal("negative terminal height was accepted")
	}
}

func TestVirtualTerminalPreservesRunesSplitAcrossWrites(t *testing.T) {
	terminal, err := NewVirtualTerminal(40, 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []byte("A中🙂\nB") {
		if n, err := terminal.Write([]byte{value}); err != nil || n != 1 {
			t.Fatalf("one-byte write = %d, %v", n, err)
		}
	}
	if got := terminal.LatestFrame(); got != "A中🙂\nB" {
		t.Fatalf("split UTF-8 frame = %q", got)
	}
}

func TestVirtualTerminalWrapsWideRunesToDisplayWidth(t *testing.T) {
	terminal, err := NewVirtualTerminal(4, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := terminal.Write([]byte("界界X")); err != nil {
		t.Fatal(err)
	}
	if got := terminal.LatestFrame(); got != "界界\nX" {
		t.Fatalf("wide-rune frame = %q", got)
	}
}
