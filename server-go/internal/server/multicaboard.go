package server

// The Board page over Multica (internal/multicaboard) instead of
// boards.json. On with ALMA_MULTICA_BOARD=1; without it nothing here runs
// and boards are as upstream has them.

import (
	"cmp"
	"context"
	"log"
	"os"
	"time"

	"github.com/yetone/alma/server-go/internal/herdr"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/multicaboard"
	"github.com/yetone/alma/server-go/internal/router"
)

func multicaBoardOn() bool { return os.Getenv("ALMA_MULTICA_BOARD") == "1" }

func (s *Server) multicaBoardRegister(r *router.Registry) bool {
	if !multicaBoardOn() {
		return false
	}
	svc := multicaboard.New(multicaboard.Options{
		Run:     multicaboard.CLI(cmp.Or(os.Getenv("ALMA_MULTICA_CLI"), "multica")),
		Default: os.Getenv("ALMA_MULTICA_DEFAULT"),
		WebURL:  os.Getenv("ALMA_MULTICA_WEB"),
		Changed: func(string) {
			if s.Threads == nil {
				return
			}
			if err := s.Threads.Broadcast(context.Background(), "board_changed", jsonx.NewObject(), nil); err != nil {
				log.Printf("[multica board] broadcast %v", err)
			}
		},
	})
	svc.Register(r, herdr.Group)
	go svc.Watch(context.Background(), 20*time.Second, func() bool { return true })
	return true
}
