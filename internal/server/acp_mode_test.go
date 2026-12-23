package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// The first prompt stays open while the user switches permissions. The CLI
// refuses Plan and confirms the native mode shared by Accept edits and Full access.
const fakeNeon = `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/^{"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*) result='{"protocolVersion":1}' ;;
    *'"method":"session/new"'*)
      touch "$TEST_DIR/opening"
      while [ ! -f "$TEST_DIR/ready" ]; do sleep 0.01; done
      result='{"sessionId":"neon","configOptions":[{"id":"mode","category":"mode","type":"select","currentValue":"default"}]}' ;;
    *'"method":"session/prompt"'*)
      printf '%s\n' '{"jsonrpc":"2.0","id":99,"method":"session/request_permission","params":{"toolCall":{"toolCallId":"cmd","kind":"execute","title":"ls"},"options":[{"optionId":"yes","kind":"allow_once"}]}}'
      continue ;;
    *'"method":"session/set_config_option"'*)
      printf '%s\n' "$line" >> "$TEST_DIR/modes"
      case "$line" in
        *'"value":"default"'*)
          printf '%s\n' '{"jsonrpc":"2.0","id":'"$id"',"result":{"configOptions":[{"id":"mode","category":"mode","type":"select","currentValue":"default"}]}}'
          printf '%s\n' '{"jsonrpc":"2.0","id":100,"method":"session/request_permission","params":{"toolCall":{"toolCallId":"cmd2","kind":"execute","title":"pwd"},"options":[{"optionId":"yes","kind":"allow_once"}]}}'
          continue ;;
        *'"value":"plan"'*) printf '%s\n' '{"jsonrpc":"2.0","id":'"$id"',"error":{"code":-32602,"message":"mode unavailable"}}'; continue ;;
      esac
      result='{"configOptions":[{"id":"mode","category":"mode","type":"select","currentValue":"accept-edits"}]}' ;;
    *'"id":99'*) printf '%s\n' "$line" > "$TEST_DIR/answer"; continue ;;
    *) continue ;;
  esac
  printf '%s\n' '{"jsonrpc":"2.0","id":'"$id"',"result":'"$result"'}'
done
`

func TestNeonLivePermissions(t *testing.T) {
	s, h, root := testServer(t)
	owner, u := person(t, s, h, "neon@example.test", "member", true)
	bin := filepath.Join(root, "agy")
	if err := os.WriteFile(bin, []byte(fakeNeon), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTIGRAVITY_BIN", bin)
	t.Setenv("TEST_DIR", root)
	th := &store.Thread{ID: "test-neon", UserID: u.ID, Provider: "antigravity", Mode: "default", Cwd: root}
	if err := s.store.CreateThread(context.Background(), th); err != nil {
		t.Fatal(err)
	}
	defer s.rt.stop(th.ID)
	path := "/api/v1/threads/" + th.ID
	wait := func(check func() bool) {
		t.Helper()
		for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if check() {
				return
			}
		}
		t.Fatal("timed out waiting for fake agent")
	}
	go s.sendStarting(th.ID, "u1", agent.Input{Text: "hi"})
	wait(func() bool { _, err := os.Stat(filepath.Join(root, "opening")); return err == nil })
	time.AfterFunc(100*time.Millisecond, func() { _ = os.WriteFile(filepath.Join(root, "ready"), nil, 0600) })
	owner.want("PATCH", path, map[string]string{"mode": "accept-edits"}, 200, nil)
	wait(func() bool {
		r := s.rt.get(th.ID)
		if r == nil {
			return false
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.pending) == 1
	})
	log, _ := os.ReadFile(filepath.Join(root, "modes"))
	if !strings.Contains(string(log), `"value":"accept-edits"`) {
		t.Errorf("startup lost the mode change: %s", log)
	}
	owner.want("PATCH", path, map[string]string{"mode": "accept-edits"}, 200, nil)
	log, _ = os.ReadFile(filepath.Join(root, "modes"))
	if strings.Count(string(log), `"value":"accept-edits"`) != 2 {
		t.Fatalf("reselecting a permission did not reach the agent: %s", log)
	}
	owner.want("PATCH", path, map[string]string{"mode": "plan"}, 409, nil)
	if got, err := s.store.GetThreadAny(context.Background(), th.ID); err != nil || got.Mode != "accept-edits" {
		t.Fatalf("mode after refusal: %+v %v", got, err)
	}
	owner.want("PATCH", path, map[string]string{"mode": "full-access"}, 200, nil)
	wait(func() bool {
		b, _ := os.ReadFile(filepath.Join(root, "answer"))
		return strings.Contains(string(b), `"optionId":"yes"`)
	})
	// The agent acknowledges Auto but reports it stayed in accept-edits.
	owner.want("PATCH", path, map[string]string{"mode": "auto"}, 409, nil)
	// Returning to Default must stop automatic approvals in the same turn,
	// even if a command arrives immediately after the mode acknowledgement.
	owner.want("PATCH", path, map[string]string{"mode": "default"}, 200, nil)
	wait(func() bool {
		r := s.rt.get(th.ID)
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.pending["rq-100"]
	})
}
