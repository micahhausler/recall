package config

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
)

// removedEncryptKey matches the leaf keys of the removed client-side
// encryption feature by segment, so the error below is recall's only word
// on them.
func removedEncryptKey(key string) bool {
	ks := strings.Split(key, ".")
	return len(ks) >= 2 && ks[0] == "store" && ks[1] == "encrypt"
}

// removedKey is a key recall dropped, the release that dropped it, and
// the text that replaces it.
type removedKey struct {
	pattern string // dotted, * matches one segment; matches the key or a table above it
	since   string // the release that removed or renamed it, like 0.5.0
	text    string
	// forValue, when set, builds the text from the key's value.
	forValue func(v any) string
	// to is the key's new name when a release renamed it.
	to string
}

// removedKeys holds a row for each key a release removed or renamed.
var removedKeys = []removedKey{
	{pattern: "learn.ledger", since: "0.5.0", text: "the rule ledger is always ~/.local/state/recall/ledger.json; move a ledger kept elsewhere there and delete the key"},
	{pattern: "learn.candidates", since: "0.5.0", text: "the candidate ledger is always ~/.local/state/recall/learn/candidates.json; move one kept elsewhere there and delete the key"},
	{pattern: "recur.prefix", since: "0.5.0", forValue: func(v any) string {
		p, _ := v.(string)
		return recurPrefixCleanup(p, runtime.GOOS)
	}},
	{pattern: "archive-chats.price_per_gb", since: "0.5.0", text: "the estimate always uses S3 Standard's $0.023/GB-month; delete the key"},
	{pattern: "learn.require_owner_evidence", since: "0.5.0", text: "the owner-evidence check is always on; delete the key"},
	{pattern: "learn.window_days", since: "0.5.0", text: "pass recall propose --window, like --window 365d or --window all; delete the key"},
	{pattern: "archive-chats.lookback", since: "0.5.0", text: "each archive run checks 4 weeks; pass recall archive --lookback N for more, and delete the key"},
	{pattern: "store.s3.retention_days", since: "0.5.0", text: "recall sets no lifecycle rule; delete the key"},
	{pattern: "hooks", since: "0.5.0", text: "the session-end hook is gone, and the recall sync timer runs the loop on every harness; recall init installs it, and recall config doctor deletes each [hooks] key"},
	{pattern: "extensions.archive-chats", since: "0.5.0", text: "the archive-chats skill is gone, and recall sync keeps the archive current; delete the key"},
	renamedKey("learn.map_model", "learn.observe_model", "0.5.0"),
	renamedKey("learn.map_effort", "learn.observe_effort", "0.5.0"),
	renamedKey("learn.map_workers", "learn.observe_workers", "0.5.0"),
	renamedKey("learn.reduce_model", "learn.propose_model", "0.5.0"),
	renamedKey("learn.reduce_effort", "learn.propose_effort", "0.5.0"),
	{pattern: "store.s3.bucket_prefix", since: "0.5.0", text: "set the full name in store.s3.bucket, like recall config set store.s3.bucket chat-archive-<account id>-<region>-an, and delete the key"},
}

// renamedKey is a row for old, which release since renamed to now.
func renamedKey(old, now, since string) removedKey {
	return removedKey{pattern: old, since: since, to: now, forValue: func(v any) string {
		value := "<value>"
		switch v := v.(type) {
		case string:
			if plainValue.MatchString(v) {
				value = v
			}
		case int64, float64, bool:
			value = fmt.Sprint(v)
		}
		return "recall config set " + now + " " + value + ", and delete the key"
	}}
}

// plainValue is a string the shell and config set take unquoted.
var plainValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]*$`)

// recurPrefixCleanup says how to remove the jobs an old custom prefix installed.
func recurPrefixCleanup(prefix, goos string) string {
	s := "the scheduler marker is fixed at " + RecurPrefix + "; delete the key"
	switch {
	case prefix == "" || prefix == RecurPrefix:
		return s
	case !SchedulerName.MatchString(prefix):
		return s + "; recall refused this prefix, so it never installed a job"
	case strings.HasPrefix(RecurPrefix+".", prefix+".") || strings.HasPrefix(prefix+".", RecurPrefix+"."):
		return s + "; this prefix overlaps " + RecurPrefix + ", so a pattern for its jobs would match recall's own, and its jobs need removing by hand"
	}
	s += ", then remove the jobs marked " + prefix + " before running recall config doctor"
	if goos == "darwin" {
		return s + `: for f in ~/Library/LaunchAgents/` + prefix + `.*.plist; do launchctl bootout gui/$(id -u) "$f"; rm "$f"; done`
	}
	return s + `: b=$(mktemp) && crontab -l > "$b" && awk -v p='` + prefix + `' '` + cronBlockDrop + `' "$b" > "$b.new" && crontab "$b.new" && echo "old crontab: $b"`
}

// cronBlockDrop is awk that drops each BEGIN to END block marked p and
// keeps a BEGIN with no END, and the lines after it.
const cronBlockDrop = `$0 == "# BEGIN recall-recur " p || index($0, "# BEGIN recall-recur " p " ") == 1 { printf "%s", buf; buf = $0 "\n"; n = 1; next } ` +
	`n && $0 == "# END recall-recur " p { buf = ""; n = 0; next } n { buf = buf $0 "\n"; next } { print } END { printf "%s", buf }`

// removedNote opens the warning or error for a removed or renamed key.
func removedNote(key, to, since string) string {
	if to != "" {
		return fmt.Sprintf("%q was renamed to %q in v%s", key, to, since)
	}
	return fmt.Sprintf("%q was removed in v%s", key, since)
}

// removedRow is the removedKeys row that matches key or a table above it.
func removedRow(key string) (removedKey, bool) {
	ks := strings.Split(key, ".")
	for _, r := range removedKeys {
		ps := strings.Split(r.pattern, ".")
		if len(ps) <= len(ks) && matches(r.pattern, strings.Join(ks[:len(ps)], ".")) {
			return r, true
		}
	}
	return removedKey{}, false
}

// renamedTo is key's new name when r renamed key itself, or "".
func (r removedKey) renamedTo(key string) string {
	if r.pattern == key {
		return r.to
	}
	return ""
}

// replacementFor is r's text for a key set to v.
func (r removedKey) replacementFor(v any) string {
	if r.forValue != nil {
		return r.forValue(v)
	}
	return r.text
}

// removed reports whether a removedKeys row matches key or a table above it.
func removed(key string) bool {
	_, ok := removedRow(key)
	return ok
}
