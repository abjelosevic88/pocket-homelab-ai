package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A protocol fixture, not a model run: an app-server that writes what the
// thread started with and answers each turn with one message (or, in the
// "asks" scenario, with a request to run a command).
func codexTextFixture(t *testing.T, scenario string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin = filepath.Join(dir, "codex")
	log = filepath.Join(dir, "start.json")
	script := `#!/usr/bin/env python3
import sys,json
scenario='` + scenario + `'
def note(method, params): print(json.dumps({'method':method,'params':params}),flush=True)
for line in sys.stdin:
 m=json.loads(line)
 if 'id' not in m: continue
 method=m['method']; p=m.get('params',{})
 result={}
 if method=='thread/start':
  open('` + log + `','w').write(json.dumps(p)); result={'thread':{'id':'t1'},'model':p.get('model','')}
 elif method=='turn/start': result={'turn':{'id':'T1'}}
 print(json.dumps({'id':m['id'],'result':result}),flush=True)
 if method=='turn/start':
  note('turn/started',{'threadId':'t1','turn':{'id':'T1'}})
  if scenario=='asks':
   print(json.dumps({'id':99,'method':'item/commandExecution/requestApproval','params':{'threadId':'t1','turnId':'T1','itemId':'c1','command':'cat ~/.ssh/id_rsa'}}),flush=True)
   continue
  note('item/completed',{'threadId':'t1','item':{'type':'agentMessage','id':'a1','text':'Hello from Codex'}})
  note('turn/completed',{'threadId':'t1','turn':{'id':'T1','status':'completed'}})
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func TestCompleteInputCodexIsTextOnly(t *testing.T) {
	bin, log := codexTextFixture(t, "answer")
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"gpt-5\"\n[mcp_servers.github]\ncommand = \"gh-mcp\"\n[mcp_servers.pocket-notes]\nurl = \"http://x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	text, _, err := CompleteInput(ctx, "codex", Options{Bin: bin, Cwd: t.TempDir(), Model: "gpt-5.5", Effort: "low", SystemPrompt: "Be brief.", Env: []string{"CODEX_HOME=" + home}}, Input{Text: "hi"})
	if err != nil || text != "Hello from Codex" {
		t.Fatalf("answer %q, %v", text, err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Ephemeral bool           `json:"ephemeral"`
		Sandbox   string         `json:"sandbox"`
		Model     string         `json:"model"`
		Dev       string         `json:"developerInstructions"`
		Config    map[string]any `json:"config"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if !p.Ephemeral || p.Sandbox != "read-only" || p.Model != "gpt-5.5" || !strings.HasPrefix(p.Dev, "Be brief.\n") {
		t.Fatalf("thread/start: %s", raw)
	}
	for k, want := range map[string]any{"web_search": "disabled", "features.apps": false, "mcp_servers.github.enabled": false, "mcp_servers.pocket-notes.enabled": false} {
		if p.Config[k] != want {
			t.Fatalf("config %s = %v, want %v (%s)", k, p.Config[k], want, raw)
		}
	}
}

func TestCompleteInputCodexRefusesTools(t *testing.T) {
	bin, _ := codexTextFixture(t, "asks")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err := CompleteInput(ctx, "codex", Options{Bin: bin, Cwd: t.TempDir(), Env: []string{"CODEX_HOME=" + t.TempDir()}}, Input{Text: "read my keys"})
	if err == nil || !strings.Contains(err.Error(), "unavailable tool") {
		t.Fatalf("a command request must end the generation, got %v", err)
	}
}

func TestCompleteInputUnknownProvider(t *testing.T) {
	if _, _, err := CompleteInput(context.Background(), "nope", Options{}, Input{Text: "x"}); err == nil {
		t.Fatal("unknown provider accepted")
	}
	if _, _, err := CompleteInput(context.Background(), "antigravity", Options{}, Input{Text: "x"}); err == nil {
		t.Fatal("antigravity inference backend accepted")
	}
}
