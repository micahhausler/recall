package learn

import (
	"math"

	"github.com/micahhausler/recall/internal/tokens"
)

// jaccard is how much two token sets overlap, 0 to 1.
func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for t := range a {
		if b[t] {
			shared++
		}
	}
	return float64(shared) / float64(len(a)+len(b)-shared)
}

// similarity is how alike two sentences are by their words, 0 to 1.
func similarity(a, b string) float64 {
	return jaccard(tokens.Set(a), tokens.Set(b))
}

// rarity weighs each word by how rare it is across a set of texts, so two
// sentences that share an unusual word ("zsh", a file name) count as more
// alike than two that share only common ones ("owner", "file").
type rarity struct {
	texts float64
	seen  map[string]int
}

func newRarity(texts []map[string]bool) rarity {
	r := rarity{texts: float64(len(texts)), seen: map[string]int{}}
	for _, t := range texts {
		for w := range t {
			r.seen[w]++
		}
	}
	return r
}

func (r rarity) weight(word string) float64 {
	seen := r.seen[word]
	if seen == 0 {
		seen = 1
	}
	return math.Log(1 + r.texts/float64(seen))
}

// similarity is the weighted overlap of two token sets, 0 to 1: the weight
// of the words they share over the weight of all their words.
func (r rarity) similarity(a, b map[string]bool) float64 {
	var shared, all float64
	for w := range a {
		if b[w] {
			shared += r.weight(w)
		}
		all += r.weight(w)
	}
	for w := range b {
		if !a[w] {
			all += r.weight(w)
		}
	}
	if all == 0 {
		return 0
	}
	return shared / all
}
