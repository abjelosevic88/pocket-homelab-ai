package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

func TestInferenceScopeAndIsolation(t *testing.T) {
	s, h, root := testServer(t)
	personal, user := person(t, s, h, "inference@example.test", "member", true)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Token string `json:"token"`
		}
		json.NewDecoder(r.Body).Decode(&input)
		scope, audience, kind := core.InferenceScope, "ai", "delegated"
		switch input.Token {
		case "pcx_wrong_scope":
			scope = "threads:read"
		case "pcx_wrong_audience":
			audience = "money"
		case "pcx_not_delegated":
			kind = "user"
		}
		json.NewEncoder(w).Encode(map[string]any{"active": input.Token != "pcx_revoked", "kind": kind, "scope": scope, "audience": audience,
			"user": map[string]any{"id": 123, "sub": "inference-person", "email": "inference@example.test", "name": "Inference"}})
	}))
	defer upstream.Close()
	s.core = core.New(upstream.URL, core.Options{DB: s.store.DB, Token: "app"})
	// The catalog for Settings is read from the person's Claude login; a turn
	// on it leaves a mark, because nothing an app asks may ever start one.
	bin := filepath.Join(root, "fake-claude")
	ran := filepath.Join(root, "claude-turn-ran")
	script := `#!/usr/bin/env python3
import sys,json
args=sys.argv[1:]
if args == ['--version']:
    print('test (Claude Code)')
    sys.exit(0)
for line in sys.stdin:
    m=json.loads(line)
    if m.get('type')=='control_request' and m.get('request_id')=='probe':
        print(json.dumps({'type':'control_response','response':{'request_id':'probe','response':{'models':[{'value':'default','displayName':'Default'},{'value':'sonnet','displayName':'Test Sonnet','supportedEffortLevels':['low','medium','high']},{'value':'opus','displayName':'Test Opus','supportedEffortLevels':['low','medium','high']},{'value':'legacy','displayName':'Legacy'}]}}}),flush=True)
        continue
    if m.get('type')=='user':
        open('` + ran + `','w').write('x')
        break
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	s.cfg.ClaudeBin = bin
	for _, token := range []string{"", personal.token, "pcx_wrong_scope", "pcx_wrong_audience", "pcx_not_delegated", "pcx_revoked"} {
		c := &client{t: t, h: h, token: token}
		code, body := c.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"private","json":true}`))
		if code != 401 && code != 403 {
			t.Fatalf("%q bypassed inference auth: %d %s", token, code, body)
		}
		code, body = c.do("GET", "/api/v1/inference/models", "", nil)
		if code != 401 && code != 403 {
			t.Fatalf("%q bypassed model auth: %d %s", token, code, body)
		}

	}
	c := &client{t: t, h: h, token: "pcx_valid"}
	// No API key: an app gets no answer, pressed or by itself, and is told
	// where a key is added. The person's Claude login is not used for it.
	pic := base64.StdEncoding.EncodeToString([]byte("\xff\xd8\xff\xe0 not really a jpeg"))
	refused := func(req string) {
		t.Helper()
		code, body := c.do("POST", "/api/v1/inference", "application/json", []byte(req))
		if code != 403 || !strings.Contains(string(body), `"code":"api_key_required"`) || !strings.Contains(string(body), "/settings/app-defaults#api-key") {
			t.Fatalf("without a key %s: %d %s", req, code, body)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Fatalf("%s ran on the person's Claude login", req)
		}
	}
	refused(`{"system":"Return JSON","prompt":"private","json":true}`)
	refused(`{"prompt":"private","background":true}`)
	refused(`{"prompt":"private","model":"opus"}`)
	refused(`{"prompt":"what is this","json":true,"images":[{"mime":"image/jpeg","data":"` + pic + `"}]}`)
	var code int
	var body []byte

	// bad pictures are refused before anything else
	for _, bad := range []string{`[{"mime":"image/bmp","data":"` + pic + `"}]`, `[{"mime":"image/png","data":"%%%"}]`, `[{"mime":"image/png","data":"a"},{"mime":"image/png","data":"a"},{"mime":"image/png","data":"a"},{"mime":"image/png","data":"a"},{"mime":"image/png","data":"a"}]`} {
		code, body = c.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","images":`+bad+`}`))
		if code != 400 {
			t.Fatalf("accepted bad images %s: %d %s", bad, code, body)
		}
	}

	// an unreadable request says why, not that it is too long (Flows issue #2)
	for req, want := range map[string]string{
		`{"prompt":"x","from_the_future":true}`: `does not know the field \"from_the_future\"`,
		`{"prompt":`:                            "not valid JSON",
		`{"prompt":" "}`:                        "provide a prompt",
	} {
		code, body = c.do("POST", "/api/v1/inference", "application/json", []byte(req))
		if code != 400 || !strings.Contains(string(body), want) || strings.Contains(string(body), "300,000") {
			t.Fatalf("bad request %s: %d %s", req, code, body)
		}
	}

	// the model list is what the keys bring: nothing yet, and the address for a key
	code, body = c.do("GET", "/api/v1/inference/models", "", nil)
	var catalog struct {
		core.InferenceModels
		APIKey   bool   `json:"api_key"`
		SetupURL string `json:"setup_url"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil || code != 200 || len(catalog.Models) != 0 || !strings.Contains(string(body), `"models":[]`) ||
		catalog.DefaultModel != "sonnet" || catalog.APIKey || !strings.HasSuffix(catalog.SetupURL, "/settings/app-defaults#api-key") {
		t.Fatalf("models without a key: %d %s", code, body)
	}
	settingsBefore, _ := s.store.GetSettings(t.Context(), user.ID)
	settingsBefore.Claude.Model = "opus"
	if err := s.store.SaveSettings(t.Context(), user.ID, settingsBefore); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"--help", "opus;echo-secret"} {
		input, _ := json.Marshal(map[string]string{"prompt": "private", "model": model})
		refused(string(input))
	}

	// A personal central default takes precedence over chat defaults, but an app
	// override still wins. All changes go through the real settings API.
	code, body = personal.do("GET", "/api/v1/settings/app-models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"claude_default_model":"opus"`) {
		t.Fatalf("personal catalog: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"sonnet"}`))
	if code != 200 || !strings.Contains(string(body), `"app_model":"sonnet"`) {
		t.Fatalf("save central default: %d %s", code, body)
	}
	saved, _ := s.store.GetSettings(t.Context(), user.ID)
	if saved.AppModel != "sonnet" || saved.Claude.Model != "opus" {
		t.Fatalf("central preference changed chat defaults: %+v", saved)
	}

	code, body = personal.do("GET", "/api/v1/settings/app-models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"sonnet":["low","medium","high"]`) {
		t.Fatalf("effort catalog missing: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_effort":"high"}`))
	if code != 200 || !strings.Contains(string(body), `"app_effort":"high"`) {
		t.Fatalf("save effort: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"enter_sends":false}`))
	if code != 200 || !strings.Contains(string(body), `"app_effort":"high"`) {
		t.Fatalf("partial update lost effort: %d %s", code, body)
	}
	effortPeer, _ := person(t, s, h, "effort-peer@example.test", "member", true)
	code, body = effortPeer.do("GET", "/api/v1/settings", "", nil)
	if code != 200 || !strings.Contains(string(body), `"app_effort":""`) {
		t.Fatalf("effort leaked to another user: %d %s", code, body)
	}
	for _, effort := range []string{"max", "nonsense", "high\n--tools"} {
		input, _ := json.Marshal(map[string]string{"app_effort": effort})
		code, raw := personal.do("PUT", "/api/v1/settings", "application/json", input)
		if code != 400 {
			t.Fatalf("accepted unsupported effort %q: %d %s", effort, code, raw)
		}
	}
	saved, _ = s.store.GetSettings(t.Context(), user.ID)
	if saved.AppEffort != "high" {
		t.Fatal("invalid updates or app override changed shared effort")
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"legacy"}`))
	if code != 200 || !strings.Contains(string(body), `"app_effort":""`) {
		t.Fatalf("model change left unsupported effort: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"sonnet","app_effort":""}`))
	if code != 200 {
		t.Fatalf("reset effort: %d %s", code, body)
	}
	code, body = c.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"default_model":"sonnet"`) {
		t.Fatalf("apps did not see central default: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"enter_sends":false}`))
	if code != 200 || !strings.Contains(string(body), `"app_model":"sonnet"`) {
		t.Fatalf("partial update lost central preference: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"not-offered"}`))
	if code != 400 {
		t.Fatalf("accepted unavailable central default: %d %s", code, body)
	}
	code, body = personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":""}`))
	if code != 200 {
		t.Fatalf("clear central preference: %d %s", code, body)
	}
	personal.do("PUT", "/api/v1/settings", "application/json", []byte(`{"app_model":"sonnet"}`))
	for _, path := range []string{"/api/v1/threads", "/api/v1/settings", "/api/v1/accounts", "/api/v1/settings/app-models"} {
		code, body := c.do("GET", path, "", nil)
		if code != 401 {
			t.Fatalf("inference token reached %s: %d %s", path, code, body)
		}
	}
	code, _ = c.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"private","cwd":"/","tools":["Bash"]}`))
	if code != 400 {
		t.Fatalf("accepted arbitrary execution options: %d", code)
	}

	otherClient, _ := person(t, s, h, "another@example.test", "member", true)
	code, body = otherClient.do("GET", "/api/v1/settings", "", nil)
	if code != 200 || !strings.Contains(string(body), `"app_model":""`) || !strings.Contains(string(body), `"app_effort":""`) {
		t.Fatalf("central default leaked to another person: %d %s", code, body)
	}
	refused(`{"prompt":"private"}`)
}

func TestInferenceEffortCompatibility(t *testing.T) {
	for _, tc := range []struct {
		saved  string
		levels []string
		want   string
	}{
		{"", []string{"low", "medium", "high"}, "medium"},
		{"high", []string{"low", "medium", "high"}, "high"},
		{"max", []string{"medium", "high"}, "medium"},
		{"high", nil, ""},
		{"", []string{"low", "high"}, ""},
	} {
		if got := inferenceEffort(tc.saved, tc.levels); got != tc.want {
			t.Errorf("effort %q / %v = %q, want %q", tc.saved, tc.levels, got, tc.want)
		}
	}
}
