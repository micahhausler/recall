// Package tokens turns a sentence into the set of words two sentences about
// the same thing share.
package tokens

import (
	"strings"
	"unicode"
)

// stopwords carry no meaning for matching two sentences about the same
// thing.
var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true,
	"but": true, "by": true, "for": true, "from": true, "has": true, "have": true, "in": true,
	"into": true, "is": true, "it": true, "its": true, "of": true, "on": true, "or": true,
	"so": true, "than": true, "that": true, "the": true, "their": true, "then": true,
	"there": true, "these": true, "this": true, "to": true, "was": true, "were": true,
	"when": true, "which": true, "who": true, "will": true, "with": true,
}

// Set is the set of meaningful words in text: lowercased, punctuation
// dropped, stopwords removed, and common English endings stripped so
// "pushes", "pushed", and "pushing" all match "push".
func Set(text string) map[string]bool {
	set := map[string]bool{}
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, w := range words {
		if stopwords[w] {
			continue
		}
		if w = stem(w); w != "" {
			set[w] = true
		}
	}
	return set
}

// stem strips one common ending from a word long enough to survive it.
func stem(w string) string {
	if len(w) <= 4 {
		return w
	}
	for _, suffix := range []string{"ing", "ed", "es", "s"} {
		if rest, ok := strings.CutSuffix(w, suffix); ok && len(rest) >= 3 {
			return rest
		}
	}
	return w
}
