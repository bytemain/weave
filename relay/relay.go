// Package relay is the live channel between devices that are online at the
// same time. It forwards opaque messages within a topic and stores nothing:
// the object store stays the only source of truth, and a device that misses
// a message loses nothing but a few seconds, because its next regular sync
// finds the same data.
package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Server is an http.Handler:
//
//	POST /pub/<topic>   body = one message
//	GET  /sub/<topic>   server-sent events, one base64 message per event
type Server struct {
	mu     sync.Mutex
	topics map[string]map[chan []byte]bool
}

func NewServer() *Server { return &Server{topics: map[string]map[chan []byte]bool{}} }

const maxMessage = 1 << 20

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/pub/"):
		msg, err := io.ReadAll(io.LimitReader(r.Body, maxMessage+1))
		if err != nil || len(msg) > maxMessage {
			http.Error(w, "message too large", http.StatusRequestEntityTooLarge)
			return
		}
		s.publish(strings.TrimPrefix(r.URL.Path, "/pub/"), msg)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sub/"):
		s.subscribe(w, r, strings.TrimPrefix(r.URL.Path, "/sub/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) publish(topic string, msg []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.topics[topic] {
		select {
		case ch <- msg:
		default: // a slow subscriber misses it and catches up by syncing
		}
	}
}

func (s *Server) subscribe(w http.ResponseWriter, r *http.Request, topic string) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := make(chan []byte, 64)
	s.mu.Lock()
	if s.topics[topic] == nil {
		s.topics[topic] = map[chan []byte]bool{}
	}
	s.topics[topic][ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.topics[topic], ch)
		if len(s.topics[topic]) == 0 {
			delete(s.topics, topic)
		}
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": ready\n\n")
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case msg := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", base64.StdEncoding.EncodeToString(msg))
		}
		fl.Flush()
	}
}

// Client talks to a Server.
type Client struct {
	URL   string // e.g. http://host:port
	Topic string
	HTTP  *http.Client
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) Publish(ctx context.Context, msg []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/pub/"+c.Topic, bytes.NewReader(msg))
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("relay: publish: %s", resp.Status)
	}
	return nil
}

// Subscribe delivers messages until ctx ends, reconnecting as needed. Each
// time the stream (re)connects it sends a nil message: the subscriber may
// have missed something and should sync once.
func (c *Client) Subscribe(ctx context.Context) <-chan []byte {
	out := make(chan []byte, 64)
	go func() {
		defer close(out)
		for ctx.Err() == nil {
			c.stream(ctx, out)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	return out
}

func (c *Client) stream(ctx context.Context, out chan<- []byte) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+"/sub/"+c.Topic, nil)
	if err != nil {
		return
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	send := func(msg []byte) {
		select {
		case out <- msg:
		case <-ctx.Done():
		}
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 2*maxMessage)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == ": ready":
			send(nil)
		case strings.HasPrefix(line, "data: "):
			if msg, err := base64.StdEncoding.DecodeString(line[6:]); err == nil {
				send(msg)
			}
		}
	}
}
