package learn

import (
	"regexp"
	"strings"
)

// Proposal is one block of a reduce's proposals.md.
type Proposal struct {
	Kind, Title string
	// Target and Name are the block's "- target:" and "- name:" values;
	// Rule is its "- rule:" text, with any lines under it.
	Target, Name, Rule string
	// Replaces is the id of the rule a reword, retire, or graduate changes
	// ("- replaces:"). Candidates and Evidence are the candidate ids and
	// the session ids under "- evidence:".
	Replaces   string
	Candidates []string
	Evidence   []string
	// Enforce, Hook, and Permission say how a graduate wants its rule
	// enforced ("- enforce:", "- hook:", "- permission:").
	Enforce, Hook, Permission string
	// Displaces is the id of the rule an add removes to stay within its
	// target's budget ("- displaces:").
	Displaces string
	// Text is the whole block, heading included.
	Text string
}

var fieldRE = regexp.MustCompile(`^- ([a-z]+):\s?(.*)$`)

var ruleIDRE = regexp.MustCompile(`r-\d+`)

// ruleHash keys a proposal's rule text, ignoring how it wraps.
func ruleHash(rule string) string {
	if strings.TrimSpace(rule) == "" {
		return ""
	}
	return textHash(strings.Join(strings.Fields(rule), " "))
}

// ParseProposals returns the proposal blocks in a reduce's output, in
// order. Blocks under a section other than "## Proposals" aren't
// proposals; the notes the binary appends live there.
func ParseProposals(md string) []Proposal {
	var out []Proposal
	var cur *Proposal
	var lines, rule []string
	field := ""
	inProposals := true
	flush := func() {
		if cur != nil {
			cur.Text = strings.TrimRight(strings.Join(lines, "\n"), "\n")
			cur.Rule = strings.TrimSpace(strings.Join(rule, "\n"))
			out = append(out, *cur)
		}
		cur, lines, rule, field = nil, nil, nil, ""
	}
	for _, line := range strings.Split(md, "\n") {
		if rest, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			inProposals = strings.EqualFold(strings.TrimSpace(rest), "proposals")
			continue
		}
		if rest, ok := strings.CutPrefix(line, "### "); ok {
			flush()
			if inProposals {
				kind, title, _ := strings.Cut(rest, ":")
				cur = &Proposal{Kind: strings.ToLower(strings.TrimSpace(kind)), Title: strings.TrimSpace(title)}
				lines = []string{line}
			}
			continue
		}
		if cur == nil {
			continue
		}
		lines = append(lines, line)
		if m := fieldRE.FindStringSubmatch(line); m != nil {
			field = m[1]
			v := strings.TrimSpace(m[2])
			switch {
			case field == "target" && cur.Target == "":
				cur.Target = strings.Trim(v, "`")
			case field == "name" && cur.Name == "":
				cur.Name = strings.TrimPrefix(strings.Trim(v, "`"), "/")
			case field == "rule" && rule == nil:
				rule = []string{v}
			case field == "enforce" && cur.Enforce == "":
				cur.Enforce = v
			case field == "hook" && cur.Hook == "":
				cur.Hook = v
			case field == "permission" && cur.Permission == "":
				cur.Permission = v
			case field == "displaces" && cur.Displaces == "":
				cur.Displaces = ruleIDRE.FindString(v)
			case field == "replaces" && cur.Replaces == "":
				cur.Replaces = ruleIDRE.FindString(v)
			case field == "evidence" && cur.Evidence == nil && cur.Candidates == nil:
				cur.Candidates, cur.Evidence = evidenceIDs(v)
			}
			continue
		}
		if field == "rule" && strings.TrimSpace(line) != "" {
			rule = append(rule, strings.TrimSpace(line)) // the rule's own sub-bullets
		}
	}
	flush()
	return out
}

// evidenceIDs reads an evidence line's candidate and session ids, strictly.
// A candidate id counts only outside parentheses; a parenthesized note (the
// shape ExpandEvidence writes, like "c-0001 (tool-derived repeats; sessions
// s-a, s-b)") contributes only the tokens after its "sessions" label; and a
// rule id (an ablation retire cites one) is never evidence. Everything else
// on the line stays out of the proposal, so no label leaks into
// Review.Evidence and the ledger's lineage.
func evidenceIDs(v string) (candidates, sessions []string) {
	depth := 0
	inSessions := false
	var tok strings.Builder
	emit := func() {
		id := tok.String()
		tok.Reset()
		switch {
		case id == "":
		case ruleIDRE.FindString(id) == id: // a rule id, dropped anywhere
		case depth > 0:
			switch {
			case id == "sessions" || id == "session":
				inSessions = true
			case inSessions && id != "and":
				sessions = append(sessions, id)
			}
		case candidateIDRE.MatchString(id):
			candidates = append(candidates, id)
		case id != "sessions" && id != "session" && id != "and":
			sessions = append(sessions, id)
		}
	}
	for _, r := range v {
		switch {
		case r == '(':
			emit()
			depth++
			inSessions = false
		case r == ')':
			emit()
			if depth > 0 {
				depth--
			}
			inSessions = false
		case strings.ContainsRune(", `;", r):
			emit()
		default:
			tok.WriteRune(r)
		}
	}
	emit()
	return candidates, sessions
}
