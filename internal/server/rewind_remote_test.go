package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// A Claude conversation on another machine is rewound there: pocket-hold
// lists the messages of its session file and writes the cut copy next to it.
// The file itself (megabytes, over a connection that may be slow) is neither
// read here nor written back.
func TestRemoteClaudeRewindCutsOnTheMachine(t *testing.T) {
	t.Setenv("POCKET_HOLD", "") // main_test.go turns pocket-hold off for the other tests
	s, h, root := testServer(t)
	_, u := person(t, s, h, "remote-claude-rewind@example.test", "admin", true)
	ctx := t.Context()
	th := thread(t, s, u.ID, root)
	box := &store.Host{Name: "remote-test", Target: "remote-test.invalid"}
	if err := s.store.CreateHost(ctx, box); err != nil {
		t.Fatal(err)
	}
	th.HostID, th.ProviderSessionID = box.ID, "original"

	// the machine: a home with the session file, pocket-hold, and an ssh that
	// runs the command here and keeps what it was asked
	home, bin := t.TempDir(), t.TempDir()
	hold := filepath.Join(bin, "pocket-hold")
	build := exec.Command("go", "build", "-o", hold, "../../cmd/pocket-hold")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	asked := filepath.Join(bin, "asked")
	ssh := "#!/bin/sh\nwhile [ $# -gt 0 ] && [ \"$1\" != -- ]; do shift; done; shift\nprintf '%s\\n' \"$*\" >> " + asked + "\nHOME=" + home + " exec /bin/sh -c \"$*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	holders.mu.Lock()
	holders.at[box.ID] = holderPath{path: hold}
	holders.mu.Unlock()
	t.Cleanup(func() { forgetHolder(box.ID) })

	dir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, row := range []map[string]any{
		{"type": "user", "uuid": "one", "message": map[string]any{"content": "first"}},
		{"type": "user", "uuid": "t1", "message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "x", "content": strings.Repeat("TOOL OUTPUT ", 5000)}}}},
		{"type": "assistant", "uuid": "r1", "message": map[string]any{"content": []map[string]any{{"type": "text", "text": "FIRST REPLY"}}}},
		{"type": "user", "uuid": "two", "message": map[string]any{"content": "second"}},
		{"type": "assistant", "uuid": "r2", "message": map[string]any{"content": []map[string]any{{"type": "text", "text": "FUTURE"}}}},
	} {
		row["sessionId"] = "original"
		data, _ := json.Marshal(row)
		log.Write(data)
		log.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "original.jsonl"), []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	users := []agent.Item{{Key: "p1", Kind: "user", Text: "first"}, {Key: "p2", Kind: "user", Text: "second"}}
	sid, err := s.rewindRemoteClaude(ctx, th, users)
	if err != nil || sid == "" || sid == "original" {
		t.Fatalf("session %q: %v", sid, err)
	}
	cut, err := os.ReadFile(filepath.Join(dir, sid+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if c := string(cut); !strings.Contains(c, "FIRST REPLY") || !strings.Contains(c, "TOOL OUTPUT") || strings.Contains(c, "FUTURE") ||
		strings.Contains(c, `"uuid":"two"`) || strings.Contains(c, `"sessionId":"original"`) || !strings.Contains(c, `"sessionId":"`+sid+`"`) {
		t.Fatalf("wrong copy: %.300s", c)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "original.jsonl")); string(b) != log.String() {
		t.Fatal("the original changed")
	}
	log1, _ := os.ReadFile(asked)
	if n := strings.Count(string(log1), "\n"); n != 2 {
		t.Fatalf("%d commands for a rewind, want 2 (list the messages, write the copy): %s", n, log1)
	}

	// the first message: nothing earlier, a fresh session and no copy
	if sid, err := s.rewindRemoteClaude(ctx, th, users[:1]); err != nil || sid != "" {
		t.Fatalf("first message: %q %v", sid, err)
	}
	// a session that is not there says so
	th.ProviderSessionID = "missing"
	if _, err := s.rewindRemoteClaude(ctx, th, users); err == nil || !strings.Contains(err.Error(), "is not on remote-test") {
		t.Fatalf("missing session: %v", err)
	}
	// without pocket-hold there, the file is copied here and back as before
	th.ProviderSessionID = "original"
	holders.mu.Lock()
	holders.at[box.ID] = holderPath{path: filepath.Join(bin, "gone")}
	holders.mu.Unlock()
	sid2, err := s.rewindRemoteClaude(ctx, th, users)
	if err != nil || sid2 == "" || sid2 == sid {
		t.Fatalf("fallback: %q %v", sid2, err)
	}
	if cut2, _ := os.ReadFile(filepath.Join(dir, sid2+".jsonl")); strings.ReplaceAll(string(cut2), sid2, sid) != string(cut) {
		t.Fatal("the copy made here differs from the one made there")
	}
}
