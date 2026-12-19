package learn

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/micahhausler/recall/internal/review"
)

// hookScriptOK checks a graduated hook's script as staged. A hook may only
// block a call, by exiting 2.
func (a *Applier) hookScriptOK(m mapping, script string) error {
	at, _ := m.at(script)
	data, err := os.ReadFile(at)
	if err != nil {
		return fmt.Errorf("the model reported it applied but wrote no script at %s", at)
	}
	return hookScriptTripwire(data)
}

// hookOutputFields are the JSON output fields Claude Code reads from a
// hook to approve or block an action, stop the session, rewrite a tool's
// input or output, or feed text back into the conversation, per
// https://code.claude.com/docs/en/hooks (the current home of
// https://docs.claude.com/en/docs/claude-code/hooks), checked 2026-11:
//
//   - continue, stopReason: stop the session after the hook, with a message
//     the model sees; suppressOutput and systemMessage shape what's shown.
//   - decision, reason: the older top-level form. "approve"/"block" on
//     PreToolUse is deprecated in favor of permissionDecision, but
//     decision: "block" is still current for UserPromptSubmit, PostToolUse,
//     Stop, SubagentStop, and others.
//   - hookSpecificOutput members: permissionDecision ("allow", "deny",
//     "ask", "defer") and permissionDecisionReason approve or block a
//     PreToolUse call; updatedInput rewrites the tool input; additionalContext
//     injects text into the conversation; updatedToolOutput and
//     updatedMCPToolOutput replace what a tool returned; retry lets a denied
//     call be retried (PermissionDenied).
//   - PermissionRequest's decision object: behavior ("allow"/"deny"),
//     updatedInput, updatedPermissions, message, interrupt.
//
// hookEventName isn't listed on its own: it only labels hookSpecificOutput,
// which is, and hook_event_name is in every hook's input. Matching is on
// collapsed lowercase text, longest field first, so each hit names the most
// specific field.
var hookOutputFields = []string{
	"permissiondecisionreason",
	"permissiondecision",
	"updatedmcptooloutput",
	"hookspecificoutput",
	"updatedtooloutput",
	"updatedpermissions",
	"additionalcontext",
	"suppressoutput",
	"systemmessage",
	"updatedinput",
	"stopreason",
	"interrupt",
	"behavior",
	"decision",
	"continue",
	"reason",
	"retry",
}

var (
	// hookEscape is a shell or printf character escape that could spell a
	// field one byte at a time: \xNN, \uNNNN, or octal \NNN.
	hookEscape = regexp.MustCompile(`\\(?:x[0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|[0-7]{1,3})`)
	// hookVerb is a printf conversion, which splices arguments between the
	// literal text around it.
	hookVerb = regexp.MustCompile(`%[-+ #0-9.*]*[a-zA-Z]`)
	// hookB64 is a token long enough to decode into a field name.
	hookB64 = regexp.MustCompile(`[A-Za-z0-9+/_-]{8,}={0,2}`)
)

// hookScriptTripwire refuses a hook script that names any of the harness's
// hook output fields. A script that emits one could approve calls the
// owner's settings would have asked about, or feed text into the session,
// so a mention — whole, or built in an obvious way from fragments (string
// concatenation, printf of the key, character escapes, base64) — is
// refused, and so is any of the words even in a comment: a trip holds only
// that proposal back, with its edits undone. This is a tripwire for the obvious case, not a
// proof about what a script does: human review is the control, and the
// owner still reads the script in review.
func hookScriptTripwire(data []byte) error {
	// Decode character escapes, then drop everything but letters and digits:
	// quoting, concatenation, and printf verbs sit between fragments, never
	// inside a field name.
	texts := []string{hookCollapse(hookEscape.ReplaceAllFunc(hookVerb.ReplaceAll(data, nil), func(m []byte) []byte {
		base, digits := 16, m[2:]
		if m[1] != 'x' && m[1] != 'u' {
			base, digits = 8, m[1:]
		}
		if n, err := strconv.ParseUint(string(digits), base, 32); err == nil && n < 128 {
			return []byte{byte(n)}
		}
		return m
	}))}
	for _, tok := range hookB64.FindAll(data, -1) {
		tok = bytes.TrimRight(tok, "=")
		for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			if dec, err := enc.DecodeString(string(tok)); err == nil {
				texts = append(texts, hookCollapse(dec))
			}
		}
	}
	for _, text := range texts {
		for _, field := range hookOutputFields {
			if strings.Contains(text, field) {
				return fmt.Errorf("its hook script names the harness hook output field %q; a learned hook may only block, by exiting 2", field)
			}
		}
	}
	return nil
}

// hookCollapse lowercases b and keeps only its letters and digits.
func hookCollapse(b []byte) string {
	var out []byte
	for _, c := range b {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			out = append(out, c)
		case c >= 'A' && c <= 'Z':
			out = append(out, c+'a'-'A')
		}
	}
	return string(out)
}

// hookCommand is how a settings file names a graduated script: by its live
// path, written from $HOME when it is under home, so one settings file works
// on machines whose home directories differ.
func (a *Applier) hookCommand(script string) string {
	if script == "" {
		return ""
	}
	// Quoted, so a directory with a space or a shell character in its name
	// stays one word of the command.
	quote := func(s string) string {
		if plainPath.MatchString(s) {
			return s
		}
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	if rel, err := filepath.Rel(review.Resolve(a.Home), script); a.Home != "" && err == nil && !strings.HasPrefix(rel, "..") {
		return `"$HOME"/` + quote(filepath.ToSlash(rel))
	}
	return quote(script)
}
