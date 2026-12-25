package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/config"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// testServer runs without real CLIs: the binaries point nowhere, so nothing
// can start an agent by accident.
func testServer(t *testing.T) (*Server, http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AUTH_MODE", "local")
	t.Setenv("TZ", "Europe/Sarajevo")
	t.Setenv("CORE_URL", "")
	t.Setenv("BASE_URL", "https://ai.example")
	t.Setenv("AGENT_HOME", root)
	t.Setenv("ROOTS", root)
	t.Setenv("CLAUDE_BIN", filepath.Join(root, "no-claude"))
	t.Setenv("CODEX_BIN", filepath.Join(root, "no-codex"))
	for _, ag := range agent.ACPAgents {
		t.Setenv(strings.ToUpper(ag.ID)+"_BIN", filepath.Join(root, "no-"+ag.ID))
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(cfg.DBPath, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := New(cfg, st, log, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	// the provider warm-up must not land after a test sets s.provList, nor
	// write into root while TempDir cleans it up
	<-s.provWarm
	return s, s.Router(), root
}

type client struct {
	t     *testing.T
	h     http.Handler
	token string
}

func (c *client) do(method, path, ctype string, body []byte) (int, []byte) {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func (c *client) call(method, path string, body any) (int, []byte) {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	return c.do(method, path, "application/json", b)
}

func (c *client) want(method, path string, body any, code int, out any) {
	c.t.Helper()
	got, b := c.call(method, path, body)
	if got != code {
		c.t.Fatalf("%s %s: got %d want %d: %s", method, path, got, code, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("%s %s: decode: %v (%s)", method, path, err, b)
		}
	}
}

func person(t *testing.T, s *Server, h http.Handler, email, role string, canRun bool) (*client, *store.User) {
	t.Helper()
	u := &store.User{Email: email, Name: email, Role: role, CanRun: canRun}
	if err := s.store.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	tok, _, err := s.store.CreateAPIToken(context.Background(), u.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	return &client{t: t, h: h, token: tok}, u
}

// thread puts a thread with a timeline straight into the store (no CLI).
func thread(t *testing.T, s *Server, uid int64, cwd string) *store.Thread {
	t.Helper()
	th := &store.Thread{ID: uuid.NewString(), UserID: uid, Provider: "claude", Mode: "default", Cwd: cwd, Title: "Check the disks", ProviderSessionID: "sess-" + uuid.NewString()}
	if err := s.store.CreateThread(context.Background(), th); err != nil {
		t.Fatal(err)
	}
	for _, it := range []agent.Item{{Key: "u1", Kind: "user", Text: "how full is the zpool"}, {Key: "a1", Kind: "assistant", Text: "The zpool is 61% full."}} {
		data, _ := json.Marshal(it)
		if _, err := s.store.UpsertItem(context.Background(), th.ID, it.Key, it.Kind, data, it.Text); err != nil {
			t.Fatal(err)
		}
	}
	return th
}

func TestEverythingIsPerPerson(t *testing.T) {
	s, h, root := testServer(t)
	alice, au := person(t, s, h, "alice@example.com", "admin", false)
	bob, bu := person(t, s, h, "bob@example.com", "admin", false)

	th := thread(t, s, au.ID, root)
	var rc store.Recipe
	alice.want("POST", "/api/v1/recipes", map[string]any{"name": "Disks", "prompt": "check {{pool}}"}, 201, &rc)
	var sc store.Schedule
	alice.want("POST", "/api/v1/schedules", map[string]any{"name": "Nightly", "prompt": "check", "spec": "daily 03:00"}, 201, &sc)
	var ws store.Workspace
	alice.want("POST", "/api/v1/workspaces", map[string]any{"path": root}, 201, &ws)

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "dot.png")
	_, _ = fw.Write(png)
	_ = mw.Close()
	code, b := alice.do("POST", "/api/v1/uploads", mw.FormDataContentType(), buf.Bytes())
	if code != 201 {
		t.Fatalf("upload: %d %s", code, b)
	}
	var ups []struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(b, &ups)

	// Bob is an admin too, and still sees none of it.
	for _, p := range []struct{ method, path string }{
		{"GET", "/api/v1/threads/" + th.ID},
		{"PATCH", "/api/v1/threads/" + th.ID},
		{"DELETE", "/api/v1/threads/" + th.ID},
		{"POST", "/api/v1/threads/" + th.ID + "/messages"},
		{"POST", "/api/v1/threads/" + th.ID + "/interrupt"},
		{"POST", "/api/v1/threads/" + th.ID + "/fork"},
		{"GET", "/api/v1/threads/" + th.ID + "/export.md"},
		{"GET", "/api/v1/threads/" + th.ID + "/log-image?key=u-x&n=0"},
		{"GET", "/api/v1/threads/" + th.ID + "/sent-file?key=u-x&n=0"},
		{"GET", "/api/v1/threads/" + th.ID + "/subagents"},
		{"GET", "/api/v1/threads/" + th.ID + "/subagents/a1"},
		{"DELETE", "/api/v1/threads/" + th.ID + "/queue/u-x"},
		{"POST", "/api/v1/threads/" + th.ID + "/queue/u-x/now"},
		{"POST", "/api/v1/threads/" + th.ID + "/queue/u-x/edit"},
		{"GET", "/api/v1/threads/" + th.ID + "/events"},
		{"PUT", "/api/v1/recipes/" + itoa(rc.ID)},
		{"DELETE", "/api/v1/recipes/" + itoa(rc.ID)},
		{"POST", "/api/v1/recipes/" + itoa(rc.ID) + "/run"},
		{"PUT", "/api/v1/schedules/" + itoa(sc.ID)},
		{"DELETE", "/api/v1/schedules/" + itoa(sc.ID)},
		{"POST", "/api/v1/schedules/" + itoa(sc.ID) + "/run"},
		{"PUT", "/api/v1/workspaces/" + itoa(ws.ID)},
		{"DELETE", "/api/v1/workspaces/" + itoa(ws.ID)},
		{"GET", "/api/v1/uploads/" + ups[0].ID},
		{"DELETE", "/api/v1/uploads/" + ups[0].ID},
	} {
		body := map[string]any{"text": "hi", "name": "x", "prompt": "x", "spec": "daily 03:00", "path": root}
		if code, b := bob.call(p.method, p.path, body); code != http.StatusNotFound {
			t.Errorf("bob %s %s: got %d want 404 (%s)", p.method, p.path, code, b)
		}
	}
	var list []store.Thread
	bob.want("GET", "/api/v1/threads", nil, 200, &list)
	if len(list) != 0 {
		t.Fatalf("bob sees %d threads", len(list))
	}
	var hits []store.SearchHit
	bob.want("GET", "/api/v1/search?q=zpool", nil, 200, &hits)
	if len(hits) != 0 {
		t.Fatalf("bob finds alice's messages: %+v", hits)
	}
	alice.want("GET", "/api/v1/search?q=zpool", nil, 200, &hits)
	if len(hits) != 1 || hits[0].ThreadID != th.ID {
		t.Fatalf("alice's search: %+v", hits)
	}
	var rs []store.Recipe
	bob.want("GET", "/api/v1/recipes", nil, 200, &rs)
	for _, r := range rs {
		if r.ID == rc.ID {
			t.Fatal("bob sees alice's recipe")
		}
	}
	var ss []store.Schedule
	bob.want("GET", "/api/v1/schedules", nil, 200, &ss)
	if len(ss) != 0 {
		t.Fatal("bob sees alice's schedule")
	}
	_ = bu
}

func TestMembersNeedPermissionToRun(t *testing.T) {
	s, h, root := testServer(t)
	_, admin := person(t, s, h, "admin@example.com", "admin", false)
	member, _ := person(t, s, h, "kid@example.com", "member", false)
	_ = admin
	var me store.User
	member.want("GET", "/api/v1/auth/me", nil, 200, &me)
	if me.CanRun {
		t.Fatal("a member may run by default")
	}
	for _, p := range []struct{ method, path string }{
		{"POST", "/api/v1/threads"}, {"POST", "/api/v1/uploads"}, {"GET", "/api/v1/history"},
		{"POST", "/api/v1/history/import"}, {"GET", "/api/v1/fs/dirs"}, {"POST", "/api/v1/schedules"},
		{"GET", "/api/v1/fs/git?path=" + root}, {"POST", "/api/v1/fs/git/switch"},
	} {
		if code, b := member.call(p.method, p.path, map[string]any{"text": "rm -rf", "cwd": root}); code != http.StatusForbidden {
			t.Errorf("member %s %s: got %d want 403 (%s)", p.method, p.path, code, b)
		}
	}
}

func TestFoldersStayInsideRoots(t *testing.T) {
	s, _, root := testServer(t)
	inside := filepath.Join(root, "proj")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.checkDir(context.Background(), inside); err != nil {
		t.Fatalf("inside: %v", err)
	}
	for _, p := range []string{"/etc", root + "/../", "relative/path", filepath.Join(root, "missing")} {
		if _, err := s.checkDir(context.Background(), p); err == nil {
			t.Errorf("%s was allowed", p)
		}
	}
	// a symlink out of the root does not count as inside
	link := filepath.Join(root, "out")
	if err := os.Symlink("/etc", link); err == nil {
		if _, err := s.checkDir(context.Background(), link); err == nil {
			t.Error("symlink to /etc was allowed")
		}
	}
}

func TestUnavailableProviderIsAReadableError(t *testing.T) {
	s, h, root := testServer(t)
	c, _ := person(t, s, h, "a@example.com", "admin", false)
	code, b := c.call("POST", "/api/v1/threads", map[string]any{"provider": "claude", "text": "hello", "cwd": root})
	if code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", code, b)
	}
}

func TestScheduleSpecs(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Sarajevo")
	from := time.Date(2026, 10, 21, 17, 40, 0, 0, loc) // a Wednesday
	cases := []struct {
		spec string
		want string
	}{
		{"daily 08:00", "2026-10-22 08:00"},
		{"weekdays 18:30", "2026-10-21 18:30"},
		{"weekly mon 08:00", "2026-10-26 08:00"},
		{"weekly sat,sun 10:15", "2026-10-24 10:15"},
		{"every 6h", "2026-10-21 23:40"},
		{"*/15 9-17 * * mon-fri", "2026-10-21 17:45"},
		{"0 3 1 * *", "2026-11-01 03:00"},
	}
	for _, c := range cases {
		sp, err := ParseSpec(c.spec)
		if err != nil {
			t.Fatalf("%s: %v", c.spec, err)
		}
		if got := sp.Next(from, loc).In(loc).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s: got %s want %s", c.spec, got, c.want)
		}
	}
	for _, bad := range []string{"", "every 1m", "daily 25:00", "weekly funday 08:00", "* * *", "61 * * * *"} {
		if _, err := ParseSpec(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestRecipePlaceholders(t *testing.T) {
	got, err := fill("check {{ app }} on {{host}}", map[string]string{"app": "jellyfin", "host": "nas"})
	if err != nil || got != "check jellyfin on nas" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := fill("check {{app}}", nil); err == nil {
		t.Fatal("missing var accepted")
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// The server-wide lists read the CLIs' own files, which every chat on the
// server login shares: each person sees only their own chats there, and the
// unclaimed ones (terminal, Paseo) only admins.
func TestServerSessionsArePerPerson(t *testing.T) {
	s, h, root := testServer(t)
	s.cfg.PeopleDir = "" // the shared-login model: everyone may use the server login (people.go is off)
	admin, au := person(t, s, h, "admin@example.com", "admin", false)
	alice, alu := person(t, s, h, "alice@example.com", "member", true)
	bob, _ := person(t, s, h, "bob@example.com", "member", true)
	mine, hers := thread(t, s, au.ID, root), thread(t, s, alu.ID, root)
	dir := filepath.Join(s.cfg.ClaudeHome, "projects", "-w")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{mine.ProviderSessionID, hers.ProviderSessionID, "terminal-1"} {
		line := `{"type":"user","uuid":"p1","timestamp":"2026-10-21T10:00:00Z","entrypoint":"cli","cwd":"/w","message":{"role":"user","content":"secret of ` + sid + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sees := func(c *client) []string {
		var hist struct {
			Sessions []agent.ServerSession `json:"sessions"`
		}
		c.want("GET", "/api/v1/history", nil, 200, &hist)
		var runs struct {
			Runs []agent.Run `json:"runs"`
		}
		c.want("GET", "/api/v1/runs?from=2026-10-21T00:00:00Z", nil, 200, &runs)
		out := []string{}
		for _, x := range hist.Sessions {
			out = append(out, x.SessionID)
		}
		sort.Strings(out)
		ran := []string{}
		for _, x := range runs.Runs {
			ran = append(ran, x.SessionID)
		}
		sort.Strings(ran)
		if strings.Join(out, ",") != strings.Join(ran, ",") {
			t.Fatalf("history %v but runs %v", out, ran)
		}
		return out
	}
	want := func(c *client, who string, ids ...string) {
		t.Helper()
		sort.Strings(ids)
		if got := sees(c); strings.Join(got, ",") != strings.Join(ids, ",") {
			t.Fatalf("%s sees %v, want %v", who, got, ids)
		}
	}
	want(admin, "admin", mine.ProviderSessionID, "terminal-1")
	want(alice, "alice", hers.ProviderSessionID)
	want(bob, "bob")
	for _, c := range []*client{admin, bob} {
		c.want("POST", "/api/v1/history/import", map[string]string{"provider": "claude", "session_id": hers.ProviderSessionID}, 404, nil)
	}
	alice.want("POST", "/api/v1/history/import", map[string]string{"provider": "claude", "session_id": "terminal-1"}, 404, nil)

	// a deleted thread's session file stays on disk, and stays hers
	alice.want("DELETE", "/api/v1/threads/"+hers.ID, nil, 204, nil)
	want(admin, "admin after delete", mine.ProviderSessionID, "terminal-1")
}

// A shared thread is read along and nothing more: sending, stopping and
// everything else stay the owner's (the agent runs on the owner's sign-in),
// and unsharing takes it away again.
func TestSharedThreads(t *testing.T) {
	s, h, root := testServer(t)
	alice, au := person(t, s, h, "alice@example.com", "member", true)
	bob, bu := person(t, s, h, "bob@example.com", "member", true)
	carol, cu := person(t, s, h, "carol@example.com", "member", false)
	dave, _ := person(t, s, h, "dave@example.com", "admin", true)
	th := thread(t, s, au.ID, root)
	path := "/api/v1/threads/" + th.ID

	bob.want("GET", path, nil, 404, nil)
	share := func(c *client, code int, shares ...store.ThreadShare) {
		t.Helper()
		c.want("PUT", path+"/shares", map[string]any{"shares": shares}, code, nil)
	}
	share(alice, 400, store.ThreadShare{UserID: cu.ID, Role: "owner"})
	// "chat" (an older app still offers it) is saved as view
	share(alice, 200, store.ThreadShare{UserID: bu.ID, Role: "chat"}, store.ThreadShare{UserID: cu.ID, Role: "view"})

	var got struct {
		Thread store.Thread `json:"thread"`
	}
	bob.want("GET", path, nil, 200, &got)
	if got.Thread.OwnerName != "alice@example.com" || len(got.Thread.Shares) != 2 || got.Thread.UserID != au.ID {
		t.Fatalf("shared thread: %+v", got.Thread)
	}
	for _, sh := range got.Thread.Shares {
		if sh.Role != "view" {
			t.Fatalf("a share that is not read-only: %+v", got.Thread.Shares)
		}
	}
	var list []store.Thread
	carol.want("GET", "/api/v1/threads", nil, 200, &list)
	if len(list) != 1 || list[0].ID != th.ID {
		t.Fatalf("carol's list: %+v", list)
	}
	dave.want("GET", path, nil, 404, nil) // admins too
	dave.want("GET", "/api/v1/threads", nil, 200, &list)
	if len(list) != 0 {
		t.Fatalf("dave's list: %+v", list)
	}

	// shared = read only, also for someone who may run agents (bob): nobody
	// but the owner sends, stops, renames, forks, rewinds, shares or deletes
	for _, c := range []*client{bob, carol} {
		c.want("POST", path+"/messages", map[string]string{"text": "hi"}, 403, nil)
		c.want("POST", path+"/interrupt", nil, 403, nil)
		c.want("POST", path+"/stop-idle", nil, 403, nil)
		c.want("POST", path+"/restart", nil, 403, nil)
		c.want("POST", path+"/requests/r1", map[string]string{"decision": "allow"}, 403, nil)
		c.want("DELETE", path+"/queue", nil, 403, nil)
		c.want("DELETE", path+"/queue/k1", nil, 403, nil)
		c.want("POST", path+"/queue/k1/now", nil, 403, nil)
		c.want("POST", path+"/queue/k1/edit", nil, 403, nil)
		c.want("PATCH", path, map[string]string{"title": "mine now"}, 403, nil)
		c.want("DELETE", path, nil, 403, nil)
		c.want("GET", path+"/shares", nil, 403, nil)
		c.want("PUT", path+"/shares", map[string]any{"shares": []any{}}, 403, nil)
		c.want("POST", path+"/fork", nil, 403, nil)
		c.want("POST", path+"/rewind", map[string]string{"key": "u1"}, 403, nil)
		c.want("POST", path+"/side-question", map[string]string{"question": "what"}, 403, nil)
		c.want("POST", path+"/retitle", nil, 403, nil)
		c.want("POST", path+"/folder", map[string]string{"cwd": root}, 403, nil)
		c.want("GET", path+"/mcp", nil, 403, nil)
		c.want("POST", path+"/mcp", map[string]string{"action": "reconnect"}, 403, nil)
		c.want("POST", path+"/remote-control", map[string]bool{"on": true}, 403, nil)
		c.want("DELETE", path+"/heartbeats/1", nil, 403, nil)
		c.want("POST", path+"/pin", map[string]bool{"pinned": false}, 403, nil)
		c.want("POST", path+"/attach", map[string]string{"ref": "PRJ-1"}, 403, nil)
		c.want("DELETE", path+"/attach", nil, 403, nil)
		c.want("GET", path+"/review", nil, 403, nil)
		c.want("GET", path+"/panels", nil, 403, nil)
		c.want("GET", path+"/phase", nil, 403, nil)
		c.want("GET", path+"/after", nil, 403, nil)
		c.want("POST", path+"/after", map[string]string{"text": "later"}, 403, nil)
		c.want("DELETE", path+"/after/j1", nil, 403, nil)
		c.want("POST", path+"/after/j1/now", nil, 403, nil)
	}

	// Owner-only Remote Control URLs are stripped from shared viewer responses
	// and live SSE thread updates.
	s.rt.rcMu.Lock()
	s.rt.rc[th.ID] = &rcState{RemoteControl: store.RemoteControl{State: "connected", URL: "https://claude.ai/code/session_secret"}}
	s.rt.rcMu.Unlock()
	var ownerGot, viewerGot struct {
		Thread store.Thread `json:"thread"`
	}
	alice.want("GET", path, nil, 200, &ownerGot)
	if ownerGot.Thread.RemoteControl == nil || ownerGot.Thread.RemoteControl.URL != "https://claude.ai/code/session_secret" {
		t.Fatalf("owner missing remote control: %+v", ownerGot.Thread.RemoteControl)
	}
	bob.want("GET", path, nil, 200, &viewerGot)
	if viewerGot.Thread.RemoteControl != nil {
		t.Fatalf("shared viewer received remote control: %+v", viewerGot.Thread.RemoteControl)
	}
	bob.want("GET", "/api/v1/threads", nil, 200, &list)
	if len(list) != 1 || list[0].RemoteControl != nil {
		t.Fatalf("shared list leaked remote control: %+v", list)
	}
	ownerCh := s.rt.subscribeThread(th.ID, au.ID)
	defer s.rt.unsubscribeThread(th.ID, ownerCh)
	viewerCh := s.rt.subscribeThread(th.ID, bu.ID)
	defer s.rt.unsubscribeThread(th.ID, viewerCh)
	s.rt.publishThread(th)
	if ev := <-ownerCh; ev.Data.(*store.Thread).RemoteControl == nil {
		t.Fatal("owner SSE missing remote control")
	}
	if ev := <-viewerCh; ev.Data.(*store.Thread).RemoteControl != nil {
		t.Fatalf("viewer SSE leaked remote control: %+v", ev.Data.(*store.Thread).RemoteControl)
	}
	s.rt.rcMu.Lock()
	delete(s.rt.rc, th.ID)
	s.rt.rcMu.Unlock()

	// Viewer cannot delete an upload attached to a shared thread (404, not 409).
	up := &store.Upload{ID: "up-shared", UserID: au.ID, ThreadID: &th.ID, Name: "pic.png", Mime: "image/png", Size: 4, Path: filepath.Join(root, "pic.png")}
	if err := s.store.CreateUpload(t.Context(), up); err != nil {
		t.Fatal(err)
	}
	bob.want("DELETE", "/api/v1/uploads/"+up.ID, nil, 404, nil)

	// Viewer can only download already-cached sent-file snapshots, never trigger
	// an on-demand shell/SSH read on the owner's machine.
	secretFile := filepath.Join(root, "uncached.txt")
	if err := os.WriteFile(secretFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	sentIt := agent.Item{Key: "toolu_uncached", Kind: "tool", Tool: &agent.Tool{
		Name: "SendUserFile", Kind: "file", Status: "done",
		Files: []agent.SentFile{{Path: secretFile, Name: "uncached.txt"}},
	}}
	sentData, _ := json.Marshal(sentIt)
	if _, err := s.store.UpsertItem(t.Context(), th.ID, sentIt.Key, sentIt.Kind, sentData, ""); err != nil {
		t.Fatal(err)
	}
	bob.want("GET", path+"/sent-file?key=toolu_uncached&n=0", nil, 404, nil)
	alice.want("GET", path+"/sent-file?key=toolu_uncached&n=0", nil, 200, nil)
	// Once cached by the owner, the shared viewer can read the snapshot.
	bob.want("GET", path+"/sent-file?key=toolu_uncached&n=0", nil, 200, nil)

	// a share saved as "chat" before 0.158.0 reads only too
	if err := s.store.SetShares(t.Context(), th.ID, []store.ThreadShare{{UserID: bu.ID, Role: "chat"}, {UserID: cu.ID, Role: "view"}}); err != nil {
		t.Fatal(err)
	}
	s.rt.loadShares()
	bob.want("GET", path, nil, 200, nil)
	bob.want("POST", path+"/messages", map[string]string{"text": "and the other pool?"}, 403, nil)

	// unshare
	share(alice, 200, store.ThreadShare{UserID: cu.ID, Role: "view"})
	bob.want("GET", path, nil, 404, nil)
	bob.want("GET", "/api/v1/threads", nil, 200, &list)
	if len(list) != 0 {
		t.Fatalf("bob still lists it: %+v", list)
	}
	carol.want("GET", path, nil, 200, nil)
	alice.want("DELETE", path, nil, 204, nil)
	carol.want("GET", path, nil, 404, nil)
}

// Shared Ask chats are read along like any other: an Ask chat runs on its
// owner's sign-in too, so the other person neither asks in it nor approves
// what it wants to change in the owner's apps.
func TestSharedAskChats(t *testing.T) {
	s, h, root := testServer(t)
	alice, au := person(t, s, h, "alice@example.com", "member", false)
	bob, bu := person(t, s, h, "bob@example.com", "member", false)
	th := thread(t, s, au.ID, root)
	if _, err := s.store.DB.Exec(`UPDATE threads SET source = 'ask' WHERE id = ?`, th.ID); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/threads/" + th.ID
	var people struct {
		People []sharePerson `json:"people"`
	}
	alice.want("GET", path+"/shares", nil, 200, &people)
	if len(people.People) != 1 || people.People[0].CanRun {
		t.Fatalf("bob should be offered View only: %+v", people.People)
	}
	alice.want("PUT", path+"/shares", map[string]any{"shares": []store.ThreadShare{{UserID: bu.ID, Role: "chat"}}}, 200, nil)
	// nothing of his runs on Alice's sign-in or apps
	bob.want("GET", path, nil, 200, nil)
	bob.want("POST", path+"/messages", map[string]string{"text": "show me her bank balance"}, 403, nil)
	bob.want("GET", "/api/v1/app-calls?thread="+th.ID, nil, 200, nil) // his own calls only (none)

	// a change waiting for Alice's apps: Bob can't approve it
	key := struct {
		S          *Server
		Thread, ID string
	}{s, th.ID, "ask-test"}
	askApprovals.Store(key, askApproval{Thread: th.ID, Answer: make(chan string, 1), UserID: au.ID})
	defer askApprovals.Delete(key)
	bob.want("POST", path+"/requests/ask-test", map[string]string{"decision": "allow"}, 403, nil)
	if s.askApprover(th.ID, "ask-test") != au.ID {
		t.Fatal("approval was taken")
	}
	// a turn answers whoever sent its message: Pocket tools use their apps
	s.rt.saveItem(th.ID, agent.Item{Key: "u-bob", Kind: "user", Text: "my spending?", ByID: bu.ID, By: "Bob"})
	s.rt.saveItem(th.ID, agent.Item{Key: "u-alice", Kind: "user", Text: "and mine?"})
	if got := s.rt.setTurnSender(th.ID, "u-bob", au.ID); got != bu.ID || s.rt.turnSender(th) != bu.ID {
		t.Fatalf("bob's turn runs as %d", got)
	}
	if got := s.rt.setTurnSender(th.ID, "u-alice", au.ID); got != au.ID || s.rt.turnSender(th) != au.ID {
		t.Fatalf("alice's turn runs as %d", got)
	}
}

// A schedule can run on another machine: its folder is that machine's (only
// required to be absolute here), and the machine is kept with the schedule.
func TestScheduleHost(t *testing.T) {
	s, h, _ := testServer(t)
	c, _ := person(t, s, h, "sched@example.test", "admin", false)
	box := &store.Host{Name: "athena-box", Target: "ubuntu@example.invalid"}
	if err := s.store.CreateHost(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]map[string]any{
		"unknown host":  {"name": "n", "prompt": "p", "spec": "daily 00:00", "host_id": box.ID + 100, "cwd": "/home/ubuntu/athena/instance"},
		"relative path": {"name": "n", "prompt": "p", "spec": "daily 00:00", "host_id": box.ID, "cwd": "athena/instance"},
		"missing here":  {"name": "n", "prompt": "p", "spec": "daily 00:00", "cwd": "/home/ubuntu/athena/instance"},
	} {
		if code, b := c.call("POST", "/api/v1/schedules", in); code < 400 {
			t.Fatalf("%s accepted: %d %s", name, code, b)
		}
	}
	var sc store.Schedule
	c.want("POST", "/api/v1/schedules", map[string]any{"name": "Nightly refresh", "prompt": "refresh", "spec": "daily 00:00",
		"host_id": box.ID, "cwd": "/home/ubuntu/athena/instance", "provider": "claude", "mode": "auto"}, 201, &sc)
	var list []store.Schedule
	c.want("GET", "/api/v1/schedules", nil, 200, &list)
	if len(list) != 1 || list[0].HostID != box.ID || list[0].Cwd != "/home/ubuntu/athena/instance" || list[0].Mode != "auto" {
		t.Fatalf("schedule: %+v", list)
	}
	sc.HostID, sc.Cwd = 0, ""
	c.want("PUT", "/api/v1/schedules/"+itoa(sc.ID), sc, 200, &sc)
	if sc.HostID != 0 {
		t.Fatalf("moved back to this server: %+v", sc)
	}
}

// A recipe can be bound to another machine the same way; its runs start there.
func TestRecipeHost(t *testing.T) {
	s, h, _ := testServer(t)
	c, _ := person(t, s, h, "recipe@example.test", "admin", false)
	box := &store.Host{Name: "athena-box", Target: "ubuntu@example.invalid"}
	if err := s.store.CreateHost(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]map[string]any{
		"unknown host":  {"name": "n", "prompt": "p", "host_id": box.ID + 100},
		"relative path": {"name": "n", "prompt": "p", "host_id": box.ID, "cwd": "athena/instance"},
		"missing here":  {"name": "n", "prompt": "p", "cwd": "/home/ubuntu/athena/instance"},
	} {
		if code, b := c.call("POST", "/api/v1/recipes", in); code < 400 {
			t.Fatalf("%s accepted: %d %s", name, code, b)
		}
	}
	var rc store.Recipe
	c.want("POST", "/api/v1/recipes", map[string]any{"name": "Box health", "prompt": "check", "host_id": box.ID, "cwd": "~/athena", "provider": "claude"}, 201, &rc)
	var list []store.Recipe
	c.want("GET", "/api/v1/recipes", nil, 200, &list)
	if len(list) != 1 || list[0].HostID != box.ID || list[0].Cwd != "~/athena" {
		t.Fatalf("recipe: %+v", list)
	}
	rc.HostID, rc.Cwd = 0, ""
	c.want("PUT", "/api/v1/recipes/"+itoa(rc.ID), rc, 200, &rc)
	if rc.HostID != 0 {
		t.Fatalf("moved back to this server: %+v", rc)
	}
}

func TestClientSourceOnlyAllowsQuickChat(t *testing.T) {
	for claimed, want := range map[string]string{"quick-chat": "quick-chat", "": "web", "ask": "web", "schedule": "web", "link:projects": "web", "Quick-Chat": "web"} {
		if got := clientSource(claimed); got != want {
			t.Errorf("clientSource(%q) = %q, want %q", claimed, got, want)
		}
	}
}

func TestQuickChatRunsHaveTheirOwnOrigin(t *testing.T) {
	for source, want := range map[string]string{"quick-chat": "quick-chat", "web": "pocket-ai", "schedule": "schedule", "": "terminal"} {
		if got := threadOrigin(source, "terminal"); got != want {
			t.Errorf("threadOrigin(%q) = %q, want %q", source, got, want)
		}
	}
}
