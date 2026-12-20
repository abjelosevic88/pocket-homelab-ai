package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

func TestSplitEngineModel(t *testing.T) {
	for id, want := range map[string][2]string{
		"sonnet":                      {"claude", "sonnet"},
		"claude-opus-4-5[1m]":         {"claude", "claude-opus-4-5[1m]"},
		"codex/gpt-5.5":               {"codex", "gpt-5.5"},
		"opencode/openrouter/kimi-k2": {"opencode", "openrouter/kimi-k2"},
		"gemini/default":              {"gemini", "default"},
		"us.anthropic/x":              {"claude", "us.anthropic/x"}, // not an engine: a Claude id
		"codex/":                      {"claude", "codex/"},
	} {
		if p, m := splitEngineModel(id); p != want[0] || m != want[1] {
			t.Errorf("%s → %s %s, want %v", id, p, m, want)
		}
	}
}

// Apps get Claude unless the person or the app picks another engine: the
// person's default for all apps, their default for one app, the model the
// app names itself, each over the one before.
func TestInferenceOtherEngines(t *testing.T) {
	s, h, root := testServer(t)
	personal, user := person(t, s, h, "engines@example.test", "admin", true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/links/incoming" { // the apps linked to Pocket AI (Core 0.61.0)
			if r.Header.Get("Authorization") != "Bearer app" || r.URL.Query().Get("scope") != core.InferenceScope || r.URL.Query().Get("user") != "engines@example.test" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode([]map[string]any{{"app": "bookshelf", "name": "Pocket Bookshelf", "on": true},
				{"app": "money", "name": "Pocket Money", "on": false, "detail": "Switched off"}})
			return
		}
		var input struct {
			Token string `json:"token"`
		}
		json.NewDecoder(r.Body).Decode(&input)
		app := map[string]any{"id": 7, "slug": "flows", "name": "Pocket Flows"}
		if input.Token == "pcx_money" {
			app = map[string]any{"id": 8, "slug": "money", "name": "Pocket Money"}
		}
		json.NewEncoder(w).Encode(map[string]any{"active": true, "kind": "delegated", "scope": core.InferenceScope, "audience": "ai", "app": app,
			"user": map[string]any{"id": 123, "sub": "engines-person", "email": "engines@example.test", "name": "Engines"}})
	}))
	defer upstream.Close()
	s.core = core.New(upstream.URL, core.Options{DB: s.store.DB, Token: "app"})
	s.cfg.CoreURL = upstream.URL

	// a turn on either CLI leaves a mark: nothing an app asks may start one
	ran := filepath.Join(root, "cli-turn-ran")
	claude := filepath.Join(root, "fake-claude")
	if err := os.WriteFile(claude, []byte(`#!/usr/bin/env python3
import sys,json
args=sys.argv[1:]
if args == ['--version']:
    print('test (Claude Code)'); sys.exit(0)
for line in sys.stdin:
    m=json.loads(line)
    if m.get('type')=='control_request' and m.get('request_id')=='probe':
        print(json.dumps({'type':'control_response','response':{'request_id':'probe','response':{'models':[{'value':'sonnet','displayName':'Test Sonnet','supportedEffortLevels':['low','medium','high']}]}}}),flush=True)
        continue
    if m.get('type')=='user':
        open('`+ran+`','w').write('claude')
        break
`), 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.ClaudeBin = claude
	codex := filepath.Join(root, "fake-codex")
	if err := os.WriteFile(codex, []byte(`#!/usr/bin/env python3
import sys
open('`+ran+`','w').write('codex')
`), 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.CodexBin = codex
	s.provMu.Lock()
	s.provList = []agent.Provider{
		{ID: "claude", Name: "Claude Code", Available: true},
		{ID: "codex", Name: "Codex", Available: true, Models: []agent.Model{{ID: "gpt-5.5", Name: "GPT-5.5", Efforts: []string{"low", "medium", "high"}}}},
		{ID: "antigravity", Name: "Antigravity CLI", Available: true, Models: []agent.Model{{ID: "gemini-4-neon", Name: "Gemini 4 Neon"}}},
		{ID: "gemini", Name: "Gemini CLI", Available: true, Models: []agent.Model{{ID: "gemini-3-pro", Name: "Gemini 3 Pro"}}},
	}
	s.provAt = time.Now()
	s.provBins = s.cliTargets()
	s.provMu.Unlock()

	flows := &client{t: t, h: h, token: "pcx_flows"}
	money := &client{t: t, h: h, token: "pcx_money"}
	// no API key: every request is refused, whichever model it names, and no
	// engine the person is signed in to answers instead
	refused := func(c *client, body string) {
		t.Helper()
		code, out := c.do("POST", "/api/v1/inference", "application/json", []byte(body))
		if code != 403 || !strings.Contains(string(out), `"code":"api_key_required"`) {
			t.Fatalf("%s: %d %s", body, code, out)
		}
		if b, err := os.ReadFile(ran); err == nil {
			t.Fatalf("%s ran on the person's %s login", body, b)
		}
	}
	code, body := flows.do("GET", "/api/v1/inference/models", "", nil)
	var list core.InferenceModels
	if err := json.Unmarshal(body, &list); err != nil || code != 200 || list.DefaultModel != "sonnet" || len(list.Models) != 0 {
		t.Fatalf("models: %d %s", code, body)
	}
	for _, m := range []string{"", "sonnet", "codex/gpt-5.5", "gemini/gemini-3-pro", "antigravity/gemini-4-neon"} {
		refused(flows, `{"prompt":"hi","model":"`+m+`"}`)
	}
	refused(money, `{"prompt":"hi"}`)

	// the apps that asked are offered a default of their own
	code, body = personal.do("GET", "/api/v1/settings/app-models", "", nil)
	// Core's linked apps come first, before they ever asked; one whose link is off says so
	if code != 200 || !strings.Contains(string(body), `{"slug":"flows","name":"Pocket Flows","model":""}`) || !strings.Contains(string(body), `"codex/gpt-5.5":"codex"`) ||
		!strings.Contains(string(body), `{"slug":"bookshelf","name":"Pocket Bookshelf","model":""}`) || !strings.Contains(string(body), `{"slug":"money","name":"Pocket Money","model":"","off":"Switched off"}`) {
		t.Fatalf("app defaults catalog: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_models":{"flows":"codex/gpt-5.5"}}`))
	if code != 200 {
		t.Fatalf("save app default: %d %s", code, body)
	}
	code, body = flows.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"default_model":"codex/gpt-5.5"`) {
		t.Fatalf("an app sees its own default: %d %s", code, body)
	}
	refused(flows, `{"prompt":"hi"}`)

	// the default for all apps can be another engine too, with its effort
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"codex/gpt-5.5","app_effort":"high"}`))
	if code != 200 {
		t.Fatalf("save default: %d %s", code, body)
	}
	// back to the default for all apps; unknown models, apps and Antigravity are refused
	for _, bad := range []string{`{"app_models":{"flows":"codex/gpt-9"}}`, `{"app_models":{"flows":"antigravity/gemini-4-neon"}}`, `{"app_model":"antigravity/gemini-4-neon"}`, `{"app_models":{"Bad Slug":"sonnet"}}`, `{"phases_model":"codex/gpt-5.5"}`} {
		if code, body := personal.do("PUT", "/api/v1/settings", "application/json", []byte(bad)); code != 400 {
			t.Fatalf("accepted %s: %d %s", bad, code, body)
		}
	}
	if code, body := personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_models":{"flows":""},"app_model":""}`)); code != 200 {
		t.Fatalf("clear: %d %s", code, body)
	}
	st, _ := s.store.GetSettings(t.Context(), user.ID)
	if len(st.AppModels) != 0 || st.AppSeen["money"] != "Pocket Money" || st.AppSeen["flows"] != "Pocket Flows" {
		t.Fatalf("stored: %+v %+v", st.AppModels, st.AppSeen)
	}
	// another engine's login for apps is its own setting; Claude's stays app_account_id
	if code, body := personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_accounts":{"codex":0}}`)); code != 200 || !strings.Contains(string(body), `"app_accounts":{"codex":0}`) {
		t.Fatalf("save codex login for apps: %d %s", code, body)
	}
	for _, bad := range []string{`{"app_accounts":{"claude":0}}`, `{"app_accounts":{"antigravity":0}}`, `{"app_accounts":{"codex":999}}`, `{"app_accounts":{"nope":0}}`} {
		if code, body := personal.do("PUT", "/api/v1/settings", "application/json", []byte(bad)); code != 400 {
			t.Fatalf("accepted %s: %d %s", bad, code, body)
		}
	}
	if code, body := personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_accounts":{"codex":-1}}`)); code != 200 || !strings.Contains(string(body), `"app_accounts":{}`) {
		t.Fatalf("follow chat login: %d %s", code, body)
	}
	// side questions run on Claude even when apps default to another engine
	st.AppModel = "codex/gpt-5.5"
	if got := appClaudeModel(st); got != "sonnet" {
		t.Fatalf("side question model %q", got)
	}
}
