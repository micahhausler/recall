// Package learn is the loop that replaces distill (docs/learning.md): a
// cheap cached map pass writes structured observations per session, and a
// reduce pass compares them with the current rules and proposes edits.
//
// The steps: render, map with cache, rule hits, ledger, aging, candidates,
// scope, evidence checks, reduce, apply. The binary, not a model, makes
// every check that holds a proposal back, and every edit to a harness
// settings file.
package learn

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/micahhausler/recall/internal/events"
	"github.com/micahhausler/recall/internal/redact"
)

// assistantBudget is how much of an assistant message survives compression.
// Owner messages are preserved in full; assistant prose is mostly context.
const assistantBudget = 500

// correctionWindow: when the owner's next message is a short correction,
// the preceding assistant text is likely what prompted it, so more of it is
// preserved (muse's context-aware compression).
const (
	correctionMaxWords  = 50
	correctionAssistant = 2000
)

var codeBlockRE = regexp.MustCompile("(?s)```.*?```")

// Render compresses one session's events into the text the map model reads.
// Mechanical, not model-driven: code blocks collapse to [code block], tool
// calls to [tool: name], failures keep what was run and a short tail of its
// output, and owner messages stay whole.
// A session whose events carry message ids renders as a tree, depth
// first, with each fork marked.
func Render(evs []events.Event) string { return render(evs, false) }

// render is Render; with markers set, no cut splits a redaction marker.
func render(evs []events.Event, markers bool) string {
	evs, marks := linearize(evs)
	var b strings.Builder
	for i, e := range evs {
		for _, m := range marks[i] {
			b.WriteString(m)
		}
		if e.Sidechain {
			continue // subagent chatter; the main thread carries the owner
		}
		switch e.Kind {
		case events.UserPrompt:
			fmt.Fprintf(&b, "[owner] %s\n\n", strings.TrimSpace(e.Text))
		case events.AssistantText:
			text := codeBlockRE.ReplaceAllString(e.Text, "[code block]")
			budget := assistantBudget
			if isShortCorrection(evs, i) {
				budget = correctionAssistant
			}
			if len(text) > budget {
				cut := budget
				if k := markerAt(text, cut); markers && k >= 0 {
					cut = k
				}
				text = text[:cut] + " […]"
			}
			fmt.Fprintf(&b, "[assistant] %s\n\n", strings.TrimSpace(text))
		case events.ToolCall:
			fmt.Fprintf(&b, "[tool: %s]\n", e.Tool)
		case events.ToolResult:
			if e.OK != nil && !*e.OK && !benignFailure(e.Tool, e.Input, e.Text) {
				tail := strings.TrimSpace(e.Text)
				if len(tail) > 200 {
					start := len(tail) - 200
					if k := markerAt(tail, start); markers && k >= 0 {
						start = k
					}
					tail = "…" + tail[start:]
				}
				if e.Input != "" {
					fmt.Fprintf(&b, "[tool %s FAILED on `%s`: %s]\n", e.Tool, e.Input, tail)
				} else {
					fmt.Fprintf(&b, "[tool %s FAILED: %s]\n", e.Tool, tail)
				}
			}
		case events.SkillInvoked:
			fmt.Fprintf(&b, "[skill: %s]\n", e.Skill)
		case events.SlashCommand, events.BuiltinCommand:
			fmt.Fprintf(&b, "[command: /%s %s]\n", e.Skill, strings.TrimSpace(e.Text))
		case events.Refusal:
			fmt.Fprintf(&b, "[refusal: %s]\n", e.Text)
		case events.Compact:
			b.WriteString("[earlier turns compacted]\n")
		}
	}
	for _, m := range marks[len(evs)] {
		b.WriteString(m)
	}
	return b.String()
}

// sessionText is the session as a model input carries it: rendered as is,
// or, with redaction on, rendered from redacted events and redacted again.
// rendered is Render(evs) when the caller has it, or empty.
func sessionText(evs []events.Event, rendered string, redacted bool) string {
	if !redacted {
		if rendered == "" {
			return Render(evs)
		}
		return rendered
	}
	// Before rendering, so a truncation can't cut a token past its shape.
	out, _ := redact.String(render(redactEvents(evs), true))
	return out
}

const markerOpen = "[REDACTED:"

// markerAt is the start of the redaction marker a cut at i splits, or -1.
func markerAt(text string, i int) int {
	for k := 0; ; {
		j := strings.Index(text[k:], markerOpen)
		if j < 0 {
			return -1
		}
		j += k
		if j >= i {
			return -1
		}
		end := strings.IndexByte(text[j:], ']')
		if end < 0 {
			return -1
		}
		end += j + 1
		if i < end {
			return j
		}
		k = end
	}
}

// redactEvents copies evs with their text and tool inputs redacted.
func redactEvents(evs []events.Event) []events.Event {
	out := make([]events.Event, len(evs))
	for i, e := range evs {
		e.Text, _ = redact.String(e.Text)
		e.Input, _ = redact.String(e.Input)
		out[i] = e
	}
	return out
}

