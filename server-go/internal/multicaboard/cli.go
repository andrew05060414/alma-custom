// Package multicaboard answers Alma's board routes (docs/board.md) from a
// Multica workspace: a card is a Multica issue, its column the issue's
// status, its chat the agent running it. Alma's own UI draws it unchanged.
//
// It reads and writes through the `multica` command the user is already
// signed in to, as Alma's issue sync does through `gh`: no token is kept here.
package multicaboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// Runner runs one multica command and returns its stdout.
type Runner func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// CLI is a Runner over the multica executable at path.
func CLI(path string) Runner {
	return func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		hideWindow(cmd)
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			if msg := strings.TrimSpace(errb.String()); msg != "" {
				return nil, errors.New("multica: " + msg)
			}
			return nil, errors.New("multica: " + err.Error())
		}
		return out.Bytes(), nil
	}
}

func (s *Service) json(ctx context.Context, into any, args ...string) error {
	out, err := s.run(ctx, "", append(args, "--output", "json")...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, into)
}
