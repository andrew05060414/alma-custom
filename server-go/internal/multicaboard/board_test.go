package multicaboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/alma/server-go/internal/router"
)

// fake is a small Multica: the commands the board uses, and Multica's rule
// for when a run starts (service/issue_trigger.go).
type fake struct {
	mu      sync.Mutex
	issues  []*issue
	runs    []run
	started []string // "PX-1 agent-id"
	notes   []string
	calls   []string
	fail    string // a command with this in it fails
	tick    int
}

func (f *fake) stamp() string {
	f.tick++
	return time.Date(2026, 12, 25, 0, 0, f.tick, 0, time.UTC).Format(time.RFC3339)
}

func (f *fake) add(n int, title, status, who string) *issue {
	d := "body " + title
	is := &issue{ID: fmt.Sprintf("id-%d", n), Identifier: fmt.Sprintf("PX-%d", n), Number: n, Title: title, Description: &d,
		Status: status, Priority: "none", ProjectID: "p1", CreatedAt: f.stamp(), UpdatedAt: f.stamp()}
	f.assign(is, who)
	f.issues = append(f.issues, is)
	return is
}

func (f *fake) assign(is *issue, who string) {
	is.AssigneeID, is.AssigneeType = who, ""
	if who != "" {
		is.AssigneeType = "agent"
	}
	if strings.HasPrefix(who, "q-") {
		is.AssigneeType = "squad"
	}
}

func (f *fake) startRun(is *issue) {
	agent := is.AssigneeID
	if is.AssigneeType == "squad" {
		agent = "a-zero"
	}
	f.runs = append(f.runs, run{ID: fmt.Sprintf("run-%d", len(f.runs)+1), Status: "running", IssueID: is.ID, AgentID: agent})
	f.started = append(f.started, is.Identifier+" "+is.AssigneeID)
}

func (f *fake) run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(args, " ")
	if f.fail != "" && strings.Contains(line, f.fail) {
		return nil, fmt.Errorf("multica: refused")
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	noStart := slices.Contains(args, "--no-start")
	out := func(v any) ([]byte, error) { return json.Marshal(v) }
	var is *issue
	if args[0] == "issue" {
		for _, a := range args {
			for _, x := range f.issues {
				if x.Identifier == a {
					is = x
				}
			}
		}
		if args[1] != "list" && args[1] != "get" && args[1] != "runs" && args[2] != "list" {
			f.calls = append(f.calls, strings.TrimSuffix(line, " --output json"))
		}
	}
	active := func() (rs []run) {
		for _, r := range f.runs {
			if is != nil && r.IssueID == is.ID && r.active() {
				rs = append(rs, r)
			}
		}
		return rs
	}
	switch args[0] + " " + args[1] {
	case "issue list":
		var got []*issue
		for _, x := range f.issues {
			if slices.Contains(strings.Split(flag("--status"), ","), x.Status) {
				got = append(got, x)
			}
		}
		return out(map[string]any{"issues": got, "has_more": false})
	case "issue get":
		return out(is)
	case "issue runs":
		return out(active())
	case "issue status":
		parked := is.Status == "backlog"
		is.Status, is.UpdatedAt = args[3], f.stamp()
		if parked && is.Status == "in_progress" && !noStart && is.AssigneeID != "" && len(active()) == 0 {
			f.startRun(is)
		}
		return out(is)
	case "issue assign":
		f.assign(is, flag("--to-id"))
		is.UpdatedAt = f.stamp()
		if !noStart && is.Status != "backlog" && is.Status != "done" {
			f.startRun(is)
		}
		return out(is)
	case "issue update":
		if t := flag("--title"); t != "" {
			is.Title = t
		}
		if stdin != "" {
			is.Description = &stdin
		}
		is.UpdatedAt = f.stamp()
		return out(is)
	case "issue cancel-task":
		for i := range f.runs {
			if f.runs[i].ID == args[2] {
				f.runs[i].Status = "cancelled"
			}
		}
		return out(map[string]any{})
	case "issue create":
		x := f.add(100+len(f.issues), flag("--title"), flag("--status"), flag("--assignee-id"))
		x.Description, x.ProjectID = &stdin, flag("--project")
		return out(x)
	case "issue comment":
		if args[2] == "list" {
			return out([]map[string]string{{"content": "did it", "created_at": "2"}, {"content": "older", "created_at": "1"}})
		}
		f.notes = append(f.notes, is.Identifier+" "+stdin)
		if len(active()) == 0 {
			f.startRun(is)
		}
		return out(map[string]any{})
	case "agent list":
		rows := []map[string]any{{"id": "a-moon", "name": "Engineer (Fast) · Moon", "status": "idle"}, {"id": "a-zero", "name": "Leader · Zero", "status": "idle"}}
		for _, r := range rows {
			for _, x := range f.runs {
				if x.AgentID == r["id"] && x.active() {
					r["status"] = "working"
				}
			}
		}
		return out(rows)
	case "agent tasks":
		var rs []run
		for _, r := range f.runs {
			if r.AgentID == args[2] {
				rs = append(rs, r)
			}
		}
		return out(rs)
	case "squad list":
		return out([]map[string]any{{"id": "q-ops", "name": "调度与中枢"}, {"id": "q-dev", "name": "研发执行"}})
	case "workspace member":
		return out([]map[string]any{{"user_id": "u-me", "name": "Andrew Wang"}})
	case "project list":
		return out([]map[string]any{{"id": "p1", "title": "Antiochus"}, {"id": "p2", "title": "Empty"}})
	}
	return nil, fmt.Errorf("unexpected: %s", line)
}

