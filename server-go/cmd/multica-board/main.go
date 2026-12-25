// Command multica-board puts a Multica workspace on the Board page of an
// Alma that is already running, without touching it: it passes everything
// through to that Alma except the board routes, which it answers itself.
//
//	multica-board -web https://multica.example/workspace -default "Squad"
//
// then open http://127.0.0.1:23101. Stop it and nothing is left behind.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/multicaboard"
	"github.com/yetone/alma/server-go/internal/originguard"
	"github.com/yetone/alma/server-go/internal/router"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:23101", "where to serve")
	alma := flag.String("alma", "http://127.0.0.1:23001", "the running Alma")
	cli := flag.String("multica", "multica", "the multica command, signed in")
	web := flag.String("web", "", "the workspace's address, for a card's link")
	def := flag.String("default", "", "who gets a started card nobody has (agent or squad)")
	readonly := flag.Bool("readonly", false, "refuse every change")
	flag.Parse()

	up, err := url.Parse(*alma)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	h := &hub{conns: map[*conn]bool{}}
	svc := multicaboard.New(multicaboard.Options{Run: multicaboard.CLI(*cli), Default: *def, WebURL: *web, Changed: h.changed})
	go func() {
		t := time.Now()
		if err := svc.Warm(ctx); err != nil {
			log.Printf("multica: %v", err)
			return
		}
		log.Printf("multica read in %s", time.Since(t).Round(time.Millisecond))
	}()
	go svc.Watch(ctx, 20*time.Second, h.any)

	srv := &http.Server{Addr: *listen, Handler: handler(svc, h, up, *readonly)}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Printf("board on http://%s, the rest from %s", *listen, up)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func handler(svc *multicaboard.Service, h *hub, up *url.URL, readonly bool) http.Handler {
	routes := router.New("")
	svc.Register(routes, "herdr")
	proxy := &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(up)
		sameOrigin(p.Out.Header, p.In.Host, up)
	}, FlushInterval: -1}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if originguard.Refuse(w, r) { // as Alma does: a web page may not hand out work
			return
		}
		if r.URL.Path == "/api/boards" || strings.HasPrefix(r.URL.Path, "/api/boards/") {
			route := routes.Lookup(r)
			switch {
			case r.Method == http.MethodOptions:
				httpx.Send(w, r, http.StatusNoContent, "", nil)
			case readonly && r.Method != http.MethodGet:
				httpx.Send(w, r, http.StatusForbidden, "application/json; charset=utf-8",
					[]byte(`{"error":{"code":"readonly","message":"只读模式，不改 Multica"}}`))
			case route == nil:
				http.NotFound(w, r)
			default:
				var body []byte
				var over bool
				if route.WantBody {
					var err error
					if body, over, err = httpx.ReadBody(r, httpx.BodyLimit); err != nil {
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
				}
				if err := route.Handler(w, r, body, over); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}
			return
		}
		if r.URL.Path == "/ws/threads" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			h.serve(w, r, up)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// sameOrigin keeps a page of ours same-origin for Alma, and any other
// page's Origin as it is: Alma's own check still turns those away.
func sameOrigin(h http.Header, host string, up *url.URL) {
	if h.Get("Origin") == "http://"+host {
		h.Set("Origin", up.Scheme+"://"+up.Host)
	}
}
