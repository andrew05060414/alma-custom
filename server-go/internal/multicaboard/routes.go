package multicaboard

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/router"
)

type obj = map[string]any

// Register adds Alma's board routes (docs/board.md) under group, card
// routes first, as /api/boards/cards/… is not a board called "cards".
func (s *Service) Register(r *router.Registry, group string) {
	route := func(method, path string, write bool, f func(ctx context.Context, snap *snapshot, req *http.Request, body []byte) (any, error)) {
		r.Handle(method, path, group, method != http.MethodGet, func(w http.ResponseWriter, req *http.Request, body []byte, over bool) error {
			v, err := func() (any, error) {
				if over {
					return nil, &Error{413, "too_large", "request entity too large"}
				}
				ctx, maxAge := req.Context(), shownFor
				if snap := s.snap.Load(); !write && snap != nil && s.now().Sub(snap.at) <= maxAge {
					return f(ctx, snap, req, body) // not behind a refresh that is running
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				if write {
					ctx, maxAge = context.WithoutCancel(ctx), freshFor // a closed window must not leave a card half moved
				}
				snap, err := s.get(ctx, maxAge)
				if err != nil {
					return nil, err
				}
				return f(ctx, snap, req, body)
			}()
			if write {
				s.changed("")
			}
			answer(w, req, v, err)
			return nil
		})
	}
	id := func(req *http.Request) string { return router.Param(req, "cardId") }
	// after answers a change with the card as it is now. A change that
	// failed half way is still shown, with why.
	after := func(ctx context.Context, key string, err error) (any, error) {
		var e *Error
		if errors.As(err, &e) {
			return nil, err
		}
		if rerr := s.refresh(ctx); rerr != nil {
			return nil, errors.Join(err, rerr)
		}
		c := s.snap.Load().cards[key]
		if c == nil {
			return nil, errors.Join(err, notFound("card"))
		}
		out := obj{"card": c}
		if err != nil {
			out["error"] = err.Error()
		}
		return out, nil
	}
	parse := func(body []byte, into any) error {
		if len(body) == 0 {
			return nil
		}
		if err := json.Unmarshal(body, into); err != nil {
			return &Error{400, "bad_json", err.Error()}
		}
		return nil
	}

	route("PATCH", "/api/boards/cards/:cardId", true, func(ctx context.Context, snap *snapshot, req *http.Request, body []byte) (any, error) {
		var p patch
		if err := parse(body, &p); err != nil {
			return nil, err
		}
		return after(ctx, id(req), s.update(ctx, snap, id(req), p))
	})
	route("DELETE", "/api/boards/cards/:cardId", true, func(ctx context.Context, snap *snapshot, req *http.Request, _ []byte) (any, error) {
		if err := s.drop(ctx, snap, id(req)); err != nil {
			return nil, err
		}
		return obj{"ok": true}, s.refresh(ctx)
	})
	route("POST", "/api/boards/cards/:cardId/run", true, func(ctx context.Context, snap *snapshot, req *http.Request, _ []byte) (any, error) {
		is := snap.byKey[id(req)]
		if is == nil {
			return nil, notFound("card")
		}
		return after(ctx, is.Identifier, s.start(ctx, is, nil))
	})
	route("POST", "/api/boards/cards/:cardId/send", true, func(ctx context.Context, snap *snapshot, req *http.Request, body []byte) (any, error) {
		var p struct{ Text string }
		if err := parse(body, &p); err != nil {
			return nil, err
		}
		return after(ctx, id(req), s.send(ctx, snap, id(req), p.Text))
	})
	route("GET", "/api/boards/cards/:cardId", false, func(_ context.Context, snap *snapshot, req *http.Request, _ []byte) (any, error) {
		c := snap.cards[id(req)]
		if c == nil {
			return nil, notFound("card")
		}
		full := *c
		full.History = []Event{{At: c.CreatedAt, Event: "created", To: "todo"}}
		return obj{"card": full, "board": snap.board(AllBoard, "Multica")}, nil
	})
	route("GET", "/api/boards/by-pane/:paneId", false, func(context.Context, *snapshot, *http.Request, []byte) (any, error) {
		return obj{"card": nil, "board": nil}, nil
	})
	route("GET", "/api/boards", false, func(_ context.Context, snap *snapshot, _ *http.Request, _ []byte) (any, error) {
		return obj{"boards": snap.boards()}, nil
	})
	find := func(snap *snapshot, req *http.Request) (Board, error) {
		want := router.Param(req, "boardId")
		for _, b := range snap.boards() {
			if b.ID == want || b.Name == want {
				return b, nil
			}
		}
		return Board{}, notFound("board")
	}
	route("GET", "/api/boards/:boardId", false, func(_ context.Context, snap *snapshot, req *http.Request, _ []byte) (any, error) {
		b, err := find(snap, req)
		if err != nil {
			return nil, err
		}
		return obj{"board": b, "cards": snap.cardsOf(b.ID)}, nil
	})
	route("POST", "/api/boards/:boardId/cards", true, func(ctx context.Context, snap *snapshot, req *http.Request, body []byte) (any, error) {
		b, err := find(snap, req)
		if err != nil {
			return nil, err
		}
		var p patch
		if err := parse(body, &p); err != nil {
			return nil, err
		}
		key, err := s.create(ctx, b.ID, p)
		if key == "" {
			return nil, err
		}
		return after(ctx, key, err)
	})

	// What Multica has its own page for, or no place for yet.
	no := func(method, path string) {
		route(method, path, false, func(context.Context, *snapshot, *http.Request, []byte) (any, error) {
			return nil, &Error{400, "multica_board", "这个看板接的是 Multica，这一步在 Multica 里做"}
		})
	}
	no("POST", "/api/boards")
	no("PATCH", "/api/boards/:boardId")
	no("DELETE", "/api/boards/:boardId")
	no("POST", "/api/boards/attachments")
	no("POST", "/api/boards/:boardId/gather")
	no("POST", "/api/boards/:boardId/issues/sync")
	no("GET", "/api/boards/:boardId/projects")
	no("POST", "/api/boards/:boardId/project/sync")
	no("POST", "/api/boards/cards/:cardId/issue")
	no("POST", "/api/boards/cards/:cardId/item")
	no("GET", "/api/boards/cards/:cardId/attachments/:attachmentId")
}

func answer(w http.ResponseWriter, r *http.Request, v any, err error) {
	status := http.StatusOK
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			log.Printf("[multica board] %v", err)
			e = &Error{http.StatusBadGateway, "multica", err.Error()}
		}
		status, v = e.Status, obj{"error": obj{"code": e.Code, "message": e.Message}}
	}
	b, _ := json.Marshal(v)
	httpx.Send(w, r, status, "application/json; charset=utf-8", b)
}

// Warm reads the workspace once, so the first look does not wait for it.
func (s *Service) Warm(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refresh(ctx)
}
