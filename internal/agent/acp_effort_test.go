package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeACPLevels has a model and a thinking level as config options (as
// Antigravity does); switching to model m2 changes the levels it offers.
const fakeACPLevels = `#!/bin/sh
read init
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{},"authMethods":[]}}'
read new
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s-1","configOptions":[{"id":"model","category":"model","type":"select","currentValue":"m1","options":[{"value":"m1","name":"M1"},{"value":"m2","name":"M2"}]},{"id":"tl","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low"},{"value":"high"}]}]}}'
read setmodel
printf '%s\n' "$setmodel" >> "$SET_FILE"
printf '%s\n' '{"jsonrpc":"2.0","id":3,"result":{"configOptions":[{"id":"model","category":"model","type":"select","currentValue":"m2","options":[{"value":"m1"},{"value":"m2"}]},{"id":"tl","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low"},{"value":"high"},{"value":"xhigh"}]}]}}'
read setlevel
printf '%s\n' "$setlevel" >> "$SET_FILE"
printf '%s\n' '{"jsonrpc":"2.0","id":4,"result":{}}'
read more
`

func TestACPThinkingLevel(t *testing.T) {
	var info acpSessionInfo
	_ = json.Unmarshal([]byte(`{"configOptions":[{"id":"tl","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low"},{"value":"medium"},{"value":"high"},{"value":"xhigh"}]}]}`), &info)
	if list, cur := info.efforts(); strings.Join(list, ",") != "low,medium,high,xhigh" || cur != "high" {
		t.Fatalf("efforts %v %q", list, cur)
	}
	if list, cur := (&acpSessionInfo{}).efforts(); len(list) != 0 || list == nil || cur != "" {
		t.Fatalf("no levels: %v %q", list, cur)
	}

	// the level is set after the model, from the levels that model has
	// (xhigh only exists for m2)
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-acp")
	if err := os.WriteFile(bin, []byte(fakeACPLevels), 0o755); err != nil {
		t.Fatal(err)
	}
	set := filepath.Join(dir, "set")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newRec()
	s, err := StartACP(ctx, ACPAgent{ID: "fake", Name: "Fake", Bin: bin}, Options{Cwd: dir, Env: []string{"SET_FILE=" + set}, Model: "m2", Effort: "xhigh"}, r)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b, _ := os.ReadFile(set)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"configId":"model","sessionId":"s-1","value":"m2"`) || !strings.Contains(lines[1], `"configId":"tl","sessionId":"s-1","value":"xhigh"`) {
		t.Fatalf("set calls:\n%s\nitems: %+v", b, r.items)
	}
}
