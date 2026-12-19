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

// stem strips one common ending, then a final silent e, so "file", "files",
// "filed", and "filing" share "file", and "rebase" and "rebased" share
// "rebas". It follows step 1 and step 5a of Porter's stemmer, on ASCII
// letters only.
func stem(w string) string {
	if len(w) <= 2 || !ascii(w) {
		return w
	}
	switch {
	case strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "ies"):
		w = w[:len(w)-2]
	case strings.HasSuffix(w, "ss"), strings.HasSuffix(w, "us"), strings.HasSuffix(w, "is"):
	case strings.HasSuffix(w, "s") && len(w) > 3:
		w = w[:len(w)-1]
	}
	for _, suffix := range []string{"ing", "ed"} {
		rest, ok := strings.CutSuffix(w, suffix)
		if ok && suffix == "ed" && strings.HasSuffix(rest, "e") {
			if measure(rest[:len(rest)-1]) > 0 {
				w = rest + "e" // agreed: agree
			}
			break
		}
		if !ok || !hasVowel(rest) || len(rest) < 2 {
			continue
		}
		w = rest
		n := len(w)
		switch {
		case strings.HasSuffix(w, "at"), strings.HasSuffix(w, "bl"), strings.HasSuffix(w, "iz"):
			w += "e"
		case n >= 4 && w[n-1] == w[n-2] && consonant(w, n-1) && !strings.ContainsRune("lsz", rune(w[n-1])):
			w = w[:n-1]
		case measure(w) == 1 && cvc(w):
			w += "e"
		}
		break
	}
	if rest, ok := strings.CutSuffix(w, "e"); ok {
		if m := measure(rest); m > 1 || m == 1 && !cvc(rest) {
			w = rest
		}
	}
	return w
}

func ascii(w string) bool {
	for i := 0; i < len(w); i++ {
		if w[i] < 'a' || w[i] > 'z' {
			return false
		}
	}
	return true
}

// consonant reports whether w[i] is a consonant; y after a consonant is a
// vowel.
func consonant(w string, i int) bool {
	switch w[i] {
	case 'a', 'e', 'i', 'o', 'u':
		return false
	case 'y':
		return i == 0 || !consonant(w, i-1)
	}
	return true
}

func hasVowel(w string) bool {
	for i := range len(w) {
		if !consonant(w, i) {
			return true
		}
	}
	return false
}

// measure is Porter's m: the number of vowel-consonant runs in w.
func measure(w string) int {
	m, vowel := 0, false
	for i := range len(w) {
		if !consonant(w, i) {
			vowel = true
		} else if vowel {
			m++
			vowel = false
		}
	}
	return m
}

// cvc reports whether w ends consonant, vowel, consonant, the last not w,
// x, or y, as in "fil" or "hop".
func cvc(w string) bool {
	n := len(w)
	return n >= 3 && consonant(w, n-3) && !consonant(w, n-2) && consonant(w, n-1) && !strings.ContainsRune("wxy", rune(w[n-1]))
}
