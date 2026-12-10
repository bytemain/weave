package relay

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublishReachesSubscribers(t *testing.T) {
	srv := httptest.NewServer(NewServer())
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Client{URL: srv.URL, Topic: "repo1"}
	b := &Client{URL: srv.URL, Topic: "repo1"}
	other := &Client{URL: srv.URL, Topic: "repo2"}
	subA, subB, subO := a.Subscribe(ctx), b.Subscribe(ctx), other.Subscribe(ctx)
	recv := func(ch <-chan []byte) []byte {
		select {
		case m := <-ch:
			return m
		case <-time.After(3 * time.Second):
			t.Fatal("timeout")
			return nil
		}
	}
	for _, ch := range []<-chan []byte{subA, subB, subO} {
		if m := recv(ch); m != nil {
			t.Fatalf("expected the connect signal, got %q", m)
		}
	}
	if err := a.Publish(ctx, []byte("hello\nworld")); err != nil {
		t.Fatal(err)
	}
	if got := string(recv(subA)); got != "hello\nworld" {
		t.Fatalf("a got %q", got)
	}
	if got := string(recv(subB)); got != "hello\nworld" {
		t.Fatalf("b got %q", got)
	}
	select {
	case m := <-subO:
		t.Fatalf("other topic received %q", m)
	case <-time.After(100 * time.Millisecond):
	}
}
