package server

// Shared AI for the other agents (ai_share.go has Claude Code and Codex).
// The rule is the same for every agent: what the owner lends goes through
// Pocket AI. The person's agent gets a key that only the relay takes, never
// the owner's sign-in or API key.
//
//	Gemini CLI   GOOGLE_GEMINI_BASE_URL → /gemini (the owner's Gemini API key)
//	Qwen Code    OPENAI_BASE_URL → /openai/qwen (the owner's key and endpoint)
//	OpenCode     each provider's baseURL → /oc/<provider> (the owner's keys;
//	             its free models need none, but they count all the same)
//
// Antigravity is intentionally excluded: Google's Antigravity Terms of Service
// prohibit sharing individual entitlements across users, extracting OAuth
// tokens outside the official runtime, or proxying/intercepting the runtime.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// Upstreams of the other agents (vars for tests).
var (
	shareGeminiUpstream = "https://generativelanguage.googleapis.com"
)

// ocProviders: OpenCode's providers the relay passes on: the key it reads,
// the provider's API and how the key goes on ("google" = x-goog-api-key).
var ocProviders = map[string]struct{ key, base, auth string }{
	"opencode":   {"", "https://opencode.ai/zen/v1", "keep"}, // free models: no key of the owner's
	"google":     {"GOOGLE_GENERATIVE_AI_API_KEY", "https://generativelanguage.googleapis.com/v1beta", "google"},
	"openrouter": {"OPENROUTER_API_KEY", "https://openrouter.ai/api/v1", "bearer"},
	"deepseek":   {"DEEPSEEK_API_KEY", "https://api.deepseek.com/v1", "bearer"},
	"moonshotai": {"MOONSHOT_API_KEY", "https://api.moonshot.ai/v1", "bearer"},
	"xai":        {"XAI_API_KEY", "https://api.x.ai/v1", "bearer"},
	"mistral":    {"MISTRAL_API_KEY", "https://api.mistral.ai/v1", "bearer"},
	"groq":       {"GROQ_API_KEY", "https://api.groq.com/openai/v1", "bearer"},
}

// shareable: the agents whose logins (or keys) can be lent.
func shareable(provider string) bool {
	switch provider {
	case "claude", "codex", "gemini", "qwen", "opencode":
		return true
	}
	return false
}

// sharePlanKnown: the agent's provider says how full the plan is, so a
// share of the week can be measured.
func sharePlanKnown(provider string) bool { return provider == "claude" || provider == "codex" }

// ---------- the owner's side ----------

// lentACPHome: where the lent login of an agent keeps its sign-in ("" for
// agents that run on keys).
func (s *Server) lentACPHome(ctx context.Context, provider string, from int64) (string, error) {
	if !shareable(provider) {
		return "", errors.New("that agent cannot be shared")
	}
	ag, ok := agent.ACPAgentByID(provider)
	if !ok {
		return "", errors.New("that agent cannot be shared")
	}
	if !ag.Logins {
		if from != 0 {
			return "", errors.New("that login cannot be shared")
		}
		return "", nil
	}
	if from == 0 {
		return ag.LoginHome(""), nil
	}
	a, err := s.store.GetAccount(ctx, from)
	if err != nil || a.Provider != provider || a.SharedFrom != nil || agent.IsPersonPath(a.Home) {
		return "", errors.New("that login cannot be shared")
	}
	return a.Home, nil
}

// lentACPReady says whether the owner has something to lend for the agent
// ("" = yes, else why not).
func (s *Server) lentACPReady(ctx context.Context, provider string, from int64) string {
	if !shareable(provider) {
		return "cannot be shared"
	}
	ag, _ := agent.ACPAgentByID(provider)
	if _, err := exec.LookPath(ag.Command()); err != nil {
		return "not installed on this server"
	}
	env := s.store.ACPEnv(ctx, provider)
	switch provider {
	case "gemini":
		if env["GEMINI_API_KEY"] == "" {
			return "needs your Gemini API key (Settings → Agents); Google sign-ins no longer work in Gemini CLI"
		}
	case "qwen":
		if env["OPENAI_API_KEY"] == "" || env["OPENAI_BASE_URL"] == "" {
			return "needs your API key and endpoint (Settings → Agents)"
		}
	}
	return ""
}

