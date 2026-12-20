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
	// without a key an app is refused with the setup address, whether it works
	// by itself or the person pressed something: apps never run on a subscription
	var code int
	var body []byte
	for _, req := range []string{`{"prompt":"sort this expense","json":true,"background":true}`, `{"prompt":"summarise this"}`} {
		code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(req))
		if code != 403 || !strings.Contains(string(body), `"code":"api_key_required"`) || !strings.Contains(string(body), "/settings/app-defaults#api-key") {
			t.Fatalf("without a key %s: %d %s", req, code, body)
		}
	}
	code, body = app.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"models":[]`) || !strings.Contains(string(body), `"api_key":false`) {
		t.Fatalf("models without a key: %d %s", code, body)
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

	// the model list is what the key brings
	code, body = app.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"api_key":true`) || !strings.Contains(string(body), `"id":"sonnet"`) || !strings.Contains(string(body), `"id":"haiku"`) || !strings.Contains(string(body), `"default_name":"Sonnet"`) {
		t.Fatalf("models with a key: %d %s", code, body)
	}
	code, body = me.do("GET", "/api/v1/settings/app-api-key", "", nil)
	var v appAPIKeyView
	if json.Unmarshal(body, &v); code != 200 || len(v.Providers) != 3 || v.Providers[0].Usage.Requests != 2 || v.Providers[0].Usage.CostUSD <= 0 || v.Preferred != "anthropic" {
		t.Fatalf("usage: %d %s", code, body)
	}
	// the usage view: totals, per app, per day, the newest requests
	code, body = me.do("GET", "/api/v1/settings/app-api-key/usage?provider=anthropic&days=7", "", nil)
	var rep apiUsageReport
	if json.Unmarshal(body, &rep); code != 200 || rep.Total.Requests != 2 || rep.Total.Automatic != 1 || len(rep.ByDay) != 1 || len(rep.ByModel) != 2 ||
		len(rep.Recent) != 2 || rep.Recent[0].Model != "claude-haiku-5-5" || !rep.Priced || rep.UsageURL == "" {
		t.Fatalf("usage report: %d %s", code, body)
	}
	// credit: what is left counts down from when it was entered
	if code, body = me.do("PUT", "/api/v1/settings/app-api-key/credit", "application/json", []byte(`{"provider":"anthropic","usd":10}`)); code != 200 || !strings.Contains(string(body), `"left_usd":10`) {
		t.Fatalf("credit: %d %s", code, body)
	}
	if code, _ = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x"}`)); code != 200 {
		t.Fatalf("third request: %d", code)
	}
	code, body = me.do("GET", "/api/v1/settings/app-api-key", "", nil)
	if json.Unmarshal(body, &v); v.Providers[0].Left == nil || *v.Providers[0].Left >= 10 || *v.Providers[0].Left < 9.9 || v.Providers[0].Credit.USD != 10 {
		t.Fatalf("left after a request: %s", body)
	}
	if code, body = me.do("DELETE", "/api/v1/settings/app-api-key", "", nil); code != 200 || strings.Contains(string(body), `"set":true`) {
		t.Fatalf("remove: %d %s", code, body)
	}
	for _, req := range []string{`{"prompt":"x","background":true}`, `{"prompt":"x"}`} {
		if code, _ = app.do("POST", "/api/v1/inference", "application/json", []byte(req)); code != 403 {
			t.Fatalf("removed key still used for %s: %d", req, code)
		}
	}
}

func TestAPIModelID(t *testing.T) {
	for in, want := range map[string]string{"opus": "claude-opus-5-5", "opus[1m]": "claude-opus-5-5", "sonnet": "claude-sonnet-5-5", "haiku": "claude-haiku-5-5", "default": "claude-sonnet-5-5", "": "claude-sonnet-5-5", "claude-opus-4-8": "claude-opus-4-8"} {
		if got := apiModelID(in); got != want {
			t.Fatalf("%q → %q, want %q", in, got, want)
		}
	}
}

