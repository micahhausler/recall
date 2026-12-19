package learn

import "testing"

// A quote that holds the owner's own ellipsis is found whole.
func TestOwnerTypedQuoteWithOwnersEllipsis(t *testing.T) {
	cases := []struct{ name, prompt, quote string }{
		{"dots, short head", "hmm... that is not right, use the other approach", "hmm... that is not right, use the other approach"},
		{"dots, short tail", "never push without asking me first... ever", "never push without asking me first... ever"},
		{"ellipsis character, short head", "no… never push without asking me first", "no… never push without asking me first"},
		{"ellipsis character, long sides", "please stop doing that… always run the tests first", "please stop doing that… always run the tests first"},
		{"ellipsis character typed, dots quoted", "no… never push without asking me first", "no... never push without asking me first"},
		{"one side of the owner's ellipsis", "please stop doing that… always run the tests first", "always run the tests first"},
	}
	for _, c := range cases {
		if !ownerTyped(c.quote, []string{normalizeQuote(c.prompt)}) {
			t.Errorf("%s: ownerTyped(%q) = false for the prompt %q", c.name, c.quote, c.prompt)
		}
	}
	// An ellipsis the model put in still needs three words a side.
	if ownerTyped("can you ... it", []string{normalizeQuote("can you please look at it")}) {
		t.Error("two short pieces around a model's ellipsis count as the owner's words")
	}
}
