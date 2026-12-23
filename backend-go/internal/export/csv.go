// CSV as Python's csv module writes it (delimiter ";", minimal quoting): Go's encoding/csv quotes differently.

package export

import (
	"math"
	"strings"
)

func writeRow(out *strings.Builder, row []string) {
	// A row of one empty field would read as an empty line
	if len(row) == 1 && row[0] == "" {
		out.WriteString("\"\"\r\n")
		return
	}
	for i, field := range row {
		if i > 0 {
			out.WriteByte(';')
		}
		if !strings.ContainsAny(field, ";\"\r\n") {
			out.WriteString(field)
			continue
		}
		out.WriteByte('"')
		out.WriteString(strings.ReplaceAll(field, `"`, `""`))
		out.WriteByte('"')
	}
	out.WriteString("\r\n")
}

// CSV is a file that Excel opens correctly with a German or Swiss locale: BOM and semicolons.
func CSV(header []string, rows [][]string) string {
	var out strings.Builder
	out.WriteString("\ufeff")
	writeRow(&out, header)
	for _, row := range rows {
		writeRow(&out, row)
	}
	return out.String()
}

// Bool is a truth value in the raw tables, as Python writes it.
func Bool(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

// KiloBytes is round(size / 1024): halves go to the even number.
func KiloBytes(size int64) int64 { return int64(math.RoundToEven(float64(size) / 1024)) }
