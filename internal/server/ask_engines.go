package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Pocket Ask (the Ask AI panel every app has) runs on any engine, like text
// generation for apps (inference_engines.go): Claude models by their plain
// id ("sonnet"), another engine's as "<engine>/<model>" ("codex/gpt-5.5").
// Whatever the engine, an Ask chat has the Pocket tools and nothing else:
// Claude Code as before (Restricted: --allowedTools mcp__pocket__*), Codex
// with a read-only sandbox, no shell, web search, browser, connectors or the
// login's MCP servers, an ACP agent in its ask-first mode with every
// permission request that is not a Pocket tool refused (agent package).

var askClaudeModels = []askModelOption{
	{ID: "sonnet", Name: "Sonnet", Engine: "Claude"},
	{ID: "haiku", Name: "Haiku", Engine: "Claude"},
	{ID: "opus", Name: "Opus", Engine: "Claude"},
}

type askModelOption struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Engine string `json:"engine"`
}

// askDefaultModel is the model an Ask chat gets when none is picked: the
// person's default for apps (Settings → App defaults), else Sonnet.
func askDefaultModel(st store.Settings) string {
	if st.AppModel != "" {
		if p, _ := splitEngineModel(st.AppModel); appEngineAllowed(p) {
			return st.AppModel
		}
	}
	return "sonnet"
}

// askEngine resolves the model an Ask chat was asked for ("" = the default)
// to its engine and the id that engine knows it by.
func (s *Server) askEngine(ctx context.Context, u *store.User, st store.Settings, id string) (provider, model string, err error) {
	if id == "" {
		id = askDefaultModel(st)
	}
	if !core.ValidInferenceModel(id) {
		return "", "", badRequest("Choose one of the models Ask offers")
	}
	provider, model = splitEngineModel(id)
	if !appEngineAllowed(provider) {
		return "", "", badRequest(engineName(provider) + " is not available for Ask or connected apps")
	}
	if provider == "claude" {
		if strings.Contains(model, "/") || model == "" {
			return "", "", badRequest("Choose one of the models Ask offers")
		}
		return provider, model, nil
	}
	for _, p := range s.providers(ctx, false) {
		if p.ID != provider {
			continue
		}
		if !p.Available {
			return "", "", badRequest(engineName(provider) + " is not installed on Pocket AI")
		}
		if _, err := s.appEngineAccount(ctx, u, st, provider); err != nil {
			return "", "", badRequest("Sign in to " + engineName(provider) + " in Pocket AI first, or pick another model")
		}
		if model == "default" {
			model = ""
		}
		return provider, model, nil
	}
	return "", "", badRequest(engineName(provider) + " is not available on Pocket AI")
}

// askMode is the fixed permission mode of an Ask chat on that engine: the
// one that asks before anything (and Ask refuses whatever it asks about).
func askMode(provider string) string {
	switch provider {
	case "claude", "":
		return "default"
	case "codex":
		return "read-only"
	}
	if ag, ok := agent.ACPAgentByID(provider); ok {
		return ag.DefaultMode
	}
	return "default"
}

// askModelOK: a model an existing Ask chat may switch to (same engine).
func askModelOK(provider, model string) bool {
	if provider == "claude" || provider == "" {
		return model == "sonnet" || model == "opus" || model == "haiku"
	}
	return model == "" || (core.ValidInferenceModel(model) && !strings.HasPrefix(model, provider+"/"))
}

// GET /ask/models: what the Ask panel offers — Claude's three models, then
// every other engine that is installed and signed in, and which one a chat
// gets when the person picks none.
func (s *Server) handleAskModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	st, _ := s.store.GetSettings(ctx, u.ID)
	out := append([]askModelOption{}, askClaudeModels...)
	for _, m := range s.engineModels(ctx, u, st) {
		out = append(out, askModelOption{ID: m.ID, Name: m.Name, Engine: engineName(m.provider)})
	}
	def := askDefaultModel(st)
	name := ""
	for _, m := range out {
		if m.ID == def {
			name = m.Name
		}
	}
	if name == "" {
		if p, m := splitEngineModel(def); p == "claude" {
			name = m
		} else {
			name = engineName(p) + " · " + m
		}
	}
	writeJSON(w, 200, map[string]any{"models": out, "default": map[string]string{"id": def, "name": name}})
}
