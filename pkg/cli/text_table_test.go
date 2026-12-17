package cli

import (
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func TestTextTableDisplayWidth(t *testing.T) {
	tests := []struct {
		value string
		want  int
	}{
		{value: "", want: 0},
		{value: "plain ASCII", want: 11},
		{value: "界面", want: 4},
		{value: "e\u0301", want: 1},
		{value: "a界b", want: 4},
	}
	for _, test := range tests {
		if got := displayWidth(test.value); got != test.want {
			t.Errorf("displayWidth(%q) = %d, want %d", test.value, got, test.want)
		}
	}
}

func TestTextTableTruncateDisplayWidth(t *testing.T) {
	tests := []struct {
		name  string
		value string
		width int
		want  string
	}{
		{name: "fit ASCII", value: "abc", width: 3, want: "abc"},
		{name: "fit Unicode", value: "界面", width: 4, want: "界面"},
		{name: "ellipsis", value: "abcdefgh", width: 6, want: "abc..."},
		{name: "only ellipsis", value: "abcdefgh", width: 3, want: "..."},
		{name: "two dots", value: "abcdefgh", width: 2, want: ".."},
		{name: "one dot", value: "abcdefgh", width: 1, want: "."},
		{name: "empty", value: "abcdefgh", width: 0, want: ""},
		{name: "negative", value: "abcdefgh", width: -1, want: ""},
		{name: "wide prefix", value: "界面abc", width: 5, want: "界..."},
		{name: "wide rune does not fit prefix", value: "界面abc", width: 4, want: "..."},
		{name: "prefix before wide rune", value: "a界bc", width: 4, want: "a..."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := truncateDisplayWidth(test.value, test.width)
			if got != test.want {
				t.Fatalf("truncateDisplayWidth(%q, %d) = %q, want %q", test.value, test.width, got, test.want)
			}
			if displayWidth(got) > test.width && test.width >= 0 {
				t.Fatalf("truncateDisplayWidth(%q, %d) has display width %d", test.value, test.width, displayWidth(got))
			}
		})
	}
}

func TestTextTableRenderFitUsesNaturalContentWidths(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{MinWidth: 20}, {}},
		Rows: []textTableRow{
			{Cells: []string{"NAME", "VALUE"}},
			{Cells: []string{"a", "x"}},
			{Cells: []string{"long", "y"}},
		},
	}
	want := "NAME  VALUE\na     x\nlong  y"
	if got := table.Render(80); got != want {
		t.Fatalf("Render(80) =\n%q\nwant\n%q", got, want)
	}
}

func TestTextTableRenderUnicodeAlignment(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{}, {}},
		Rows: []textTableRow{
			{Cells: []string{"界面", "x"}},
			{Cells: []string{"ab", "y"}},
		},
	}
	want := "界面  x\nab    y"
	if got := table.Render(80); got != want {
		t.Fatalf("Render(80) = %q, want %q", got, want)
	}
	assertTextTableLayout(t, table, 80)
}

func TestTextTableRenderPadsShortRowsAndPreservesEmptyRows(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{}, {}},
		Rows: []textTableRow{
			{},
			{Cells: []string{"a"}},
			{Cells: []string{"a", "b"}},
		},
	}
	want := "\na\na  b"
	if got := table.Render(80); got != want {
		t.Fatalf("Render(80) = %q, want %q", got, want)
	}
}

func TestTextTableRenderSanitizesCellControls(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{}},
		Rows: []textTableRow{
			{Cells: []string{"a\r\nb\t\x1b[31m"}},
			{Cells: []string{"\x00"}},
		},
	}
	want := "a  b  [31m\n"
	got := table.Render(80)
	if got != want {
		t.Fatalf("Render(80) = %q, want %q", got, want)
	}
	for _, r := range strings.TrimSuffix(got, "\n") {
		if unicode.IsControl(r) {
			t.Fatalf("rendered cell contains control character %q: %q", r, got)
		}
	}
}

