package multicaboard

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func itoa(n int) string { return strconv.Itoa(n) }

// Error is an answer of the routes: {error:{code,message}}.
type Error struct {
	Status        int
	Code, Message string
}

func (e *Error) Error() string { return e.Message }

func notFound(what string) error { return &Error{404, "not_found", "no such " + what} }

// takeName splits "@Chariot fix the door" into who it names and the rest.
// A leading @word that is nobody here is an error: the work would go to
// someone else without a word.
func (s *Service) takeName(t string) (*who, string, error) {
	t = strings.TrimSpace(t)
	rest, ok := strings.CutPrefix(t, "@")
	if !ok {
		return nil, t, nil
	}
	name, rest, _ := strings.Cut(rest, " ")
	w := s.find(name)
	if w == nil {
		return nil, t, &Error{400, "no_such_agent", "Multica 里找不到（或不止一个）叫「" + name + "」的"}
	}
	return w, strings.TrimSpace(rest), nil
}

func (s *Service) do(ctx context.Context, args ...string) error {
	_, err := s.run(ctx, "", append(args, "--output", "json")...)
	return err
}

func (s *Service) activeRuns(ctx context.Context, key string) ([]run, error) {
	var rs, out []run
	if err := s.json(ctx, &rs, "issue", "runs", key, "--active"); err != nil {
		return nil, err
	}
	for _, r := range rs {
		if r.active() {
			out = append(out, r)
		}
	}
	return out, nil
}

// start gives the issue to someone and has them begin. Multica starts a
// run when an issue not parked in backlog gets a new assignee, or when an
// assigned one leaves backlog; so an assigned issue that sits idle outside
// backlog goes through it.
func (s *Service) start(ctx context.Context, is *issue, to *who) error {
	key := is.Identifier
	if to == nil && is.AssigneeID == "" {
		if to = s.find(s.def); to == nil {
			return &Error{400, "no_assignee", "还没派给谁：在标题前面写 @名字"}
		}
	}
	if to != nil && to.ID != is.AssigneeID {
		if is.Status != "in_progress" {
			if err := s.do(ctx, "issue", "status", key, "in_progress", "--no-start"); err != nil {
				return err
			}
		}
		return s.do(ctx, "issue", "assign", key, "--to-id", to.ID)
	}
	active, err := s.activeRuns(ctx, key)
	if err != nil {
		return err
	}
	if len(active) > 0 {
		return s.do(ctx, "issue", "status", key, "in_progress", "--no-start")
	}
	if is.Status != "backlog" {
		if err := s.do(ctx, "issue", "status", key, "backlog", "--no-start"); err != nil {
			return err
		}
	}
	return s.do(ctx, "issue", "status", key, "in_progress")
}

