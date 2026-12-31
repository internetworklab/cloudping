package utils

import "testing"

func TestSanitizePlainTextRemovesTerminalControls(t *testing.T) {
	input := "\x1b[31mred\x1b[0m\x1b]0;title\a\x1bPprivate\x1b\\\x1b7\x1b(0\x00\r\n中文🙂\tend"
	want := "red\n中文🙂\tend"
	if got := SanitizePlainText(input); got != want {
		t.Fatalf("sanitized text = %q, want %q", got, want)
	}
}

func TestSanitizePlainTextRemovesUnterminatedSequence(t *testing.T) {
	if got := SanitizePlainText("safe\x1b]0;unterminated"); got != "safe" {
		t.Fatalf("unterminated OSC = %q", got)
	}
}
