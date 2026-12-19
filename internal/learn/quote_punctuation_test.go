package learn

import "testing"

// Punctuation outside ASCII ends a word, as a comma does.
func TestOwnerTypedQuoteBesideTypographicPunctuation(t *testing.T) {
	cases := []struct{ name, prompt, quote string }{
		{"em dash before", "that is wrong—never push without asking", "never push without asking"},
		{"em dash after", "never push without asking—that is the rule", "never push without asking"},
		{"en dash before", "two things–always run the tests first", "always run the tests first"},
		{"ellipsis character after", "always run the tests first… please", "always run the tests first"},
		{"guillemets", "«always run the tests first»", "always run the tests first"},
		{"bullet", "•always run the tests first", "always run the tests first"},
		{"fullwidth comma", "always run the tests first，then push", "always run the tests first"},
	}
	for _, c := range cases {
		if !ownerTyped(c.quote, []string{normalizeQuote(c.prompt)}) {
			t.Errorf("%s: ownerTyped(%q) = false though the owner typed it in %q", c.name, c.quote, c.prompt)
		}
	}
	// A letter outside ASCII still continues a word.
	for _, c := range []struct{ prompt, quote string }{
		{"the naïveté of it all here", "veté of it all"},
		{"we met at the café society meeting", "we met at the caf"},
		{"über alles in the world", "ber alles in the"},
	} {
		if ownerTyped(c.quote, []string{normalizeQuote(c.prompt)}) {
			t.Errorf("ownerTyped(%q) = true inside a word of %q", c.quote, c.prompt)
		}
	}
}