func setup(t *testing.T) (*fake, func(method, path string, body any) (int, map[string]any)) {
	t.Helper()
	f := &fake{}
	s := New(Options{Run: f.run, Default: "调度与中枢", WebURL: "https://m.test/ws/"})
	r := router.New("")
	s.Register(r, "herdr")
	return f, func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		b := []byte(nil)
		if body != nil {
			b, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, nil)
		rt := r.Lookup(req)
		if rt == nil {
			t.Fatalf("no route %s %s", method, path)
		}
		w := httptest.NewRecorder()
		if err := rt.Handler(w, req, b, false); err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s: %v", w.Body, err)
		}
		return w.Code, v
	}
}

func dig(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func TestBoardsAndCards(t *testing.T) {
	f, call := setup(t)
	f.add(1, "parked", "backlog", "")
	f.add(2, "stale", "in_progress", "a-moon")
	live := f.add(3, "live", "in_progress", "q-ops")
	f.startRun(live)
	f.add(4, "stuck", "blocked", "a-moon")
	f.add(5, "check me", "in_review", "a-moon")
	f.add(6, "over", "done", "a-moon")

	_, v := call("GET", "/api/boards", nil)
	boards := v["boards"].([]any)
	if len(boards) != 2 { // the empty project stays out
		t.Fatalf("boards: %v", boards)
	}
	want := map[string]any{"todo": 1.0, "doing": 3.0, "review": 1.0, "done": 1.0, "needsYou": 1.0}
	if got := dig(boards[0], "counts"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("counts %v, want %v", got, want)
	}
	if got := dig(boards[1], "counts", "needsYou"); got != 0.0 {
		t.Errorf("the project board counts a waiting card a second time: %v", got)
	}

	_, v = call("GET", "/api/boards/Antiochus", nil)
	var ids, seen []string
	for _, c := range v["cards"].([]any) {
		ids = append(ids, dig(c, "id").(string))
		seen = append(seen, fmt.Sprintf("%v/%v/%v", dig(c, "column"), dig(c, "chat", "status"), dig(c, "title")))
	}
	if got := strings.Join(ids, " "); got != "PX-1 PX-4 PX-3 PX-2 PX-5 PX-6" {
		t.Errorf("order %s\n%s", got, strings.Join(seen, "\n"))
	}
	if seen[2] != "doing/working/@调度与中枢 live" || seen[3] != "doing/idle/@Moon stale" {
		t.Errorf("chats:\n%s", strings.Join(seen, "\n"))
	}
	_, v = call("GET", "/api/boards/cards/PX-5", nil)
	if dig(v, "card", "lastReply") != "did it" || dig(v, "card", "body") != "body check me" ||
		dig(v, "card", "issue", "url") != "https://m.test/ws/issues/PX-5" || dig(v, "card", "issue", "repo") != "PX" {
		t.Errorf("card %v", v)
	}
	if code, _ := call("GET", "/api/boards/cards/PX-99", nil); code != 404 {
		t.Errorf("missing card: %d", code)
	}
	if code, v := call("POST", "/api/boards", obj{"name": "x"}); code != 400 || dig(v, "error", "message") == nil {
		t.Errorf("new board: %d %v", code, v)
	}
}

// Every way a card gets going starts exactly one run, with the right one.
func TestStartOnce(t *testing.T) {
	for _, c := range []struct {
		name, status, who, method, path string
		body                            any
		want                            string
	}{
		{"nobody, parked", "backlog", "", "PATCH", "", obj{"column": "doing"}, "PX-1 q-ops"},
		{"nobody, todo", "todo", "", "PATCH", "", obj{"column": "doing"}, "PX-1 q-ops"},
		{"someone, parked", "backlog", "a-moon", "PATCH", "", obj{"column": "doing"}, "PX-1 a-moon"},
		{"someone, todo", "todo", "a-moon", "PATCH", "", obj{"column": "doing"}, "PX-1 a-moon"},
		{"stalled", "in_progress", "a-moon", "POST", "/run", nil, "PX-1 a-moon"},
		{"named", "backlog", "a-moon", "PATCH", "", obj{"title": "@zero fix", "column": "doing"}, "PX-1 a-zero"},
		{"sent back", "in_review", "a-moon", "POST", "/send", obj{"text": "not yet"}, "PX-1 a-moon"},
		{"sent back to another", "in_review", "a-moon", "POST", "/send", obj{"text": "@研发 not yet"}, "PX-1 q-dev"},
		{"sent back, nobody", "in_review", "", "POST", "/send", obj{"text": "not yet"}, "PX-1 q-ops"},
		{"handed over", "in_progress", "a-moon", "PATCH", "", obj{"title": "@Zero fix"}, "PX-1 a-zero"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, call := setup(t)
			f.add(1, "fix", c.status, c.who)
			code, v := call(c.method, "/api/boards/cards/PX-1"+c.path, c.body)
			if code != 200 || dig(v, "error") != nil {
				t.Fatalf("%d %v", code, v)
			}
			if got := strings.Join(f.started, ","); got != c.want {
				t.Errorf("started %q, want %q\n%s", got, c.want, strings.Join(f.calls, "\n"))
			}
			if dig(v, "card", "column") != "doing" || dig(v, "card", "chat", "status") != "working" {
				t.Errorf("card %v", v)
			}
			if f.issues[0].Title != "fix" {
				t.Errorf("title %q", f.issues[0].Title)
			}
		})
	}
}

