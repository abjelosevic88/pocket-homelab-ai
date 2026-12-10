package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

func TestAppAPIKey(t *testing.T) {
	s, h, _ := testServer(t)
	personal, user := person(t, s, h, "apikey@example.test", "member", true)
	coreUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"active": true, "kind": "delegated", "scope": core.InferenceScope, "audience": "ai",
			"user": map[string]any{"id": 7, "sub": "apikey-person", "email": "apikey@example.test", "name": "Key"}})
	}))
	defer coreUp.Close()
	s.core = core.New(coreUp.URL, core.Options{DB: s.store.DB, Token: "app"})

	var mu sync.Mutex
	var sent []map[string]any
	var betas []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		const good = "sk-ant-api03-good-key-0123456789abcdef"
		if r.Header.Get("X-Api-Key") != good && r.Header.Get("Authorization") != "Bearer "+good {
			w.WriteHeader(401)
			io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/models"):
			io.WriteString(w, `{"data":[],"has_more":false,"first_id":null,"last_id":null}`)
		case r.Method == "POST" && r.URL.Path == "/v1/messages":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sent = append(sent, body)
			betas = append(betas, r.Header.Get("Anthropic-Beta"))
			mu.Unlock()
			io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"`+body["model"].(string)+`","content":[{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":100}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	old := anthropicBaseURL
	anthropicBaseURL = api.URL
	defer func() { anthropicBaseURL = old }()

	app := &client{t: t, h: h, token: "pcx_valid"}
	// without a key: what an app does by itself is refused with the setup address
	code, body := app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"sort this expense","json":true,"background":true}`))
	if code != 403 || !strings.Contains(string(body), `"code":"api_key_required"`) || !strings.Contains(string(body), "/settings/app-defaults#api-key") {
		t.Fatalf("background without a key: %d %s", code, body)
	}

	me := &client{t: t, h: h, token: personal.token}
	for _, bad := range []string{"hello", "sk-ant-oat01-" + strings.Repeat("x", 40), "sk-ant-admin01-" + strings.Repeat("x", 40), "sk-ant-api03-wrong-key-0123456789abcdef"} {
		in, _ := json.Marshal(map[string]string{"key": bad})
		if code, body := me.do("PUT", "/api/v1/settings/app-api-key", "application/json", in); code != 400 {
			t.Fatalf("accepted %q: %d %s", bad, code, body)
		}
	}
	code, body = me.do("PUT", "/api/v1/settings/app-api-key", "application/json", []byte(`{"key":" sk-ant-api03-good-key-0123456789abcdef "}`))
	if code != 200 || !strings.Contains(string(body), `"set":true`) || !strings.Contains(string(body), `"last4":"cdef"`) || strings.Contains(string(body), "good-key") {
		t.Fatalf("save key: %d %s", code, body)
	}
	if raw := s.store.UserSetting(t.Context(), user.ID, appAPIKeyKey); raw == "" || strings.Contains(raw, "good-key") {
		t.Fatalf("key not sealed: %q", raw)
	}

	// with a key: background and pressed requests both go to the API
	code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"sort this expense","json":true,"background":true}`))
	if code != 200 || !strings.Contains(string(body), "anthropic-api/claude-sonnet-5-5") || !strings.Contains(string(body), `"input_tokens":1000`) {
		t.Fatalf("background with a key: %d %s", code, body)
	}
	code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","model":"haiku"}`))
	if code != 200 || !strings.Contains(string(body), "anthropic-api/claude-haiku-5-5") {
		t.Fatalf("pressed with a key: %d %s", code, body)
	}
	mu.Lock()
	if len(sent) != 2 || !strings.Contains(betas[0], "server-side-fallback") || sent[0]["fallbacks"] != "default" || sent[1]["fallbacks"] != nil {
		t.Fatalf("requests to the API: %v %v", sent, betas)
	}
	mu.Unlock()

	code, body = app.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"api_key":true`) {
		t.Fatalf("models with a key: %d %s", code, body)
	}
	code, body = me.do("GET", "/api/v1/settings/app-api-key", "", nil)
	var v appAPIKeyView
	if json.Unmarshal(body, &v); code != 200 || v.Usage.Requests != 2 || v.Usage.CostUSD <= 0 {
		t.Fatalf("usage: %d %s", code, body)
	}
	if code, body = me.do("DELETE", "/api/v1/settings/app-api-key", "", nil); code != 200 || !strings.Contains(string(body), `"set":false`) {
		t.Fatalf("remove: %d %s", code, body)
	}
	if code, _ = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","background":true}`)); code != 403 {
		t.Fatalf("removed key still used: %d", code)
	}
}

func TestAPIModelID(t *testing.T) {
	for in, want := range map[string]string{"opus": "claude-opus-5-5", "opus[1m]": "claude-opus-5-5", "sonnet": "claude-sonnet-5-5", "haiku": "claude-haiku-5-5", "default": "claude-sonnet-5-5", "": "claude-sonnet-5-5", "claude-opus-4-8": "claude-opus-4-8"} {
		if got := apiModelID(in); got != want {
			t.Fatalf("%q → %q, want %q", in, got, want)
		}
	}
}
