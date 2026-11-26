package keepluscli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// WriteResult 默认打印对齐表格。jsonOut 为真时打印接口原文。
func WriteResult(w io.Writer, res Result, jsonOut bool) error {
	if jsonOut {
		var pretty any
		if json.Unmarshal(res.Raw, &pretty) == nil {
			buf, err := json.MarshalIndent(pretty, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(w, string(buf))
			return err
		}
		_, err := fmt.Fprintln(w, string(res.Raw))
		return err
	}
	sets := []Result{res}
	if len(res.Sets) > 0 {
		sets = res.Sets
	}
	for i, set := range sets {
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if err := writeTable(w, set.Columns, set.Rows); err != nil {
			return err
		}
	}
	return nil
}

func writeTable(w io.Writer, columns []string, rows [][]string) error {
	if len(columns) == 0 && len(rows) == 0 {
		_, err := fmt.Fprintln(w, "(0 行)")
		return err
	}
	widths := make([]int, len(columns))
	for i, col := range columns {
		widths[i] = len([]rune(col))
	}
	norm := make([][]string, len(rows))
	for r, row := range rows {
		line := make([]string, len(columns))
		for i := range columns {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			if n := len([]rune(cell)); n > widths[i] {
				widths[i] = n
			}
			line[i] = cell
		}
		norm[r] = line
	}
	if err := writeRow(w, columns, widths); err != nil {
		return err
	}
	sep := make([]string, len(widths))
	for i, n := range widths {
		if n < 1 {
			n = 1
		}
		sep[i] = strings.Repeat("-", n)
	}
	if err := writeRow(w, sep, widths); err != nil {
		return err
	}
	for _, row := range norm {
		if err := writeRow(w, row, widths); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "(%d 行)\n", len(rows))
	return err
}

func writeRow(w io.Writer, cells []string, widths []int) error {
	var b strings.Builder
	for i, cell := range cells {
		if i > 0 {
			b.WriteString("  ")
		}
		b.WriteString(pad(cell, widths[i]))
	}
	_, err := fmt.Fprintln(w, b.String())
	return err
}

func pad(s string, width int) string {
	n := len([]rune(s))
	if n >= width {
		return s
	}
	return s + strings.Repeat(" ", width-n)
}
