package utils

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SanitizePlainText removes terminal control sequences while preserving
// readable Unicode text and ordinary line formatting.
func SanitizePlainText(value string) string {
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "\uFFFD")
	}
	input := []rune(value)
	var output strings.Builder
	output.Grow(len(value))
	for index := 0; index < len(input); {
		r := input[index]
		switch r {
		case '\x1b':
			index = skipEscapeSequence(input, index)
			continue
		case '\r':
			if index+1 < len(input) && input[index+1] == '\n' {
				index++
			}
			output.WriteByte('\n')
		case '\n', '\t':
			output.WriteRune(r)
		default:
			if !unicode.IsControl(r) {
				output.WriteRune(r)
			}
		}
		index++
	}
	return output.String()
}

func skipEscapeSequence(input []rune, index int) int {
	if index+1 >= len(input) {
		return len(input)
	}
	switch input[index+1] {
	case '[':
		for current := index + 2; current < len(input); current++ {
			if input[current] >= 0x40 && input[current] <= 0x7e {
				return current + 1
			}
		}
	case ']', 'P', '^', '_':
		for current := index + 2; current < len(input); current++ {
			if input[current] == '\a' {
				return current + 1
			}
			if input[current] == '\x1b' && current+1 < len(input) && input[current+1] == '\\' {
				return current + 2
			}
		}
	case '(', ')', '*', '+':
		if index+2 < len(input) {
			return index + 3
		}
	default:
		return index + 2
	}
	return len(input)
}
