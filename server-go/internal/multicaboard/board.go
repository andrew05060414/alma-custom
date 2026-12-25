package multicaboard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// AllBoard is the board of every open issue; the others are Multica's
// projects that have open issues.
const AllBoard = "multica"

const (
	doneDays  = 3               // how far back Done looks
	doneMax   = 20              // and how many it shows: a workspace has thousands
	parallel  = 12              // multica commands at once
	freshFor  = 5 * time.Second // what a change starts from
	shownFor  = time.Minute     // what a look gets at once; Watch brings the news
	peopleFor = 5 * time.Minute
)

type Counts struct {
	Todo     int `json:"todo"`
	Doing    int `json:"doing"`
	Review   int `json:"review"`
	Done     int `json:"done"`
	NeedsYou int `json:"needsYou"`
}

type Board struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
	Cwd       string `json:"cwd"`
	Agent     string `json:"agent"`
	Model     string `json:"model"`
	Parallel  int    `json:"parallel"`
	Pause     string `json:"pause"`
	Follow    bool   `json:"follow"`
	Counts    Counts `json:"counts"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type Chat struct {
	PaneID      string `json:"paneId"` // always "": the run is Multica's, there is no herdr chat to open
	WorkspaceID string `json:"workspaceId"`
	Workspace   string `json:"workspace"`
	Agent       string `json:"agent"`
	Status      string `json:"status"`
	Title       string `json:"title"`
}

type Link struct {
	Provider string `json:"provider"`
	Host     string `json:"host"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	URL      string `json:"url"`
}

type Event struct {
	At    string `json:"at"`
	Event string `json:"event"`
	To    string `json:"to,omitempty"`
	Note  string `json:"note,omitempty"`
}

type Card struct {
	ID              string  `json:"id"` // the issue's key, PX-12
	BoardID         string  `json:"boardId"`
	Title           string  `json:"title"` // "@Chariot fix the door": who has it, then what it is
	Body            string  `json:"body"`
	Column          string  `json:"column"`
	Order           int     `json:"order"`
	Workspace       string  `json:"workspace"`
	Cwd             string  `json:"cwd"`
	Agent           string  `json:"agent"`
	Model           string  `json:"model"`
	ReasoningEffort string  `json:"reasoningEffort"`
	Chat            *Chat   `json:"chat"`
	NeedsYou        bool    `json:"needsYou"`
	LastReply       string  `json:"lastReply"`
	Error           string  `json:"error"`
	CreatedAt       string  `json:"createdAt"`
	UpdatedAt       string  `json:"updatedAt"`
	StartedAt       string  `json:"startedAt"`
	FinishedAt      string  `json:"finishedAt"`
	Attachments     []any   `json:"attachments"`
	Issue           *Link   `json:"issue,omitempty"`
	History         []Event `json:"history,omitempty"`
}