func TestTextTableRenderMaxWidthAndMinWidth(t *testing.T) {
	t.Run("maximum caps natural width", func(t *testing.T) {
		table := textTable{Columns: []textTableColumn{{MaxWidth: 5}}, Rows: []textTableRow{{Cells: []string{"abcdefgh"}}}}
		if got := table.Render(80); got != "ab..." {
			t.Fatalf("Render(80) = %q, want %q", got, "ab...")
		}
	})

	table := textTable{
		Columns: []textTableColumn{{MinWidth: 4}, {MinWidth: 2}},
		Rows:    []textTableRow{{Cells: []string{"abcdefgh", "xy"}}},
	}
	tests := []struct {
		width int
		want  string
	}{
		{width: 12, want: "abcdefgh  xy"},
		{width: 8, want: "a...  xy"},
		{width: 7, want: "a......"},
		{width: 6, want: "a....."},
		{width: 5, want: "a...."},
	}
	for _, test := range tests {
		if got := table.Render(test.width); got != test.want {
			t.Errorf("Render(%d) = %q, want %q", test.width, got, test.want)
		}
		assertTextTableLayout(t, table, test.width)
	}
}

func TestTextTableRenderTruncatesWholeLineAtMinimumWidths(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{MinWidth: 6}, {MinWidth: 6}, {MinWidth: 8}},
		Rows:    []textTableRow{{Cells: []string{"aaaaaa", "bbbbbb", "cccccccc"}}},
	}
	// The minimum layout is 24 columns: 6 + 6 + 8 content and two 2-space gaps.
	if got := table.Render(24); got != "aaaaaa  bbbbbb  cccccccc" {
		t.Fatalf("Render(24) = %q, want complete minimum layout", got)
	}
	if got := table.Render(20); got != "aaaaaa  bbbbbb  c..." {
		t.Fatalf("Render(20) = %q, want whole-line truncation with fixed gaps", got)
	}
	assertTextTableLayout(t, table, 20)
}

func TestTextTableShrinkNeverExceedsMinimumWidths(t *testing.T) {
	tests := []struct {
		name        string
		targetWidth int
		want        []int
	}{
		{name: "balanced above minimums", targetWidth: 18, want: []int{7, 6, 5}},
		{name: "target below minimum total", targetWidth: 10, want: []int{6, 4, 2}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			widths := []int{12, 8, 5}
			minimumWidths := []int{6, 4, 2}
			shrinkTextTableWidths(widths, minimumWidths, test.targetWidth)
			for columnIndex, minimumWidth := range minimumWidths {
				if widths[columnIndex] < minimumWidth {
					t.Errorf("column %d width = %d, below minimum %d", columnIndex, widths[columnIndex], minimumWidth)
				}
				if widths[columnIndex] != test.want[columnIndex] {
					t.Errorf("column %d width = %d, want %d", columnIndex, widths[columnIndex], test.want[columnIndex])
				}
			}
		})
	}
}

func TestTextTableRenderWidthsAndTrailingSpaceInvariants(t *testing.T) {
	table := textTable{
		Columns: []textTableColumn{{MinWidth: 2, MaxWidth: 8}, {MinWidth: 3, MaxWidth: 18}, {MinWidth: 1, MaxWidth: 10}},
		Rows: []textTableRow{
			{Cells: []string{"HOP", "ADDRESS", "RTT"}},
			{Cells: []string{"1", "router.example.com", "12.5 ms"}},
			{Cells: []string{"22", "界面.example", "*"}},
			{},
			{Cells: []string{"3"}},
		},
	}
	for _, width := range []int{120, 80, 40, 10, 7, 3, 1} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			assertTextTableLayout(t, table, width)
		})
	}
	for _, width := range []int{0, -1} {
		if got := table.Render(width); got != "" {
			t.Errorf("Render(%d) = %q, want empty", width, got)
		}
	}
}

func assertTextTableLayout(t *testing.T, table textTable, width int) {
	t.Helper()
	rendered := table.Render(width)
	lines := strings.Split(rendered, "\n")
	if len(lines) != len(table.Rows) {
		t.Fatalf("Render(%d) has %d lines, want %d: %q", width, len(lines), len(table.Rows), rendered)
	}
	for lineIndex, line := range lines {
		if got := displayWidth(line); got > width {
			t.Errorf("Render(%d) line %d has display width %d: %q", width, lineIndex, got, line)
		}
		if strings.HasSuffix(line, " ") {
			t.Errorf("Render(%d) line %d has a trailing space: %q", width, lineIndex, line)
		}
		for _, r := range line {
			if unicode.IsControl(r) {
				t.Errorf("Render(%d) line %d contains control character %q", width, lineIndex, r)
			}
		}
	}
}