// stop interrupts whoever is at work on the issue.
func (s *Service) stop(ctx context.Context, key string) error {
	active, err := s.activeRuns(ctx, key)
	if err != nil {
		return err
	}
	for _, r := range active {
		if err := s.do(ctx, "issue", "cancel-task", r.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) move(ctx context.Context, is *issue, column string, to *who) error {
	key := is.Identifier
	switch column {
	case "doing":
		return s.start(ctx, is, to)
	case "todo": // taken back: nobody works on it, and nobody picks it up
		if err := s.stop(ctx, key); err != nil {
			return err
		}
		return s.do(ctx, "issue", "status", key, "backlog", "--no-start")
	case "review":
		return s.do(ctx, "issue", "status", key, "in_review", "--no-start")
	case "done":
		return s.do(ctx, "issue", "status", key, "done")
	}
	return &Error{400, "bad_request", "unknown column " + strconv.Quote(column)}
}

type patch struct {
	Title  *string `json:"title"`
	Body   *string `json:"body"`
	Column *string `json:"column"`
}

// update edits and moves a card.
func (s *Service) update(ctx context.Context, snap *snapshot, key string, p patch) error {
	is := snap.byKey[key]
	if is == nil {
		return notFound("card")
	}
	// A dialog left open sends back the text it opened with when the issue
	// was edited meanwhile (it compares with the card as it is now). Text
	// once served and no longer current is that echo, not an edit.
	card := snap.cards[key]
	echo := func(t, now string) bool { return t == now || s.served[key][t] }
	var to *who
	var args []string
	stdin := ""
	if p.Title != nil && !echo(*p.Title, card.Title) {
		w, title, err := s.takeName(*p.Title)
		if err != nil {
			return err
		}
		to = w
		if title != "" && title != is.Title {
			args = append(args, "--title", title)
		}
	}
	if p.Body != nil && !echo(*p.Body, card.Body) {
		if *p.Body == "" {
			args = append(args, "--description", "")
		} else {
			args, stdin = append(args, "--description-stdin"), *p.Body
		}
	}
	if len(args) > 0 {
		args = append(append([]string{"issue", "update", key, "--no-start"}, args...), "--output", "json")
		if _, err := s.run(ctx, stdin, args...); err != nil {
			return err
		}
	}
	if p.Column != nil && *p.Column != card.Column {
		return s.move(ctx, is, *p.Column, to)
	}
	if to != nil && to.ID != is.AssigneeID {
		// Handed to someone else without a move: whoever had it stops, and a
		// card In progress goes on with the new one.
		if err := s.stop(ctx, key); err != nil {
			return err
		}
		a := []string{"issue", "assign", key, "--to-id", to.ID}
		if card.Column != "doing" {
			a = append(a, "--no-start")
		}
		return s.do(ctx, a...)
	}
	return nil
}

// create opens an issue. In To do it is parked: nothing starts before it
// is moved.
func (s *Service) create(ctx context.Context, board string, p patch) (string, error) {
	title, body := "", ""
	if p.Title != nil {
		title = *p.Title
	}
	if p.Body != nil {
		body = strings.TrimSpace(*p.Body)
	}
	if strings.TrimSpace(title) == "" {
		title, _, _ = strings.Cut(body, "\n")
	}
	to, title, err := s.takeName(title)
	if err != nil {
		return "", err
	}
	if title == "" {
		return "", &Error{400, "bad_request", "a card needs a title"}
	}
	args := []string{"issue", "create", "--title", title, "--status", "backlog", "--no-start", "--output", "json"}
	if board != AllBoard {
		args = append(args, "--project", board)
	}
	if to != nil {
		args = append(args, "--assignee-id", to.ID)
	}
	if body != "" {
		args = append(args, "--description-stdin")
	}
	out, err := s.run(ctx, body, args...)
	if err != nil {
		return "", err
	}
	var is issue
	if err := json.Unmarshal(out, &is); err != nil || is.Identifier == "" {
		return "", fmt.Errorf("multica: unexpected answer to issue create")
	}
	if p.Column != nil && *p.Column != "" && *p.Column != "todo" {
		return is.Identifier, s.move(ctx, &is, *p.Column, nil)
	}
	return is.Identifier, nil
}

// send is a follow-up ("not yet: …"): a comment, which has the assignee
// carry on, or reaches a run in progress. The card goes back to In progress.
func (s *Service) send(ctx context.Context, snap *snapshot, key, note string) error {
	is := snap.byKey[key]
	if is == nil {
		return notFound("card")
	}
	to, note, err := s.takeName(note)
	if err != nil {
		return err
	}
	if note == "" {
		return &Error{400, "bad_request", "text is required"}
	}
	if to == nil && is.AssigneeID == "" {
		if to = s.find(s.def); to == nil {
			return &Error{400, "no_assignee", "还没派给谁：在开头写 @名字"}
		}
	}
	// Both with --no-start: the comment is what starts the run, once, and
	// with the note in hand.
	if to != nil && to.ID != is.AssigneeID {
		if err := s.do(ctx, "issue", "assign", key, "--to-id", to.ID, "--no-start"); err != nil {
			return err
		}
	}
	if is.Status != "in_progress" {
		if err := s.do(ctx, "issue", "status", key, "in_progress", "--no-start"); err != nil {
			return err
		}
	}
	args := []string{"issue", "comment", "add", key, "--content-stdin", "--output", "json"}
	if _, running := snap.runs[is.ID]; running {
		args = append(args, "--steer-active")
	}
	_, err = s.run(ctx, note, args...)
	return err
}

// drop is Delete: the issue is cancelled, so it can be brought back.
func (s *Service) drop(ctx context.Context, snap *snapshot, key string) error {
	if snap.byKey[key] == nil {
		return notFound("card")
	}
	if err := s.stop(ctx, key); err != nil {
		return err
	}
	return s.do(ctx, "issue", "status", key, "cancelled")
}
