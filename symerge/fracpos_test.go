package symerge

import (
	"math/rand"
	"sort"
	"testing"
)

func TestBetween(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	keys := []string{between("", "")}
	for i := 0; i < 5000; i++ {
		// Insert at a random gap, biased to the ends and to one hot spot,
		// the patterns that exhaust naive schemes.
		var j int
		switch rng.Intn(4) {
		case 0:
			j = 0
		case 1:
			j = len(keys)
		case 2:
			j = len(keys) / 2
		default:
			j = rng.Intn(len(keys) + 1)
		}
		lo, hi := "", ""
		if j > 0 {
			lo = keys[j-1]
		}
		if j < len(keys) {
			hi = keys[j]
		}
		k := between(lo, hi)
		if (lo != "" && k <= lo) || (hi != "" && k >= hi) || k[len(k)-1] == '0' {
			t.Fatalf("between(%q,%q) = %q", lo, hi, k)
		}
		keys = append(keys[:j:j], append([]string{k}, keys[j:]...)...)
	}
	if !sort.StringsAreSorted(keys) {
		t.Fatal("keys not sorted")
	}
	max := 0
	for _, k := range keys {
		if len(k) > max {
			max = len(k)
		}
	}
	t.Logf("5000 inserts, longest key %d bytes", max)
}
