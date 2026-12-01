package codex

import (
	"regexp"
	"strings"
)

// token is one shell word, with its quotes removed, or an operator.
type token struct {
	text string
	op   bool
}

// lex splits a command line into words and operators, honoring quotes,
// escapes, $( ), backticks, and comments. It stops at a heredoc, whose
// body isn't commands; a here-string is a redirection.
func lex(line string) []token {
	var toks []token
	var b strings.Builder
	inWord, quoted := false, false
	flush := func() {
		if inWord {
			toks = append(toks, token{text: b.String()})
		}
		b.Reset()
		inWord, quoted = false, false
	}
	emit := func(op string) {
		flush()
		toks = append(toks, token{text: op, op: true})
	}
	next := func(i int) byte {
		if i+1 < len(line) {
			return line[i+1]
		}
		return 0
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\'':
			end := len(line)
			if j := strings.IndexByte(line[i+1:], '\''); j >= 0 {
				end = i + 1 + j
			}
			b.WriteString(line[i+1 : end])
			i = end
			inWord, quoted = true, true
		case c == '"':
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				b.WriteByte(line[i])
			}
			inWord, quoted = true, true
		case c == '\\':
			if i++; i < len(line) && line[i] != '\n' {
				b.WriteByte(line[i])
				inWord, quoted = true, true
			}
		case c == '$' && next(i) == '(':
			j := closing(line, i+1)
			b.WriteString(line[i:j])
			i = j - 1
			inWord = true
		case c == '`':
			end := len(line)
			if j := strings.IndexByte(line[i+1:], '`'); j >= 0 {
				end = i + j + 2
			}
			b.WriteString(line[i:end])
			i = end - 1
			inWord = true
		case c == '#' && !inWord:
			j := strings.IndexByte(line[i:], '\n')
			if j < 0 {
				i = len(line)
			} else {
				i += j - 1
			}
		case c == ' ' || c == '\t':
			flush()
		case c == '<' || c == '>':
			fd := ""
			if inWord && !quoted && digitsRE.MatchString(b.String()) {
				fd = b.String()
				b.Reset()
				inWord = false
			}
			if strings.HasPrefix(line[i:], "<<<") {
				emit(fd + "<<<")
				i += 2
				continue
			}
			if c == '<' && next(i) == '<' {
				emit("<<")
				return toks
			}
			op := fd + string(c)
			if n := next(i); c == '>' && (n == '>' || n == '|') {
				op += string(n)
				i++
			}
			if next(i) == '&' {
				op += "&"
				i++
			}
			emit(op)
		case c == '&' && next(i) == '>':
			op := "&>"
			i++
			if next(i) == '>' {
				op += ">"
				i++
			}
			emit(op)
		case c == '&' || c == '|':
			op := string(c)
			if n := next(i); n == c || c == '|' && n == '&' {
				op += string(n)
				i++
			}
			emit(op)
		case c == ';' || c == '(' || c == ')' || c == '\n':
			emit(string(c))
		default:
			b.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return toks
}

var digitsRE = regexp.MustCompile(`^[0-9]+$`)

// closing is the index just past the ) that closes the ( at open.
func closing(line string, open int) int {
	depth := 0
	for j := open; j < len(line); j++ {
		switch line[j] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return j + 1
			}
		}
	}
	return len(line)
}

// simpleCommands are a command line's simple commands, as words with
// their redirections dropped. One that sends stdout into a file is left
// out, and nothing from a heredoc on is read.
func simpleCommands(line string) [][]string {
	var out [][]string
	var words []string
	writes := false
	for toks, i := lex(line), 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case !t.op:
			words = append(words, t.text)
			continue
		case t.text == "<<":
			return out
		case strings.ContainsAny(t.text, "<>"):
			target := ""
			if i+1 < len(toks) && !toks[i+1].op {
				i++
				target = toks[i].text
			}
			writes = writes || writesFile(t.text, target)
			continue
		}
		if len(words) > 0 && !writes {
			out = append(out, words)
		}
		words, writes = nil, false
	}
	if len(words) > 0 && !writes {
		out = append(out, words)
	}
	return out
}

// writesFile reports whether a redirection sends stdout into a file other
// than /dev/null.
func writesFile(op, target string) bool {
	if strings.Contains(op, "<") || target == "/dev/null" {
		return false
	}
	fd := strings.TrimRight(op, ">|&")
	if strings.HasSuffix(op, "&") && (digitsRE.MatchString(target) || target == "-") {
		return false
	}
	return fd == "" || fd == "1"
}

// assignRE is a VAR=value prefix.
var assignRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// sudoArgs are sudo's flags that take a value.
var sudoArgs = map[string]bool{"-u": true, "-g": true, "-C": true, "-D": true, "-p": true, "-r": true, "-t": true, "-T": true, "-U": true}

// prefixWords come before a command's name.
var prefixWords = map[string]bool{"if": true, "elif": true, "then": true, "else": true, "while": true, "until": true,
	"do": true, "{": true, "!": true, "time": true, "command": true, "exec": true}

// commandWords drops what precedes a command's name: assignments, sudo and
// its flags, and prefixWords.
func commandWords(words []string) []string {
	for len(words) > 0 {
		switch w := words[0]; {
		case assignRE.MatchString(w), prefixWords[w]:
			words = words[1:]
		case w == "sudo":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				arg := sudoArgs[words[0]]
				words = words[1:]
				if arg && len(words) > 0 {
					words = words[1:]
				}
			}
		default:
			return words
		}
	}
	return nil
}