type issue struct {
	ID           string  `json:"id"`
	Identifier   string  `json:"identifier"`
	Number       int     `json:"number"`
	Title        string  `json:"title"`
	Description  *string `json:"description"`
	Status       string  `json:"status"`
	Priority     string  `json:"priority"`
	AssigneeType string  `json:"assignee_type"`
	AssigneeID   string  `json:"assignee_id"`
	ProjectID    string  `json:"project_id"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

// who is anyone an issue can be assigned to.
type who struct{ Kind, ID, Name, Short string }

type run struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	IssueID   string `json:"issue_id"`
	AgentID   string `json:"agent_id"`
	StartedAt string `json:"started_at"`
}

func (r run) active() bool {
	switch r.Status {
	case "completed", "failed", "cancelled", "":
		return false
	}
	return true
}

type project struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// text is what a list leaves out of an issue, kept until the issue changes.
type text struct{ at, body, reply string }

type snapshot struct {
	at       time.Time
	issues   []issue
	projects []project
	byKey    map[string]*issue
	runs     map[string]run // the active run of an issue id
	cards    map[string]*Card
	sum      [32]byte
}

// Options is what a Service works with.
type Options struct {
	Run     Runner
	Default string           // who gets a started card nobody has: an agent's or a squad's name
	WebURL  string           // https://host/workspace, for a card's link; "" = none
	Changed func(id string)  // a board changed: tell the clients
	Now     func() time.Time // tests
}

// Service is Alma's boards over one Multica workspace.
type Service struct {
	run     Runner
	def     string
	web     string
	changed func(string)
	now     func() time.Time

	snap atomic.Pointer[snapshot] // never changed once stored

	mu sync.Mutex // one refresh or change at a time; guards the rest

	people   []who
	projects []project
	peopleAt time.Time
	texts    map[string]text
	served   map[string]map[string]bool // every title and body a client was given, by key
}

func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Changed == nil {
		o.Changed = func(string) {}
	}
	return &Service{run: o.Run, def: o.Default, web: strings.TrimRight(o.WebURL, "/"), changed: o.Changed, now: o.Now,
		texts: map[string]text{}, served: map[string]map[string]bool{}}
}

func columnOf(status string) string {
	switch status {
	case "in_progress", "blocked":
		return "doing"
	case "in_review":
		return "review"
	case "done":
		return "done"
	}
	return "todo"
}

// each runs f over n items, a few at a time, and returns the first error.
func each(n int, f func(i int) error) error {
	var wg sync.WaitGroup
	errs := make([]error, n)
	sem := make(chan struct{}, parallel)
	for i := range n {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = f(i)
		})
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

const listFields = "id,identifier,number,title,status,priority,assignee_type,assignee_id,project_id,created_at,updated_at"

func (s *Service) list(ctx context.Context, args ...string) ([]issue, error) {
	var all []issue
	for {
		var page struct {
			Issues  []issue `json:"issues"`
			HasMore bool    `json:"has_more"`
		}
		a := append([]string{"issue", "list", "--limit", "100", "--offset", itoa(len(all)), "--fields", listFields}, args...)
		if err := s.json(ctx, &page, a...); err != nil {
			return nil, err
		}
		all = append(all, page.Issues...)
		if !page.HasMore || len(page.Issues) == 0 {
			return all, nil
		}
	}
}

// shortName is the name a card is called by: "Engineer (Fast) · Chariot"
// is Chariot.
func shortName(name string) string {
	if i := strings.LastIndex(name, "·"); i >= 0 {
		name = name[i+len("·"):]
	}
	if f := strings.Fields(name); len(f) > 1 {
		name = f[len(f)-1]
	}
	return strings.TrimSpace(name)
}

type agentRow struct {
	ID, Name, Status string
	ArchivedAt       *string `json:"archived_at"`
}

func (s *Service) loadPeople(ctx context.Context, agents []agentRow) error {
	if s.peopleAt.IsZero() || s.now().Sub(s.peopleAt) > peopleFor {
		var squads []agentRow
		var members []struct {
			UserID string `json:"user_id"`
			Name   string
		}
		var projects []project
		if err := each(3, func(i int) error {
			switch i {
			case 0:
				return s.json(ctx, &squads, "squad", "list")
			case 1:
				return s.json(ctx, &members, "workspace", "member", "list")
			}
			return s.json(ctx, &projects, "project", "list")
		}); err != nil {
			return err
		}
		s.projects = projects
		s.people = nil
		for _, q := range squads {
			if q.ArchivedAt == nil {
				s.people = append(s.people, who{"squad", q.ID, q.Name, strings.ReplaceAll(q.Name, " ", "")})
			}
		}
		for _, m := range members {
			s.people = append(s.people, who{"member", m.UserID, m.Name, strings.ReplaceAll(m.Name, " ", "")})
		}
		s.peopleAt = s.now()
	}
	s.people = slices.DeleteFunc(s.people, func(w who) bool { return w.Kind == "agent" })
	for _, a := range agents {
		if a.ArchivedAt == nil {
			s.people = append(s.people, who{"agent", a.ID, a.Name, shortName(a.Name)})
		}
	}
	return nil
}

func (s *Service) byID(id string) *who {
	for i := range s.people {
		if s.people[i].ID == id && id != "" {
			return &s.people[i]
		}
	}
	return nil
}

// find is who a name means: its short or full name, else a name holding
// it, an agent or squad before a member. nil when nobody, or several, fit.
func (s *Service) find(name string) *who {
	name = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), " ", ""))
	if name == "" {
		return nil
	}
	var part []*who
	for i := range s.people {
		w := &s.people[i]
		full := strings.ToLower(strings.ReplaceAll(w.Name, " ", ""))
		if strings.ToLower(w.Short) == name || full == name {
			return w
		}
		if w.Kind != "member" && strings.Contains(full, name) {
			part = append(part, w)
		}
	}
	if len(part) == 1 {
		return part[0]
	}
	return nil
}

// refresh reads the workspace again. s.mu is held.
func (s *Service) refresh(ctx context.Context) error {
	now := s.now().UTC()
	var open, done []issue
	var agents []agentRow
	if err := each(3, func(i int) (err error) {
		switch i {
		case 0:
			open, err = s.list(ctx, "--status", "backlog,todo,in_progress,in_review,blocked")
		case 1:
			done, err = s.list(ctx, "--status", "done", "--updated-since", now.AddDate(0, 0, -doneDays).Format(time.RFC3339),
				"--updated-until", now.Add(time.Minute).Format(time.RFC3339))
		case 2:
			err = s.json(ctx, &agents, "agent", "list")
		}
		return err
	}); err != nil {
		return err
	}
	if err := s.loadPeople(ctx, agents); err != nil {
		return err
	}
	slices.SortFunc(done, func(a, b issue) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	snap := &snapshot{at: s.now(), projects: s.projects, issues: append(open, done[:min(len(done), doneMax)]...),
		byKey: map[string]*issue{}, runs: map[string]run{}, cards: map[string]*Card{}}

	// Who is really at work: an issue In progress says only that someone
	// once took it.
	busy := slices.DeleteFunc(agents, func(a agentRow) bool { return a.Status != "working" })
	runs := make([][]run, len(busy))
	if err := each(len(busy), func(i int) error {
		return s.json(ctx, &runs[i], "agent", "tasks", busy[i].ID, "--limit", "20")
	}); err != nil {
		return err
	}
	for _, rs := range runs {
		for _, r := range rs {
			if r.active() && r.IssueID != "" {
				if have, ok := snap.runs[r.IssueID]; !ok || have.Status != "running" {
					snap.runs[r.IssueID] = r
				}
			}
		}
	}

	texts := make([]text, len(snap.issues))
	if err := each(len(snap.issues), func(i int) error {
		is := &snap.issues[i]
		if t, ok := s.texts[is.Identifier]; ok && t.at == is.UpdatedAt+is.Status {
			texts[i] = t
			return nil
		}
		t, err := s.text(ctx, is)
		texts[i] = t
		return err
	}); err != nil {
		return err
	}
	s.texts = map[string]text{}
	for i := range snap.issues {
		is := &snap.issues[i]
		s.texts[is.Identifier] = texts[i]
		snap.byKey[is.Identifier] = is
		snap.cards[is.Identifier] = s.card(snap, is, texts[i])
	}
	b, _ := json.Marshal(snap.cards) // sorted by key
	snap.sum = sha256.Sum256(b)
	s.snap.Store(snap)
	return nil
}

func (s *Service) text(ctx context.Context, is *issue) (text, error) {
	t := text{at: is.UpdatedAt + is.Status}
	var full issue
	if err := s.json(ctx, &full, "issue", "get", is.Identifier, "--fields", "id,description"); err != nil {
		return t, err
	}
	if full.Description != nil {
		t.body = *full.Description
	}
	if is.Status == "in_review" {
		var cs []struct {
			Content   string
			CreatedAt string `json:"created_at"`
		}
		if err := s.json(ctx, &cs, "issue", "comment", "list", is.Identifier, "--recent", "1"); err != nil {
			return t, err
		}
		at := ""
		for _, c := range cs {
			if c.CreatedAt >= at {
				at, t.reply = c.CreatedAt, c.Content
			}
		}
	}
	return t, nil
}

func (s *Service) card(snap *snapshot, is *issue, t text) *Card {
	c := &Card{ID: is.Identifier, BoardID: AllBoard, Title: is.Title, Body: t.body, LastReply: t.reply, Column: columnOf(is.Status),
		NeedsYou: is.Status == "blocked", CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt, Attachments: []any{}}
	if s.web != "" {
		c.Issue = &Link{Provider: "multica", Repo: strings.TrimSuffix(is.Identifier, "-"+itoa(is.Number)), Number: is.Number,
			URL: s.web + "/issues/" + is.Identifier}
	}
	if w := s.byID(is.AssigneeID); w != nil {
		c.Title = "@" + w.Short + " " + is.Title
		c.Chat = &Chat{Status: "idle", Title: w.Name}
	}
	if r, ok := snap.runs[is.ID]; ok {
		c.StartedAt = r.StartedAt
		c.Chat = &Chat{Status: "working"}
		if w := s.byID(r.AgentID); w != nil {
			c.Chat.Title = w.Name
		}
	}
	if c.Column == "todo" || c.Column == "done" {
		if c.Chat != nil && c.Chat.Status == "idle" {
			c.Chat = nil // "Stopped" on a card that never ran, or is over, says nothing
		}
	}
	if c.Column == "done" {
		c.FinishedAt = is.UpdatedAt
	}
	seen := s.served[c.ID]
	if seen == nil {
		seen = map[string]bool{}
		s.served[c.ID] = seen
	}
	seen[c.Title], seen[c.Body] = true, true
	return c
}

// get is the workspace, read again when older than maxAge. s.mu is held.
func (s *Service) get(ctx context.Context, maxAge time.Duration) (*snapshot, error) {
	if snap := s.snap.Load(); snap != nil && s.now().Sub(snap.at) <= maxAge {
		return snap, nil
	}
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	return s.snap.Load(), nil
}

var priorities = []string{"urgent", "high", "medium", "low", "none"}

// cardsOf is a board's cards by column: what waits on the person first,
// then what runs, then the latest.
func (snap *snapshot) cardsOf(board string) []Card {
	out := []Card{}
	columns := []string{"todo", "doing", "review", "done"}
	rank := func(c Card) int {
		is := snap.byKey[c.ID]
		switch {
		case c.NeedsYou:
			return 0
		case c.Chat != nil && c.Chat.Status == "working":
			return 1
		case c.Column == "todo" && is.Status != "backlog": // queued before parked, then by priority
			return 2 + slices.Index(priorities, is.Priority)
		case c.Column == "todo":
			return 10 + slices.Index(priorities, is.Priority)
		}
		return 2
	}
	for i := range snap.issues {
		is := &snap.issues[i]
		if board == AllBoard || is.ProjectID == board {
			c := *snap.cards[is.Identifier]
			c.BoardID = board
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b Card) int {
		return cmp.Or(cmp.Compare(slices.Index(columns, a.Column), slices.Index(columns, b.Column)),
			cmp.Compare(rank(a), rank(b)), cmp.Compare(b.UpdatedAt, a.UpdatedAt))
	})
	n := map[string]int{}
	for i := range out {
		out[i].Order = n[out[i].Column]
		n[out[i].Column]++
	}
	return out
}

func (snap *snapshot) board(id, name string) Board {
	b := Board{ID: id, Name: name}
	for _, c := range snap.cardsOf(id) {
		switch c.Column {
		case "todo":
			b.Counts.Todo++
		case "doing":
			b.Counts.Doing++
		case "review":
			b.Counts.Review++
		case "done":
			b.Counts.Done++
		}
		if c.NeedsYou {
			b.Counts.NeedsYou++
		}
		b.UpdatedAt = max(b.UpdatedAt, c.UpdatedAt)
	}
	b.CreatedAt = b.UpdatedAt
	return b
}

func (snap *snapshot) boards() []Board {
	out := []Board{snap.board(AllBoard, "Multica")}
	for _, p := range snap.projects {
		if b := snap.board(p.ID, p.Title); b.Counts.Todo+b.Counts.Doing+b.Counts.Review > 0 {
			// The sidebar badge adds up every board, and AllBoard has these cards already.
			b.Counts.NeedsYou = 0
			out = append(out, b)
		}
	}
	return out
}

// Watch reads the workspace every so often while wanted says someone is
// looking, and reports a change.
func (s *Service) Watch(ctx context.Context, every time.Duration, wanted func() bool) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !wanted() {
			continue
		}
		s.mu.Lock()
		old := s.snap.Load()
		snap, err := s.get(ctx, every/2)
		s.mu.Unlock()
		if err == nil && old != nil && old.sum != snap.sum {
			s.changed("")
		}
	}
}
