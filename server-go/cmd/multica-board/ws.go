package main

import (
	"bufio"
	"encoding/binary"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// hub is the clients' /ws/threads connections: each is Alma's own, passed
// through, with board_changed put in between Alma's messages.
type hub struct {
	mu    sync.Mutex
	conns map[*conn]bool
}

type conn struct {
	mu      sync.Mutex // one writer to the client at a time
	c       net.Conn
	open    bool // Alma is between the frames of one message
	pending bool // a board_changed waits for that message to end
}

func (h *hub) any() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns) > 0
}

func (h *hub) changed(string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.conns {
		go c.notify()
	}
}

var changedFrame = func() []byte {
	msg := `{"type":"board_changed","data":{}}`
	return append([]byte{0x81, byte(len(msg))}, msg...) // a whole text message, under 126 bytes
}()

func (c *conn) notify() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open {
		c.pending = true
		return
	}
	c.write(changedFrame)
}

func (c *conn) write(b []byte) error {
	c.c.SetWriteDeadline(time.Now().Add(30 * time.Second)) // a client gone quiet must not hold the hub
	_, err := c.c.Write(b)
	return err
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request, up *url.URL) {
	server, err := net.DialTimeout("tcp", up.Host, 5*time.Second)
	if err != nil {
		http.Error(w, "alma: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer server.Close()
	out := r.Clone(r.Context())
	sameOrigin(out.Header, r.Host, up)
	out.Host = up.Host
	if err := out.Write(server); err != nil {
		http.Error(w, "alma: "+err.Error(), http.StatusBadGateway)
		return
	}
	from := bufio.NewReader(server)
	res, err := http.ReadResponse(from, out)
	if err != nil {
		http.Error(w, "alma: "+err.Error(), http.StatusBadGateway)
		return
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		defer res.Body.Close()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
		return
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		log.Printf("ws: %v", err)
		return
	}
	defer client.Close()
	if err := res.Write(client); err != nil {
		return
	}
	c := &conn{c: client}
	h.mu.Lock()
	h.conns[c] = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.conns, c)
		h.mu.Unlock()
	}()
	go func() {
		io.Copy(server, buf) // buf holds what came right behind the handshake
		server.Close()
	}()
	c.pump(from)
}

// pump passes Alma's frames on, one at a time, so that ours never lands
// inside a frame or a fragmented message.
func (c *conn) pump(from *bufio.Reader) {
	for {
		head := make([]byte, 2, 14)
		if _, err := io.ReadFull(from, head); err != nil {
			return
		}
		size := uint64(head[1] & 0x7f)
		switch size {
		case 126:
			head = head[:4]
		case 127:
			head = head[:10]
		}
		if _, err := io.ReadFull(from, head[2:]); err != nil {
			return
		}
		switch size {
		case 126:
			size = uint64(binary.BigEndian.Uint16(head[2:]))
		case 127:
			size = binary.BigEndian.Uint64(head[2:])
		}
		if size > 1<<30 {
			return
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(from, body); err != nil {
			return
		}
		c.mu.Lock()
		err := c.write(append(head, body...))
		if op := head[0] & 0x0f; op < 8 { // control frames may sit inside a message
			c.open = head[0]&0x80 == 0
		}
		if err == nil && !c.open && c.pending {
			c.pending = false
			err = c.write(changedFrame)
		}
		c.mu.Unlock()
		if err != nil {
			return
		}
	}
}
