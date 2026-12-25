package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/multicaboard"
)

func start(t *testing.T, alma http.Handler, readonly bool) (*hub, string) {
	t.Helper()
	up := httptest.NewServer(alma)
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	h := &hub{conns: map[*conn]bool{}}
	svc := multicaboard.New(multicaboard.Options{Changed: h.changed, Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if args[1] == "list" && args[0] == "issue" {
			return []byte(`{"issues":[]}`), nil
		}
		return []byte(`[]`), nil
	}})
	us := httptest.NewServer(handler(svc, h, u, readonly))
	t.Cleanup(us.Close)
	return h, us.URL
}

func TestOnlyBoardsAreOurs(t *testing.T) {
	_, us := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "alma "+r.URL.Path+" "+r.Header.Get("Origin"))
	}), true)
	get := func(method, path, origin string) (int, string) {
		req, _ := http.NewRequest(method, us+path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if _, b := get("GET", "/api/threads", ""); b != "alma /api/threads " {
		t.Error(b)
	}
	if _, b := get("POST", "/api/threads", us); !strings.HasPrefix(b, "alma /api/threads http://127.0.0.1:") || strings.Contains(b, us) {
		t.Error(b)
	}
	if _, b := get("GET", "/api/boards", ""); !strings.Contains(b, `"name":"Multica"`) {
		t.Error(b)
	}
	if c, _ := get("PATCH", "/api/boards/cards/PX-1", us); c != 403 {
		t.Errorf("readonly: %d", c)
	}
	if c, _ := get("POST", "/api/threads", "https://evil.example"); c != 403 {
		t.Errorf("another page: %d", c)
	}
}

// A board_changed waits for a message Alma sends in pieces.
func TestNoticeBetweenMessages(t *testing.T) {
	step := make(chan bool)
	h, us := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		c.Write([]byte{0x01, 2, 'a', 'b'}) // first piece
		<-step
		c.Write([]byte{0x80, 1, 'c'}) // last piece
		b := make([]byte, 4)
		io.ReadFull(buf, b)
		c.Write(append([]byte{0x81, 4}, b...))
		<-step
	}), false)
	c, err := net.Dial("tcp", strings.TrimPrefix(us, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(c, "GET /ws/threads HTTP/1.1\r\nHost: "+strings.TrimPrefix(us, "http://")+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	in := bufio.NewReader(c)
	if res, err := http.ReadResponse(in, nil); err != nil || res.StatusCode != 101 {
		t.Fatal(res, err)
	}
	next := func() string {
		b := make([]byte, 2)
		if _, err := io.ReadFull(in, b); err != nil {
			t.Fatal(err)
		}
		p := make([]byte, b[1])
		io.ReadFull(in, p)
		return string(p)
	}
	if s := next(); s != "ab" {
		t.Fatal(s)
	}
	h.mu.Lock()
	for x := range h.conns {
		x.notify()
	}
	h.mu.Unlock()
	step <- true
	if a, b := next(), next(); a != "c" || !strings.Contains(b, "board_changed") {
		t.Fatal(a, b)
	}
	io.WriteString(c, "ping") // the client's own bytes reach Alma as they are
	if s := next(); s != "ping" {
		t.Fatal(s)
	}
	step <- true
}