// OpenAI and Gemini keys: the app's model picks the key; a model without a
// key of its own goes to the preferred one.
func TestAppAPIKeyOpenAIGemini(t *testing.T) {
	s, h, _ := testServer(t)
	personal, _ := person(t, s, h, "keys@example.test", "member", true)
	coreUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"active": true, "kind": "delegated", "scope": core.InferenceScope, "audience": "ai",
			"user": map[string]any{"id": 7, "sub": "keys-person", "email": "keys@example.test", "name": "Keys"}})
	}))
	defer coreUp.Close()
	s.core = core.New(coreUp.URL, core.Options{DB: s.store.DB, Token: "app"})

	var mu sync.Mutex
	var oaSent, gmSent []map[string]any
	var gmPaths []string
	const oaKey, gmKey = "sk-proj-openai-good-0123456789abcdef", "AIzaSyGoodGeminiKey0123456789abcdef"
	oa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+oaKey {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"gpt-4o"},{"id":"gpt-5.5"},{"id":"gpt-5.5-mini"},{"id":"gpt-5.5-2026-08-01"},{"id":"gpt-4o-realtime-preview"},{"id":"text-embedding-3-small"},{"id":"o4-mini"},{"id":"dall-e-3"}]}`)
		case "/v1/chat/completions":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			oaSent = append(oaSent, body)
			mu.Unlock()
			io.WriteString(w, `{"model":"x","choices":[{"message":{"content":"{\"ok\":1}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer oa.Close()
	gm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Goog-Api-Key") != gmKey {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`)
			return
		}
		switch {
		case r.Method == "GET":
			io.WriteString(w, `{"models":[{"name":"models/gemini-3-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-3-flash","supportedGenerationMethods":["generateContent","countTokens"]},{"name":"models/gemini-3-flash-lite","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-3.5-flash-preview","supportedGenerationMethods":["generateContent"]},{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]}]}`)
		default:
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gmSent, gmPaths = append(gmSent, body), append(gmPaths, r.URL.Path)
			mu.Unlock()
			io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"thinking","thought":true},{"text":"{\"ok\":2}"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":4,"thoughtsTokenCount":6}}`)
		}
	}))
	defer gm.Close()
	oldO, oldG := openaiBaseURL, geminiBaseURL
	openaiBaseURL, geminiBaseURL = oa.URL, gm.URL
	defer func() { openaiBaseURL, geminiBaseURL = oldO, oldG }()

	me := &client{t: t, h: h, token: personal.token}
	app := &client{t: t, h: h, token: "pcx_valid"}
	for _, bad := range []map[string]string{
		{"provider": "openai", "key": "sk-ant-api03-" + strings.Repeat("x", 30)},
		{"provider": "openai", "key": "sk-proj-wrong-0123456789abcdef"},
		{"provider": "gemini", "key": "sk-proj-openai-good-0123456789abcdef"},
		{"provider": "gemini", "key": "AIzaSyWrongGeminiKey0123456789abcdef"},
		{"provider": "nope", "key": "whatever-0123456789abcdef"},
	} {
		in, _ := json.Marshal(bad)
		if code, body := me.do("PUT", "/api/v1/settings/app-api-key", "application/json", in); code != 400 {
			t.Fatalf("accepted %v: %d %s", bad, code, body)
		}
	}
	in, _ := json.Marshal(map[string]string{"provider": "openai", "key": oaKey})
	code, body := me.do("PUT", "/api/v1/settings/app-api-key", "application/json", in)
	var v appAPIKeyView
	if json.Unmarshal(body, &v); code != 200 || !v.Providers[1].Set || v.Providers[1].Model != "gpt-5.5" || v.Preferred != "openai" ||
		strings.Join(v.Providers[1].Models, ",") != "gpt-5.5,gpt-5.5-mini,gpt-4o,o4-mini" {
		t.Fatalf("save OpenAI key: %d %s", code, body)
	}
	// only OpenAI: a Claude model (the app default) runs as its default model
	code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","json":true,"background":true}`))
	if code != 200 || !strings.Contains(string(body), "openai-api/gpt-5.5") {
		t.Fatalf("Claude model on the OpenAI key: %d %s", code, body)
	}
	in, _ = json.Marshal(map[string]string{"provider": "gemini", "key": gmKey})
	if code, body = me.do("PUT", "/api/v1/settings/app-api-key", "application/json", in); code != 200 || !strings.Contains(string(body), `"model":"gemini-3-flash"`) {
		t.Fatalf("save Gemini key: %d %s", code, body)
	}
	// a Codex model → OpenAI as that model; a Gemini CLI model → Gemini
	if code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","model":"codex/gpt-5.5-mini"}`)); code != 200 || !strings.Contains(string(body), "openai-api/gpt-5.5-mini") {
		t.Fatalf("Codex model: %d %s", code, body)
	}
	if code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","model":"codex/gpt-6.1-sol"}`)); code != 200 || !strings.Contains(string(body), "openai-api/gpt-5.5") {
		t.Fatalf("Codex model the key does not list: %d %s", code, body)
	}
	if code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","json":true,"model":"gemini/gemini-3-pro","system":"be brief"}`)); code != 200 || !strings.Contains(string(body), "gemini-api/gemini-3-pro") || !strings.Contains(string(body), `{\"ok\":2}`) || strings.Contains(string(body), "thinking") {
		t.Fatalf("Gemini model: %d %s", code, body)
	}
	// prefer Gemini: a Claude model now runs there; pick its default model
	if code, body = me.do("PATCH", "/api/v1/settings/app-api-key", "application/json", []byte(`{"preferred":"gemini","models":{"gemini":"gemini-3-pro"}}`)); code != 200 || !strings.Contains(string(body), `"preferred":"gemini"`) {
		t.Fatalf("prefer Gemini: %d %s", code, body)
	}
	if code, body = me.do("PATCH", "/api/v1/settings/app-api-key", "application/json", []byte(`{"models":{"gemini":"gemini-9"}}`)); code != 400 {
		t.Fatalf("unknown model accepted: %d %s", code, body)
	}
	if code, body = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","model":"sonnet"}`)); code != 200 || !strings.Contains(string(body), "gemini-api/gemini-3-pro") {
		t.Fatalf("Claude model on the preferred Gemini key: %d %s", code, body)
	}
	mu.Lock()
	if len(oaSent) != 3 || oaSent[0]["response_format"] == nil || oaSent[1]["model"] != "gpt-5.5-mini" || len(gmSent) != 2 ||
		gmPaths[0] != "/v1beta/models/gemini-3-pro:generateContent" || gmSent[0]["systemInstruction"] == nil || gmSent[0]["generationConfig"] == nil {
		t.Fatalf("sent: openai %v gemini %v %v", oaSent, gmSent, gmPaths)
	}
	mu.Unlock()
	code, body = app.do("GET", "/api/v1/inference/models", "", nil)
	if code != 200 || !strings.Contains(string(body), `"api_key":true`) || !strings.Contains(string(body), `"codex/gpt-5.5"`) || !strings.Contains(string(body), `"gemini/gemini-3-pro"`) {
		t.Fatalf("models with keys: %d %s", code, body)
	}
	code, body = me.do("GET", "/api/v1/settings/app-api-key", "", nil)
	if json.Unmarshal(body, &v); v.Providers[1].Usage.Requests != 3 || v.Providers[2].Usage.Requests != 2 || v.Providers[2].Usage.Output != 20 {
		t.Fatalf("usage: %s", body)
	}
	// removing the preferred key falls back to the other one
	if code, body = me.do("DELETE", "/api/v1/settings/app-api-key?provider=gemini", "", nil); code != 200 || !strings.Contains(string(body), `"preferred":"openai"`) {
		t.Fatalf("remove Gemini: %d %s", code, body)
	}
	me.do("DELETE", "/api/v1/settings/app-api-key?provider=openai", "", nil)
	if code, _ = app.do("POST", "/api/v1/inference", "application/json", []byte(`{"prompt":"x","background":true}`)); code != 403 {
		t.Fatalf("no keys left but still answered: %d", code)
	}
}

func TestPickDefaults(t *testing.T) {
	if got := pickOpenAIDefault([]string{"gpt-4o", "gpt-5.5-mini", "o4-mini"}); got != "gpt-5.5-mini" {
		t.Fatalf("openai default without a plain model: %q", got)
	}
	if got := pickGeminiDefault([]string{"gemini-3-pro", "gemini-3.5-flash-preview", "gemini-3-flash", "gemini-flash-latest"}); got != "gemini-3-flash" {
		t.Fatalf("gemini default: %q", got)
	}
	if got := pickGeminiDefault([]string{"gemini-3-pro"}); got != "gemini-3-pro" {
		t.Fatalf("gemini default without flash: %q", got)
	}
}
