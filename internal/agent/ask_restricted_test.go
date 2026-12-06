package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Pocket Ask on an ACP agent: a shell command it asks about is refused by
// Pocket AI itself (its "reject" option), never put to the person, and its
// permissions cannot be widened.
func TestACPAskRefusesOtherTools(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-acp")
	if err := os.WriteFile(bin, []byte(fakeACP), 0o755); err != nil {
		t.Fatal(err)
	}
	read := func(k string) string { b, _ := os.ReadFile(filepath.Join(dir, k)); return string(b) }
	env := []string{"NEW_FILE=" + filepath.Join(dir, "new"), "PROMPT_FILE=" + filepath.Join(dir, "prompt"), "ANSWER_FILE=" + filepath.Join(dir, "answer")}
	mcp := filepath.Join(dir, "mcp.json")
	_ = os.WriteFile(mcp, []byte(`{"mcpServers":{"pocket":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer k"}}}}`), 0o600)
	r := newRec()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := StartACP(ctx, ACPAgent{ID: "fake", Name: "Fake", Bin: bin}, Options{Cwd: dir, Env: env, MCPConfig: mcp, Restricted: true}, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMode("yolo"); err == nil {
		t.Fatal("an Ask chat changed its permissions")
	}
	if err := s.Send(Input{Text: "list files"}); err != nil {
		t.Fatal(err)
	}
	r.wait(t, func() bool { return len(r.turns) == 1 })
	if !strings.Contains(read("answer"), `"optionId":"r1"`) {
		t.Fatalf("answer %s", read("answer"))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) != 0 {
		t.Fatalf("the person was asked: %+v", r.reqs)
	}
}

func TestACPRefusal(t *testing.T) {
	if o := acpRefusal([]acpPermOption{{OptionID: "a", Kind: "allow_once"}, {OptionID: "n", Kind: "reject_always"}}); o["optionId"] != "n" {
		t.Fatalf("%v", o)
	}
	if o := acpRefusal([]acpPermOption{{OptionID: "a", Kind: "allow_once"}}); o["outcome"] != "cancelled" {
		t.Fatalf("%v", o)
	}
}

// fakeCodexAsk records thread/start, then asks to run a command and writes
// Pocket AI's answer down.
const fakeCodexAsk = `#!/usr/bin/env python3
import sys, json, os
out = os.environ["OUT"]
for line in sys.stdin:
    m = json.loads(line)
    if "method" not in m:
        open(out + "/answer", "w").write(json.dumps(m))
        print(json.dumps({"method": "turn/completed", "params": {"threadId": "t1", "turn": {"id": "T1", "status": "completed"}}}), flush=True)
        continue
    method = m["method"]; p = m.get("params", {})
    if "id" not in m:
        continue
    result = {}
    if method == "thread/start":
        open(out + "/start", "w").write(json.dumps(p))
        result = {"thread": {"id": "t1"}, "model": "gpt-5.5"}
    elif method == "turn/start":
        result = {"turn": {"id": "T1"}}
    print(json.dumps({"id": m["id"], "result": result}), flush=True)
    if method == "turn/start":
        print(json.dumps({"id": 99, "method": "item/commandExecution/requestApproval", "params": {"threadId": "t1", "command": "cat /etc/passwd"}}), flush=True)
`

// Pocket Ask on Codex: the Pocket tools and nothing else (no shell, web
// search, browser, apps or the login's MCP servers), read-only, and a
// command it asks to run is declined without asking the person.
func TestCodexAskLockedDown(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-codex")
	if err := os.WriteFile(bin, []byte(fakeCodexAsk), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "codex-home")
	_ = os.MkdirAll(home, 0o700)
	_ = os.WriteFile(filepath.Join(home, "config.toml"), []byte("[mcp_servers.github]\ncommand = \"gh\"\n[mcp_servers.pocket]\ncommand = \"old\"\n"), 0o600)
	mcp := filepath.Join(dir, "mcp.json")
	_ = os.WriteFile(mcp, []byte(`{"mcpServers":{"pocket":{"type":"http","url":"http://127.0.0.1:9/mcp","headers":{"Authorization":"Bearer k"}}}}`), 0o600)
	r := newRec()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := StartCodex(ctx, Options{Bin: bin, Cwd: dir, Env: []string{"OUT=" + dir, "CODEX_HOME=" + home}, MCPConfig: mcp, Restricted: true, Mode: "read-only"}, r)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start, _ := os.ReadFile(filepath.Join(dir, "start"))
	for _, want := range []string{`"sandbox": "read-only"`, `"features.shell_tool": false`, `"features.unified_exec": false`, `"web_search": "disabled"`,
		`"features.apps": false`, `"mcp_servers.github.enabled": false`, `"mcp_servers.pocket": {`} {
		if !strings.Contains(string(start), want) {
			t.Fatalf("thread/start lacks %s: %s", want, start)
		}
	}
	if strings.Contains(string(start), `"mcp_servers.pocket.enabled"`) {
		t.Fatalf("Pocket's own server turned off: %s", start)
	}
	if err := s.SetMode("full-access"); err == nil {
		t.Fatal("an Ask chat changed its permissions")
	}
	if err := s.Send(Input{Text: "who am I"}); err != nil {
		t.Fatal(err)
	}
	r.wait(t, func() bool { _, err := os.Stat(filepath.Join(dir, "answer")); return err == nil })
	answer, _ := os.ReadFile(filepath.Join(dir, "answer"))
	if !strings.Contains(string(answer), `"decision": "decline"`) {
		t.Fatalf("answer %s", answer)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) != 0 {
		t.Fatalf("the person was asked: %+v", r.reqs)
	}
}