// Fork markers.
const (
	markEdited      = "[the owner edited the prompt above; what follows replaces it]\n"
	markRegenerated = "[the answer above was regenerated; what follows replaces it]\n"
	markBranch      = "[another branch from the same point]\n"
	markAbandoned   = "[abandoned branch]\n"
	markAbandonEnd  = "[end of abandoned branch]\n"
)

// node is one message in a session's tree.
type node struct {
	evs  []events.Event
	kids []*node
}

// prompt reports whether the message is an owner's prompt.
func (n *node) prompt() bool {
	for _, e := range n.evs {
		if e.Kind == events.UserPrompt {
			return true
		}
	}
	return false
}

// linearize orders a session's events for rendering, with the markers to
// write before each index. A session with no message ids comes back as it
// is. Otherwise each message follows its parent, siblings in file order,
// and an event with no message id stays with the message before it. A
// sibling replaces the earlier one of its own type: a prompt is an edit,
// an answer a regeneration.
func linearize(evs []events.Event) ([]events.Event, map[int][]string) {
	tree := false
	for _, e := range evs {
		if e.MessageID != "" {
			tree = true
			break
		}
	}
	if !tree {
		return evs, nil
	}
	root := &node{}
	nodes := map[string]*node{}
	cur := root
	for _, e := range evs {
		if e.MessageID == "" {
			cur.evs = append(cur.evs, e)
			continue
		}
		n := nodes[e.MessageID]
		if n == nil {
			n = &node{}
			nodes[e.MessageID] = n
			parent := nodes[e.ParentID]
			if parent == nil {
				parent = root
			}
			parent.kids = append(parent.kids, n)
		}
		n.evs = append(n.evs, e)
		cur = n
	}
	out := make([]events.Event, 0, len(evs))
	marks := map[int][]string{}
	mark := func(m string) { marks[len(out)] = append(marks[len(out)], m) }
	var walk func(n *node)
	walk = func(n *node) {
		out = append(out, n.evs...)
		for i, k := range n.kids {
			if i > 0 {
				switch {
				case sameType(n.kids[:i], k) && k.prompt():
					mark(markEdited)
				case sameType(n.kids[:i], k):
					mark(markRegenerated)
				default:
					mark(markBranch)
				}
			}
			replaced := sameType(n.kids[i+1:], k)
			if replaced {
				mark(markAbandoned)
			}
			walk(k)
			if replaced {
				mark(markAbandonEnd)
			}
		}
	}
	walk(root)
	return out, marks
}

// sameType reports whether any of sibs is a prompt exactly when n is.
func sameType(sibs []*node, n *node) bool {
	for _, s := range sibs {
		if s.prompt() == n.prompt() {
			return true
		}
	}
	return false
}

// Shell commands whose nonzero exit is an answer, not a mistake: grep and rg
// exit 1 on no match, diff exits 1 when the files differ, and test (or [)
// exits 1 for false.
var benignExits = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true,
	"diff": true, "test": true, "[": true,
}

// exitCodeRE matches the "Exit code N" line a harness puts before a failed
// shell command's output.
var exitCodeRE = regexp.MustCompile(`^Exit code (\d+)\n?`)

// benignFailure reports whether a failed tool result is an expected nonzero
// exit rather than something going wrong, judged from the command and its
// output. A chain's or pipeline's status is its last command's, so that
// command decides; exit codes above 1 are real errors (grep's bad pattern,
// diff's unreadable file) and still render FAILED. A no-match grep and a
// false test print nothing, so any output beyond the exit-code line means
// something else in the chain went wrong; diff's differences are its output.
func benignFailure(tool, command, output string) bool {
	if !shellTool(tool) || command == "" {
		return false
	}
	code := -1
	if m := exitCodeRE.FindStringSubmatch(output); m != nil {
		code, _ = strconv.Atoi(m[1])
		output = output[len(m[0]):]
	}
	if code > 1 {
		return false
	}
	parts := shellSplitRE.Split(command, -1)
	fields := strings.Fields(parts[len(parts)-1])
	if len(fields) == 0 {
		return false
	}
	cmd := fields[0]
	if i := strings.LastIndexByte(cmd, '/'); i >= 0 {
		cmd = cmd[i+1:] // /usr/bin/grep is grep
	}
	if !benignExits[cmd] {
		return false
	}
	if cmd == "diff" {
		// Differences found is exit 1 exactly; an unknown code could as well
		// be diff's exit 2, trouble.
		return code == 1
	}
	return strings.TrimSpace(output) == ""
}

// isShortCorrection reports whether the next owner message after i is a
// short correction (under correctionMaxWords words).
func isShortCorrection(evs []events.Event, i int) bool {
	for _, e := range evs[i+1:] {
		if e.Sidechain {
			continue
		}
		switch e.Kind {
		case events.UserPrompt:
			return len(strings.Fields(e.Text)) <= correctionMaxWords
		case events.AssistantText, events.Compact:
			return false
		}
	}
	return false
}
