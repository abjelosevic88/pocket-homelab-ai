package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseClaudeUsage(t *testing.T) {
	const pre = `{"type":"control_response","response":{"subtype":"success","request_id":"usage-1","response":{"rate_limits_available":true,"rate_limits":`

	// Not the get_usage answer.
	if _, _, ok, _ := parseClaudeUsage([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"init","response":{}}}`)); ok {
		t.Fatal("init answer taken for usage")
	}

	// The full list.
	w, _, ok, err := parseClaudeUsage([]byte(pre + `{"limits":[
		{"kind":"session","percent":2,"resets_at":"a","scope":null},
		{"kind":"weekly_all","percent":23,"resets_at":"b","scope":null},
		{"kind":"weekly_scoped","percent":4,"resets_at":"c","scope":{"model":{"id":null,"display_name":"Fable"},"surface":null}}]}}}}`))
	if !ok || err != nil || len(w) != 3 || w[0].ID != "five_hour" || w[1].Used != 0.23 || w[2].ID != "weekly_scoped:fable" || w[2].Name != "7 days · Fable" {
		t.Fatalf("limits: ok=%v err=%v %+v", ok, err, w)
	}

	// No list: the fixed windows.
	w, _, ok, err = parseClaudeUsage([]byte(pre + `{"limits":[],"five_hour":{"utilization":1,"resets_at":"a"},"seven_day":{"utilization":50,"resets_at":"b"},
		"seven_day_opus":null,"model_scoped":[{"display_name":"Fable","utilization":4,"resets_at":"c"}]}}}}`))
	if !ok || err != nil || len(w) != 3 || w[0].ID != "five_hour" || w[1].Used != 0.5 || w[2].ID != "weekly_scoped:fable" {
		t.Fatalf("fixed windows: ok=%v err=%v %+v", ok, err, w)
	}

	// Nothing at all: an answer, but no windows (ClaudeLimits asks again).
	w, _, ok, err = parseClaudeUsage([]byte(pre + `{"limits":[],"five_hour":null,"seven_day":null}}}}`))
	if !ok || err != nil || len(w) != 0 {
		t.Fatalf("empty: ok=%v err=%v %+v", ok, err, w)
	}
}

func TestClaudeLimitsSkipsBehaviorsAndMCP(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	stdinFile := filepath.Join(dir, "stdin.txt")
	envFile := filepath.Join(dir, "env.txt")
	fake := filepath.Join(dir, "fake-claude")
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + argsFile + `"
printf '%s\n' "$ENABLE_CLAUDEAI_MCP_SERVERS" > "` + envFile + `"
while IFS= read -r line; do
  printf '%s\n' "$line" >> "` + stdinFile + `"
  case "$line" in
    *'"subtype":"get_usage"'*)
      printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"usage-1","response":{"rate_limits_available":true,"rate_limits":{"limits":[{"kind":"weekly_all","percent":42,"resets_at":"2027-01-01T00:00:00Z","scope":null}]}}}}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	callerEnv := make([]string, 1, 2)
	callerEnv[0] = "FOO=bar"
	w, _, err := ClaudeLimits(context.Background(), nil, fake, dir, callerEnv)
	if err != nil {
		t.Fatalf("ClaudeLimits: %v", err)
	}
	if len(w) != 1 || w[0].ID != "seven_day" || w[0].Used != 0.42 {
		t.Fatalf("windows = %+v", w)
	}
	if len(callerEnv) != 1 {
		t.Fatalf("caller env mutated: %v", callerEnv)
	}
	gotArgs, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(gotArgs), "--strict-mcp-config\n--mcp-config\n{\"mcpServers\":{}}\n") {
		t.Fatalf("missing strict MCP args: %q", string(gotArgs))
	}
	gotEnv, _ := os.ReadFile(envFile)
	if strings.TrimSpace(string(gotEnv)) != "false" {
		t.Fatalf("ENABLE_CLAUDEAI_MCP_SERVERS = %q, want false", string(gotEnv))
	}
	gotStdin, _ := os.ReadFile(stdinFile)
	if !strings.Contains(string(gotStdin), `"subtype":"get_usage","skip_behaviors":true`) {
		t.Fatalf("missing skip_behaviors in get_usage: %q", string(gotStdin))
	}
}
