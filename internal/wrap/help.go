package wrap

import (
	"strings"
	"unicode/utf8"
)

// minDescription is the narrowest description kept beside its row.
const minDescription = 30

// Help wraps help text to width, reflowing paragraphs and hanging two-column
// rows at their description; width 0, or text that fits, stays as it is.
func Help(text string, width int) string {
	if width <= 0 || fits(text, width) {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); {
		item, hang := lines[i], hangCol(lines[i])
		j := i + 1
		for ; j < len(lines) && joins(lines[j-1], lines[j], hang); j++ {
			item += " " + strings.TrimLeft(lines[j], " ")
		}
		out = append(out, helpItem(item, hang, width))
		i = j
	}
	return strings.Join(out, "\n")
}

func fits(text string, width int) bool {
	for _, l := range strings.Split(text, "\n") {
		if utf8.RuneCountInString(l) > width {
			return false
		}
	}
	return true
}

func lead(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// hangCol is the column after line's first inner run of 2+ spaces, or its indent.
func hangCol(line string) int {
	n := lead(line)
	for i := n + 1; i+1 < len(line); i++ {
		if line[i] != ' ' || line[i+1] != ' ' {
			continue
		}
		j := i
		for j < len(line) && line[j] == ' ' {
			j++
		}
		if j < len(line) {
			return j
		}
		break
	}
	return n
}

// joins: line continues the item prev is in.
func joins(prev, line string, hang int) bool {
	rest := strings.TrimLeft(line, " ")
	return strings.TrimSpace(prev) != "" && rest != "" &&
		lead(line) == hang && hang != 2 &&
		!strings.HasPrefix(rest, "--") && !strings.HasSuffix(prev, ".")
}

func helpItem(item string, hang, width int) string {
	if utf8.RuneCountInString(item) <= width {
		return item
	}
	n := lead(item)
	switch {
	case hang > n && width-hang >= minDescription:
		return Hang(item, hang, width)
	case hang > n:
		left := strings.TrimRight(item[:hang], " ")
		desc := strings.Repeat(" ", n+6) + item[hang:]
		return Hang(left, n+4, width) + "\n" + Hang(desc, n+6, width)
	case n == 2 && strings.HasPrefix(item[n:], "recall "):
		return Hang(item, n+4, width)
	}
	return Hang(item, hang, width)
}
