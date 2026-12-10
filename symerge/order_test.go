package symerge

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func TestMergeOrderSymmetric(t *testing.T) {
	bad := 0
	for seed := int64(0); seed < 20000; seed++ {
		rng := rand.New(rand.NewSource(seed))
		n := 3 + rng.Intn(5)
		var b []string
		for i := 0; i < n; i++ {
			b = append(b, fmt.Sprintf("b%d", i))
		}
		edit := func(tag string) []string {
			l := append([]string{}, b...)
			for e := rng.Intn(3); e > 0; e-- {
				switch rng.Intn(2) {
				case 0: // move
					i := rng.Intn(len(l))
					k := l[i]
					l = append(l[:i], l[i+1:]...)
					j := rng.Intn(len(l) + 1)
					l = append(l[:j], append([]string{k}, l[j:]...)...)
				case 1: // insert
					j := rng.Intn(len(l) + 1)
					l = append(l[:j], append([]string{fmt.Sprintf("%s%d%d", tag, rng.Intn(100), e)}, l[j:]...)...)
				}
			}
			return l
		}
		f, s := edit("x"), edit("y")
		r1 := mergeOrder(b, f, s, true, true)
		r2 := mergeOrder(b, s, f, true, true)
		if strings.Join(r1, ",") != strings.Join(r2, ",") {
			bad++
			if bad <= 3 {
				t.Logf("base %v\n  f %v\n  s %v\n  f,s -> %v\n  s,f -> %v", b, f, s, r1, r2)
			}
		}
		if len(r1) != len(map[string]bool(func() map[string]bool {
			m := map[string]bool{}
			for _, k := range r1 {
				m[k] = true
			}
			return m
		}())) {
			t.Fatalf("duplicate keys: %v", r1)
		}
	}
	if bad > 0 {
		t.Fatalf("%d of 20000 orderings depend on which side is first", bad)
	}
}