func TestStopping(t *testing.T) {
	f, call := setup(t)
	is := f.add(1, "fix", "in_progress", "a-moon")
	f.startRun(is)
	f.started = nil

	// Already running: moving it to In progress starts nothing more.
	is.Status = "in_review"
	call("PATCH", "/api/boards/cards/PX-1", obj{"column": "doing"})
	if len(f.started) != 0 || is.Status != "in_progress" {
		t.Errorf("started %v, status %s", f.started, is.Status)
	}
	// Taken back: stopped and parked.
	_, v := call("PATCH", "/api/boards/cards/PX-1", obj{"column": "todo"})
	if f.runs[0].active() || is.Status != "backlog" || dig(v, "card", "chat") != nil {
		t.Errorf("run %v, status %s, %v", f.runs, is.Status, v)
	}
	call("PATCH", "/api/boards/cards/PX-1", obj{"column": "done"})
	if is.Status != "done" || len(f.started) != 0 {
		t.Errorf("status %s", is.Status)
	}
	call("DELETE", "/api/boards/cards/PX-1", nil)
	if is.Status != "cancelled" {
		t.Errorf("status %s", is.Status)
	}
}

func TestCreateAndEdit(t *testing.T) {
	f, call := setup(t)
	f.add(1, "one", "backlog", "")
	_, v := call("POST", "/api/boards/p1/cards", obj{"title": "@moon paint", "body": "blue", "column": "todo"})
	is := f.issues[1]
	if is.Title != "paint" || is.AssigneeID != "a-moon" || is.Status != "backlog" || is.ProjectID != "p1" || *is.Description != "blue" ||
		len(f.started) != 0 || dig(v, "card", "title") != "@Moon paint" {
		t.Errorf("%+v %v", is, v)
	}
	if code, _ := call("POST", "/api/boards/p1/cards", obj{"title": "@nobody paint"}); code != 400 || len(f.issues) != 2 {
		t.Errorf("unknown name: %d", code)
	}

	// Closing a card's details sends back what it showed: no edit.
	id := "/api/boards/cards/" + is.Identifier
	f.calls = nil
	call("PATCH", id, obj{"title": "@Moon paint", "body": "blue"})
	if len(f.calls) != 0 {
		t.Errorf("calls %v", f.calls)
	}
	// Edited elsewhere while the details were open: the old text it sends
	// back does not undo that.
	red := "red"
	is.Description, is.UpdatedAt = &red, f.stamp()
	call("DELETE", "/api/boards/cards/PX-1", nil) // reads the workspace again
	f.calls = nil
	call("PATCH", id, obj{"body": "blue"})
	if *is.Description != "red" || len(f.calls) != 0 {
		t.Errorf("body %q, calls %v", *is.Description, f.calls)
	}
	call("PATCH", id, obj{"title": "@Moon paint it", "body": "green"})
	if is.Title != "paint it" || *is.Description != "green" || is.AssigneeID != "a-moon" {
		t.Errorf("%+v", is)
	}
}

func TestFailureShowsOnTheCard(t *testing.T) {
	f, call := setup(t)
	f.add(1, "one", "backlog", "")
	f.fail = "issue assign"
	code, v := call("PATCH", "/api/boards/cards/PX-1", obj{"column": "doing"})
	if code != 200 || dig(v, "error") != "multica: refused" || dig(v, "card", "id") != "PX-1" {
		t.Errorf("%d %v", code, v)
	}
	f.fail = "issue list"
	if code, _ := call("PATCH", "/api/boards/cards/PX-1", obj{"column": "done"}); code != 502 {
		t.Errorf("unreadable workspace: %d", code)
	}
}
