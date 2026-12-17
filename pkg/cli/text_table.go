package cli

import (
	"strings"
	"unicode"

	"github.com/mattn/go-runewidth"
)

type textTableColumn struct {
	MinWidth int
	MaxWidth int
}

type textTableRow struct {
	Cells []string
}

type textTable struct {
	Columns []textTableColumn
	Rows    []textTableRow
}

func displayWidth(value string) int {
	return runewidth.StringWidth(value)
}

func truncateDisplayWidth(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if displayWidth(value) <= width {
		return value
	}
	if width < 3 {
		return strings.Repeat(".", width)
	}

	const ellipsis = "..."
	prefixWidth := width - len(ellipsis)
	usedWidth := 0
	var prefix strings.Builder
	for _, r := range value {
		runeWidth := runewidth.RuneWidth(r)
		if usedWidth+runeWidth > prefixWidth {
			break
		}
		prefix.WriteRune(r)
		usedWidth += runeWidth
	}
	return prefix.String() + ellipsis
}

func (t textTable) Render(width int) string {
	if width <= 0 || len(t.Rows) == 0 {
		return ""
	}
	if len(t.Columns) == 0 {
		return strings.Repeat("\n", len(t.Rows)-1)
	}

	cells := make([][]string, len(t.Rows))
	naturalWidths := make([]int, len(t.Columns))
	for rowIndex, row := range t.Rows {
		cells[rowIndex] = make([]string, len(t.Columns))
		for columnIndex := range t.Columns {
			if columnIndex >= len(row.Cells) {
				continue
			}
			cell := sanitizeTextTableCell(row.Cells[columnIndex])
			cells[rowIndex][columnIndex] = cell
			if cellWidth := displayWidth(cell); cellWidth > naturalWidths[columnIndex] {
				naturalWidths[columnIndex] = cellWidth
			}
		}
	}

	minimumWidths := make([]int, len(t.Columns))
	for columnIndex, column := range t.Columns {
		if column.MaxWidth > 0 && naturalWidths[columnIndex] > column.MaxWidth {
			naturalWidths[columnIndex] = column.MaxWidth
		}
		minimumWidths[columnIndex] = column.MinWidth
		if minimumWidths[columnIndex] < 0 {
			minimumWidths[columnIndex] = 0
		}
		if minimumWidths[columnIndex] > naturalWidths[columnIndex] {
			minimumWidths[columnIndex] = naturalWidths[columnIndex]
		}
	}

	const gap = 2
	widths := append([]int(nil), naturalWidths...)
	shrinkTextTableWidths(widths, minimumWidths, width-gap*(len(t.Columns)-1))
	lines := strings.Split(renderTextTableRows(cells, widths, gap), "\n")
	for lineIndex, line := range lines {
		lines[lineIndex] = strings.TrimRight(truncateDisplayWidth(line, width), " ")
	}
	return strings.Join(lines, "\n")
}

func sanitizeTextTableCell(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

// shrinkTextTableWidths repeatedly lowers the widest columns, stopping at
// their minimum widths. This keeps the layout independent of column meanings.
func shrinkTextTableWidths(widths, minimumWidths []int, targetWidth int) {
	excessWidth := textTableWidthSum(widths) - targetWidth
	for excessWidth > 0 {
		widest := 0
		for columnIndex, columnWidth := range widths {
			if columnWidth > minimumWidths[columnIndex] && columnWidth > widest {
				widest = columnWidth
			}
		}
		if widest == 0 {
			return
		}

		var widestColumns []int
		nextWidest := 0
		for columnIndex, columnWidth := range widths {
			switch {
			case columnWidth == widest && columnWidth > minimumWidths[columnIndex]:
				widestColumns = append(widestColumns, columnIndex)
			case columnWidth < widest && columnWidth > nextWidest:
				nextWidest = columnWidth
			}
		}

		level := nextWidest
		for _, columnIndex := range widestColumns {
			if minimumWidths[columnIndex] > level {
				level = minimumWidths[columnIndex]
			}
		}
		reductionPerColumn := widest - level
		availableReduction := reductionPerColumn * len(widestColumns)
		if availableReduction <= excessWidth {
			for _, columnIndex := range widestColumns {
				widths[columnIndex] = level
			}
			excessWidth -= availableReduction
			continue
		}

		reduction := excessWidth / len(widestColumns)
		remainder := excessWidth % len(widestColumns)
		for _, columnIndex := range widestColumns {
			widths[columnIndex] -= reduction
		}
		// Put indivisible reductions on the right, preserving earlier content.
		for index := 0; index < remainder; index++ {
			widths[widestColumns[len(widestColumns)-1-index]]--
		}
		excessWidth = 0
	}
}

func textTableWidthSum(widths []int) int {
	total := 0
	for _, width := range widths {
		total += width
	}
	return total
}

func renderTextTableRows(cells [][]string, widths []int, gap int) string {
	lines := make([]string, len(cells))
	for rowIndex, row := range cells {
		var line strings.Builder
		for columnIndex, columnWidth := range widths {
			if columnIndex > 0 {
				line.WriteString(strings.Repeat(" ", gap))
			}
			cell := truncateDisplayWidth(row[columnIndex], columnWidth)
			line.WriteString(cell)
			line.WriteString(strings.Repeat(" ", columnWidth-displayWidth(cell)))
		}
		lines[rowIndex] = strings.TrimRight(line.String(), " ")
	}
	return strings.Join(lines, "\n")
}
