// 表格数字列右对齐（DESIGN_TOKENS §13.5）：模型写表格很少标对齐，数字列左对齐时位数对不齐，
// 读起来像一串散字。完成态正文渲染前，把「没写对齐、且每个非空单元格都是数字」的列改成右对齐。
// 只改分隔行（--- → ---:），不动单元格内容；流式中的正文不处理（表格还没写完）。

package views

import (
	"regexp"
	"strings"
)

var (
	// mdDelimCell 是分隔行的一格：可选冒号 + 至少一个短横 + 可选冒号。
	mdDelimCell = regexp.MustCompile(`^\s*:?-+:?\s*$`)
	// mdNumericCell 是「数字」单元格：可带正负号、货币符、千分位、小数，以及常见单位与百分号。
	mdNumericCell = regexp.MustCompile(`^[-+−]?[$¥€£]?\d[\d,]*(\.\d+)?\s?(%|‰|ms|s|min|h|KB|MB|GB|TB|B|k|K|M|x|×|tokens?)?$`)
	// mdFence 是代码围栏的开头。
	mdFence = regexp.MustCompile("^\\s{0,3}(```|~~~)")
)

// splitTableRow 按未转义的竖线切一行表格，去掉首尾的空边。
func splitTableRow(line string) []string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, `\|`) {
		t = t[:len(t)-1]
	}
	var cells []string
	var b strings.Builder
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '\\' && i+1 < len(t) && t[i+1] == '|':
			b.WriteString(`\|`)
			i++
		case t[i] == '|':
			cells = append(cells, b.String())
			b.Reset()
		default:
			b.WriteByte(t[i])
		}
	}
	return append(cells, b.String())
}

// isDelimRow 报告一行是不是表格分隔行，以及它有几列。
func isDelimRow(line string) ([]string, bool) {
	if !strings.Contains(line, "-") {
		return nil, false
	}
	cells := splitTableRow(line)
	for _, c := range cells {
		if !mdDelimCell.MatchString(c) {
			return nil, false
		}
	}
	return cells, true
}

// AlignNumericTables 返回把纯数字列改成右对齐后的 Markdown；没有需要改的表格时原样返回。
func AlignNumericTables(src string) string {
	if !strings.Contains(src, "|") || !strings.Contains(src, "-") {
		return src
	}
	lines := strings.Split(src, "\n")
	changed := false
	inFence := false
	for i := 0; i < len(lines); i++ {
		if mdFence.MatchString(lines[i]) {
			inFence = !inFence
			continue
		}
		if inFence || i == 0 || !strings.Contains(lines[i-1], "|") {
			continue
		}
		delim, ok := isDelimRow(lines[i])
		if !ok || len(splitTableRow(lines[i-1])) != len(delim) {
			continue
		}
		// 表体：分隔行之后、到空行或不含竖线的行为止。
		end := i + 1
		for end < len(lines) && strings.TrimSpace(lines[end]) != "" && strings.Contains(lines[end], "|") {
			end++
		}
		numeric := make([]bool, len(delim))
		seen := make([]bool, len(delim))
		for c := range numeric {
			numeric[c] = !strings.Contains(delim[c], ":")
		}
		for _, row := range lines[i+1 : end] {
			cells := splitTableRow(row)
			for c := range numeric {
				if c >= len(cells) {
					continue
				}
				v := strings.TrimSpace(cells[c])
				if v == "" || v == "-" || v == "—" {
					continue
				}
				seen[c] = true
				if !mdNumericCell.MatchString(v) {
					numeric[c] = false
				}
			}
		}
		rowChanged := false
		for c := range delim {
			if numeric[c] && seen[c] {
				delim[c] = " " + strings.TrimSpace(delim[c]) + ": "
				rowChanged = true
			}
		}
		if rowChanged {
			lines[i] = "|" + strings.Join(delim, "|") + "|"
			changed = true
		}
		i = end - 1
	}
	if !changed {
		return src
	}
	return strings.Join(lines, "\n")
}
