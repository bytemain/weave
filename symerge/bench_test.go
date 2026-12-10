package symerge

import (
	"math/rand"
	"sort"
	"testing"
)

// BenchmarkMerge merges two independently edited versions of each guide
// document. One iteration is one pass over all of them.
func BenchmarkMerge(b *testing.B) {
	fx := fixtures(b)
	var names []string
	for n := range fx {
		names = append(names, n)
	}
	sort.Strings(names)
	type tc struct{ base, x, y []byte }
	var cases []tc
	total := 0
	rng := rand.New(rand.NewSource(1))
	for _, n := range names {
		x, _, _ := mutate(b, rng, fx[n], "x")
		y, _, _ := mutate(b, rng, fx[n], "y")
		cases = append(cases, tc{fx[n], x, y})
		total += len(fx[n])
	}
	b.SetBytes(int64(total))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, c := range cases {
			if _, _, ok := Merge(c.base, c.x, c.y); !ok {
				b.Fatal("merge failed")
			}
		}
	}
	b.ReportMetric(float64(len(cases)), "docs/op")
}
