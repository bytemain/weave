package core

import (
	"strings"
	"testing"

	"github.com/bytemain/weave/symerge"
)

const syDoc = `{"ID":"root","Type":"NodeDocument","Properties":{"id":"root"},"Children":[` +
	`{"ID":"a","Type":"NodeParagraph","Properties":{"id":"a"},"Children":[{"Type":"NodeText","Data":"one"}]},` +
	`{"ID":"b","Type":"NodeParagraph","Properties":{"id":"b"},"Children":[{"Type":"NodeText","Data":"two"}]}]}`

// Two devices edit different blocks of the same document while offline: the
// engine merges them into one document, with nothing set aside.
func TestDocumentBlocksMergeAcrossDevices(t *testing.T) {
	c := newCluster(t, 3)
	for _, d := range c.devs {
		d.Mergers = Mergers{Content: map[string]ContentMerger{".sy": symerge.Merge}}
	}
	c.wts[0].Files["n/doc.sy"] = []byte(syDoc)
	c.settle()
	c.wts[0].Files["n/doc.sy"] = []byte(strings.Replace(syDoc, `"one"`, `"ONE"`, 1))
	c.wts[1].Files["n/doc.sy"] = []byte(strings.Replace(syDoc, `"two"`, `"TWO"`, 1))
	c.wts[2].Files["n/doc.sy"] = []byte(strings.Replace(syDoc, `]}]}`, `]},{"ID":"c","Type":"NodeParagraph","Properties":{"id":"c"}}]}`, 1))
	losers := 0
	for i := range c.devs {
		losers += len(c.sync(i).Losers)
	}
	c.settle()
	c.assertConverged()
	got := string(c.wts[0].Files["n/doc.sy"])
	for _, want := range []string{`"ONE"`, `"TWO"`, `"id":"c"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("merged document lacks %s:\n%s", want, got)
		}
	}
	if losers != 0 {
		t.Fatalf("%d versions set aside in a clean merge", losers)
	}
}