// lentACPCred is the owner's credential for a request of the agent: the API
// key; sub names OpenCode's provider.
func (s *Server) lentACPCred(ctx context.Context, provider string, from int64, sub string) (string, error) {
	owner := s.ownerName(ctx)
	if why := s.lentACPReady(ctx, provider, from); why != "" {
		return "", errors.New(owner + "'s " + providerName(provider) + " cannot be used right now: " + why + ".")
	}
	env := s.store.ACPEnv(ctx, provider)
	switch provider {
	case "gemini":
		return env["GEMINI_API_KEY"], nil
	case "qwen":
		return env["OPENAI_API_KEY"], nil
	case "opencode":
		p, ok := ocProviders[sub]
		if !ok {
			return "", errors.New("OpenCode's " + sub + " is not shared")
		}
		if p.key == "" {
			return "", nil
		}
		if env[p.key] == "" {
			return "", errors.New(owner + " has no " + sub + " key in OpenCode.")
		}
		return env[p.key], nil
	}
	return "", errors.New("that agent cannot be shared")
}

// ---------- the person's side ----------

// shareACPEnv sets up a lent agent's folder and returns its environment.
func (s *Server) shareACPEnv(ctx context.Context, a *store.Account, tok, addr string) []string {
	if !shareable(a.Provider) {
		return nil
	}
	base := "http://" + addr
	env := []string{agent.SharedEnv + "=1"}
	switch a.Provider {
	case "gemini":
		set := []byte(`{"security":{"auth":{"selectedType":"gemini-api-key"}}}` + "\n")
		for _, d := range []string{a.Home, filepath.Join(a.Home, ".gemini")} {
			_ = os.MkdirAll(d, 0o700)
			_ = os.WriteFile(filepath.Join(d, "settings.json"), set, 0o600)
		}
		env = append(env, "GEMINI_CLI_HOME="+a.Home, "GEMINI_API_KEY="+tok, "GOOGLE_GEMINI_BASE_URL="+base+"/gemini")
	case "qwen":
		env = append(env, "OPENAI_API_KEY="+tok, "OPENAI_BASE_URL="+base+"/openai/qwen")
		if m := s.store.ACPEnv(ctx, "qwen")["OPENAI_MODEL"]; m != "" {
			env = append(env, "OPENAI_MODEL="+m)
		}
	case "opencode":
		owner := s.store.ACPEnv(ctx, "opencode")
		cfg := map[string]any{}
		ag, _ := agent.ACPAgentByID("opencode")
		for _, e := range ag.Env { // its permission settings stay
			if v, ok := strings.CutPrefix(e, "OPENCODE_CONFIG_CONTENT="); ok {
				_ = json.Unmarshal([]byte(v), &cfg)
			}
		}
		prov := map[string]any{}
		for id, p := range ocProviders {
			if p.key != "" && owner[p.key] == "" {
				continue
			}
			opts := map[string]any{"baseURL": base + "/oc/" + id}
			if p.key == "" {
				opts["apiKey"] = tok // its free models: the relay knows whose they are by this
			}
			prov[id] = map[string]any{"options": opts}
			if p.key != "" {
				env = append(env, p.key+"="+tok)
			}
		}
		cfg["provider"] = prov
		b, _ := json.Marshal(cfg)
		env = append(env, "OPENCODE_CONFIG_CONTENT="+string(b))
	}
	return env
}

// copyShareHeaders copies a request's headers without its sign-in and the
// connection's own.
func copyShareHeaders(dst, src http.Header) {
	for k, v := range src {
		switch http.CanonicalHeaderKey(k) {
		case "Authorization", "X-Api-Key", "X-Goog-Api-Key", "Host", "Content-Length", "Connection", "Accept-Encoding",
			"Proxy-Connection", "Proxy-Authorization", "Keep-Alive", "Te", "Upgrade":
			continue
		}
		dst[k] = v
	}
}
