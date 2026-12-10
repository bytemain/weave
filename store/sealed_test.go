package store

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSealed(t *testing.T) {
	raw := NewMem()
	a, err := OpenSealed(raw, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("the diary entry nobody else may read")
	if err := a.Put("o/ab/abcdef", secret); err != nil {
		t.Fatal(err)
	}
	if err := a.Put("heads/phone/0001-abc", []byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	// Nothing readable reaches the provider.
	keys, _ := raw.List("")
	for _, k := range keys {
		v, _ := raw.Get(k)
		if bytes.Contains(v, []byte("diary")) || strings.Contains(k, "abcdef") {
			t.Fatalf("plaintext visible in %s", k)
		}
	}
	// A second device with the passphrase reads it; the same write is
	// byte-identical (idempotent).
	b, err := OpenSealed(raw, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get("o/ab/abcdef"); err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("got %q, %v", got, err)
	}
	before, _ := raw.Get(a.name("o/ab/abcdef"))
	b.Put("o/ab/abcdef", secret)
	after, _ := raw.Get(a.name("o/ab/abcdef"))
	if !bytes.Equal(before, after) {
		t.Fatal("re-sealing the same object changed its bytes")
	}
	if heads, _ := b.List("heads/"); len(heads) != 1 || heads[0] != "heads/phone/0001-abc" {
		t.Fatalf("heads = %v", heads)
	}
	if _, err := OpenSealed(raw, "wrong"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	// A provider that swaps two objects is caught.
	a.Put("o/cd/cdcdcd", []byte("other"))
	x, _ := raw.Get(a.name("o/cd/cdcdcd"))
	raw.Put(a.name("o/ab/abcdef"), x)
	if _, err := b.Get("o/ab/abcdef"); err == nil {
		t.Fatal("swapped object was accepted")
	}
}
