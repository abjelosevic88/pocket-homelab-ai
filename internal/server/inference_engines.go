package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Text generation for apps runs on Claude Code by default, and on any other
// permitted engine Pocket AI has (Codex, OpenCode, Qwen) when the person or
// the app picks one of its models. Antigravity is excluded because Google's
// Antigravity Terms of Service prohibit repurposing its harness as an
// inference backend, and the Gemini CLI likewise (its Google sign-in is for
// the person's own coding use); Gemini models reach apps only on a Gemini API
// key (app_api_key.go). Claude models keep their plain ids ("sonnet"); another
// engine's carry it in front ("codex/gpt-5.5", "opencode/openrouter/…"), so
// apps that already store a model id and show the model list need no change to
// offer them.

// appEngineAllowed reports whether provider may back app text generation / Ask.
func appEngineAllowed(provider string) bool {
	return provider != "antigravity" && provider != "gemini"
}

// splitEngineModel tells an app model id's engine and the id the engine
// knows the model by.
func splitEngineModel(id string) (provider, model string) {
	if p, m, ok := strings.Cut(id, "/"); ok && m != "" && agent.KnownProvider(p) {
		return p, m
	}
	return "claude", id
}

// appModelFor is the model an app gets when it does not name one: the
// person's default for that app, else their default for all apps.
func appModelFor(st store.Settings, slug string) string {
	if m := st.AppModels[slug]; slug != "" && m != "" {
		return m
	}
	return appDefaultModel(st)
}

// appClaudeModel is the app default for what only Claude runs (side
// questions): the Claude default when the app default is another engine.
func appClaudeModel(st store.Settings) string {
	if p, _ := splitEngineModel(appDefaultModel(st)); p != "claude" {
		return claudeDefaultModel(st)
	}
	return appDefaultModel(st)
}

func validAppSlug(slug string) bool { return appSlugRe.MatchString(slug) }

func engineName(provider string) string {
	switch provider {
	case "claude", "":
		return "Claude"
	case "codex":
		return "Codex"
	}
	if ag, ok := agent.ACPAgentByID(provider); ok {
		return ag.Name
	}
	return provider
}

// appInferenceModels lists every model an app may use: the Claude models
// of the person's login for apps, then the other engines' models. A Claude
// list that cannot load does not hide the others; it is returned as err.
func (s *Server) appInferenceModels(ctx context.Context, u *store.User, st store.Settings, cwd string) (models []inferenceModel, claudeErr error) {
	home, err := s.inferenceHome(ctx, u, st)
	if err == nil {
		models, err = s.inferenceModels(ctx, cacheKey(u.ID, home), home, cwd)
	}
	out := append([]inferenceModel{}, models...)
	return append(out, s.engineModels(ctx, u, st)...), err
}

func cacheKey(uid int64, home string) string {
	return fmt.Sprintf("%d:%s", uid, home)
}

// engineModels: the models of each other engine that is installed and that
// the person has a login for, from the probe chats use (cached 30 minutes).
// An engine that names no models offers its own default.
func (s *Server) engineModels(ctx context.Context, u *store.User, st store.Settings) []inferenceModel {
	var out []inferenceModel
	for _, p := range s.providers(ctx, false) {
		if p.ID == "claude" || !p.Available || !appEngineAllowed(p.ID) {
			continue
		}
		if _, err := s.appEngineAccount(ctx, u, st, p.ID); err != nil {
			continue
		}
		added := 0
		for _, m := range p.Models {
			if m.ID == "" || m.ID == "default" {
				continue
			}
			id := p.ID + "/" + m.ID
			if !core.ValidInferenceModel(id) {
				continue
			}
			efforts := m.Efforts
			if len(efforts) == 0 {
				efforts = p.Efforts
			}
			out = append(out, inferenceModel{InferenceModel: core.InferenceModel{ID: id, Name: p.Name + " · " + firstNonEmpty(m.Name, m.ID), Description: m.Description},
				efforts: efforts, provider: p.ID, model: m.ID})
			added++
		}
		if added == 0 {
			out = append(out, inferenceModel{InferenceModel: core.InferenceModel{ID: p.ID + "/default", Name: p.Name + " · its default model"},
				efforts: p.Efforts, provider: p.ID, model: "default"})
		}
	}
	return out
}

// appEngineAccount is the login apps use for another engine: the one picked
// in App defaults, else the one new chats with it use (Settings → Agents),
// else another one the person may use.
func (s *Server) appEngineAccount(ctx context.Context, u *store.User, st store.Settings, provider string) (int64, error) {
	if !appEngineAllowed(provider) {
		return 0, badRequest(engineName(provider) + " cannot be used for connected apps")
	}
	if id, ok := st.AppAccounts[provider]; ok && id >= 0 && s.checkAccount(ctx, u, provider, id) == nil {
		return id, nil
	}
	return s.usableAccount(ctx, u, provider, st.For(provider).Account)
}

// engineOptions starts another engine on the person's login for apps.
func (s *Server) engineOptions(ctx context.Context, u *store.User, st store.Settings, provider, cwd string) (agent.Options, error) {
	id, err := s.appEngineAccount(ctx, u, st, provider)
	if err != nil {
		return agent.Options{}, err
	}
	o := agent.Options{Cwd: cwd, Env: append([]string{"POCKET_AI=1"}, s.accountEnv(ctx, provider, id)...), Log: s.log}
	if provider == "codex" {
		o.Bin = s.cfg.CodexBin
	}
	if ag, ok := agent.ACPAgentByID(provider); ok && ag.Logins {
		o.LoginDir = s.acpLoginDir(ctx, provider, id)
	}
	return o, nil
}

type linkedApp struct {
	App    string `json:"app"`
	Name   string `json:"name"`
	On     bool   `json:"on"`
	Detail string `json:"detail"`
}

// inferenceLinkedApps asks Core which apps have a text-generation link to
// Pocket AI and whether each is on for the person (Core 0.61.0
// /links/incoming). Nil when Core is not there or is older: Settings then
// lists only the apps that asked.
func (s *Server) inferenceLinkedApps(ctx context.Context, u *store.User) []linkedApp {
	if u == nil || u.Email == "" || !s.core.Configured() || s.core.Token() == "" {
		return nil
	}
	var rows []linkedApp
	q := url.Values{"user": {u.Email}, "scope": {core.InferenceScope}}
	if _, err := s.coreJSON(ctx, http.MethodGet, "/api/v1/links/incoming?"+q.Encode(), nil, &rows); err != nil {
		s.log.Debug("apps linked to Pocket AI", "err", err)
		return nil
	}
	return rows
}
