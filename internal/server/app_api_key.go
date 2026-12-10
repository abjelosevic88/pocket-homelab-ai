package server

// API keys for connected apps.
//
// Apps ask Pocket AI for text in two ways: because the person pressed
// something (a button, a question), or by themselves (Money sorting every new
// expense, PR Review writing walkthroughs, Voice tidying memos). Subscriptions
// (Claude, ChatGPT/Codex, Google's agent sign-ins) are for a person's own use;
// software that calls a model on its own should use an API key. So:
//
//   - with a key, every app request runs on an API (billed to the person's
//     Anthropic, OpenAI or Google account), whatever the app's model is;
//   - without one, a request the app marks as automatic ("background") is
//     refused with code api_key_required and the address of the setup steps,
//     and requests a person made run on their own logins as before.
//
// A person may add a key for each provider. The app's model decides which
// one answers (a Claude model → Anthropic, a Codex model → OpenAI, a Gemini
// CLI model → Gemini); when that provider has no key, the person's preferred
// key answers with its default model.
//
// Keys are the person's own (user_settings, sealed like every other secret);
// they never go back to the browser, only their last four characters. What
// each key used is counted per month for the settings page.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

const (
	appAPIKeyKey       = "app_api_key"       // user setting: the sealed Anthropic key (kept from 0.155)
	appAPIUsageKey     = "app_api_usage"     // user setting: Anthropic's month (apiUsage JSON)
	appAPIPreferredKey = "app_api_preferred" // user setting: the provider that answers models without a key of their own
	appAPIModel        = "claude-sonnet-5-5"
)

// apiProvider is one API a person can add a key for.
type apiProvider struct {
	ID     string // "anthropic", "openai", "gemini"
	Name   string
	Engine string // the Pocket AI engine whose models it runs
	Site   string // where the key, billing and limits are
}

var apiProviders = []apiProvider{
	{ID: "anthropic", Name: "Anthropic", Engine: "claude", Site: "https://platform.claude.com"},
	{ID: "openai", Name: "OpenAI", Engine: "codex", Site: "https://platform.openai.com"},
	{ID: "gemini", Name: "Google Gemini", Engine: "gemini", Site: "https://aistudio.google.com"},
}

func apiProviderByID(id string) (apiProvider, bool) {
	for _, p := range apiProviders {
		if p.ID == id {
			return p, true
		}
	}
	return apiProvider{}, false
}

func (p apiProvider) keySetting() string {
	if p.ID == "anthropic" {
		return appAPIKeyKey
	}
	return "app_api_key_" + p.ID
}

func (p apiProvider) usageSetting() string {
	if p.ID == "anthropic" {
		return appAPIUsageKey
	}
	return "app_api_usage_" + p.ID
}

func (p apiProvider) modelSetting() string  { return "app_api_model_" + p.ID }
func (p apiProvider) modelsSetting() string { return "app_api_models_" + p.ID }

func (s *Server) appAPIKeyRoutes(r chi.Router) {
	r.Get("/settings/app-api-key", s.handleGetAppAPIKey)
	r.Put("/settings/app-api-key", s.handlePutAppAPIKey)
	r.Patch("/settings/app-api-key", s.handlePatchAppAPIKey)
	r.Delete("/settings/app-api-key", s.handleDeleteAppAPIKey)
}

// apiKey is the person's key for one provider ("" when they have none).
func (s *Server) apiKey(ctx context.Context, uid int64, p apiProvider) string {
	sealed := s.store.UserSetting(ctx, uid, p.keySetting())
	if sealed == "" {
		return ""
	}
	key, err := s.open(sealed)
	if err != nil {
		s.log.Warn("app API key: cannot open", "user", uid, "provider", p.ID, "err", err)
		return ""
	}
	return key
}

// apiKeys: provider id → key, only the ones the person added.
func (s *Server) apiKeys(ctx context.Context, uid int64) map[string]string {
	out := map[string]string{}
	for _, p := range apiProviders {
		if k := s.apiKey(ctx, uid, p); k != "" {
			out[p.ID] = k
		}
	}
	return out
}

func (s *Server) hasAPIKey(ctx context.Context, uid int64) bool { return len(s.apiKeys(ctx, uid)) > 0 }

// preferredAPI is the provider that answers models without a key of their
// own: the person's choice when that key is there, else the first key in
// the list's order.
func (s *Server) preferredAPI(ctx context.Context, uid int64, keys map[string]string) (apiProvider, bool) {
	if p, ok := apiProviderByID(s.store.UserSetting(ctx, uid, appAPIPreferredKey)); ok && keys[p.ID] != "" {
		return p, true
	}
	for _, p := range apiProviders {
		if keys[p.ID] != "" {
			return p, true
		}
	}
	return apiProvider{}, false
}

// apiModels: the models a provider's key may use, as the API listed them
// when the key was saved (Anthropic's are fixed).
func (s *Server) apiModels(ctx context.Context, uid int64, p apiProvider) []string {
	if p.ID == "anthropic" {
		return anthropicModels
	}
	var ids []string
	_ = json.Unmarshal([]byte(s.store.UserSetting(ctx, uid, p.modelsSetting())), &ids)
	return ids
}

// apiDefaultModel: the model a provider's key answers with when the app's
// model is not one of its own. The person picks it; else a sensible one
// from the list.
func (s *Server) apiDefaultModel(ctx context.Context, uid int64, p apiProvider) string {
	models := s.apiModels(ctx, uid, p)
	if m := s.store.UserSetting(ctx, uid, p.modelSetting()); m != "" && (len(models) == 0 || slices.Contains(models, m)) {
		return m
	}
	switch p.ID {
	case "anthropic":
		return appAPIModel
	case "openai":
		return pickOpenAIDefault(models)
	case "gemini":
		return pickGeminiDefault(models)
	}
	return ""
}

// apiRoute decides which key answers an app request and as which model.
func (s *Server) apiRoute(ctx context.Context, uid int64, keys map[string]string, model string) (p apiProvider, key, id string, ok bool) {
	engine, m := splitEngineModel(model)
	for _, cand := range apiProviders {
		if cand.Engine != engine || keys[cand.ID] == "" {
			continue
		}
		switch cand.ID {
		case "anthropic":
			id = apiModelID(m)
			if m == "" || m == "default" {
				id = s.apiDefaultModel(ctx, uid, cand)
			}
		default:
			id = s.apiDefaultModel(ctx, uid, cand)
			if listed := s.apiModels(ctx, uid, cand); m != "" && m != "default" && (len(listed) == 0 || slices.Contains(listed, m)) {
				id = m
			}
		}
		return cand, keys[cand.ID], id, id != ""
	}
	p, ok = s.preferredAPI(ctx, uid, keys)
	if !ok {
		return p, "", "", false
	}
	id = s.apiDefaultModel(ctx, uid, p)
	return p, keys[p.ID], id, id != ""
}

// apiKeySetupURL is where the setup steps are.
func (s *Server) apiKeySetupURL() string {
	return s.cfg.BaseURL + "/settings/app-defaults#api-key"
}

// apiKeyRequiredMsg is what an app shows when something automatic needs a key.
func (s *Server) apiKeyRequiredMsg() string {
	return "This runs by itself, so it needs an API key from Anthropic, OpenAI or Google (subscriptions are for your own use). Add one in Pocket AI → Settings → App defaults → API keys for apps: " + s.apiKeySetupURL()
}

func (s *Server) writeAPIKeyRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{
		"error":     s.apiKeyRequiredMsg(),
		"code":      "api_key_required",
		"setup_url": s.apiKeySetupURL(),
	})
}

type apiUsage struct {
	Month    string  `json:"month"` // "2026-12"
	Requests int     `json:"requests"`
	Input    int64   `json:"input_tokens"`
	Output   int64   `json:"output_tokens"`
	CostUSD  float64 `json:"cost_usd"` // list price; only Anthropic's is known
	LastUsed string  `json:"last_used,omitempty"`
	LastErr  string  `json:"last_error,omitempty"`
}

func (s *Server) apiUsageOf(ctx context.Context, uid int64, p apiProvider) apiUsage {
	var u apiUsage
	_ = json.Unmarshal([]byte(s.store.UserSetting(ctx, uid, p.usageSetting())), &u)
	if month := time.Now().Format("2006-01"); u.Month != month {
		u = apiUsage{Month: month, LastErr: u.LastErr}
	}
	return u
}

func (s *Server) noteAPIUse(ctx context.Context, uid int64, p apiProvider, ti agent.TurnInfo, failure string) {
	s.apiUsageMu.Lock()
	defer s.apiUsageMu.Unlock()
	u := s.apiUsageOf(ctx, uid, p)
	if failure == "" {
		u.Requests++
		u.Input += ti.InputTokens + ti.CachedTokens
		u.Output += ti.OutputTokens
		u.CostUSD += ti.CostUSD
		u.LastUsed, u.LastErr = time.Now().UTC().Format(time.RFC3339), ""
	} else {
		u.LastErr = failure
	}
	b, _ := json.Marshal(u)
	_ = s.store.SetUserSetting(ctx, uid, p.usageSetting(), string(b))
}

type apiKeyView struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Site   string   `json:"site"`
	Set    bool     `json:"set"`
	Last4  string   `json:"last4,omitempty"`
	Model  string   `json:"model"`  // what models of other engines run as on this key
	Models []string `json:"models"` // what the key may use
	Usage  apiUsage `json:"usage"`
}

type appAPIKeyView struct {
	Providers []apiKeyView `json:"providers"`
	Preferred string       `json:"preferred"` // "" when no key
	AppModel  string       `json:"app_model"` // the default app model and…
	RunsOn    string       `json:"runs_on"`   // …the provider/model it runs as ("" without keys)
	SetupURL  string       `json:"setup_url"`
}

func (s *Server) appAPIKeyView(ctx context.Context, uid int64) appAPIKeyView {
	keys := s.apiKeys(ctx, uid)
	v := appAPIKeyView{Providers: []apiKeyView{}, SetupURL: s.apiKeySetupURL()}
	for _, p := range apiProviders {
		pv := apiKeyView{ID: p.ID, Name: p.Name, Site: p.Site, Usage: s.apiUsageOf(ctx, uid, p), Models: []string{}}
		if key := keys[p.ID]; key != "" {
			pv.Set, pv.Last4 = true, key[max(0, len(key)-4):]
			pv.Model = s.apiDefaultModel(ctx, uid, p)
			pv.Models = append(pv.Models, s.apiModels(ctx, uid, p)...)
		}
		v.Providers = append(v.Providers, pv)
	}
	if p, ok := s.preferredAPI(ctx, uid, keys); ok {
		v.Preferred = p.ID
	}
	st, _ := s.store.GetSettings(ctx, uid)
	v.AppModel = appDefaultModel(st)
	if p, _, id, ok := s.apiRoute(ctx, uid, keys, v.AppModel); ok {
		v.RunsOn = p.Name + " · " + id
	}
	return v
}

func (s *Server) handleGetAppAPIKey(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), userFrom(r.Context()).ID))
}

func (s *Server) handlePutAppAPIKey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var in struct {
		Provider string `json:"provider"` // "" = anthropic (0.155 clients)
		Key      string `json:"key"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	p, ok := apiProviderByID(firstNonEmpty(in.Provider, "anthropic"))
	if !ok {
		writeErr(w, 400, "unknown provider")
		return
	}
	key := strings.TrimSpace(in.Key)
	if err := checkKeyShape(p, key); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var models []string
	var err error
	switch p.ID {
	case "anthropic":
		err = checkAnthropicKey(ctx, key)
	case "openai":
		models, err = listOpenAIModels(ctx, key)
	case "gemini":
		models, err = listGeminiModels(ctx, key)
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if p.ID != "anthropic" && len(models) == 0 {
		writeErr(w, 400, p.Name+" accepted the key but lists no models it may use for text. Check the key's project and permissions at "+p.Site+".")
		return
	}
	sealed, err := s.seal(key)
	if err != nil {
		s.fail(w, err, "seal key")
		return
	}
	if err := s.store.SetUserSetting(r.Context(), u.ID, p.keySetting(), sealed); err != nil {
		s.fail(w, err, "save key")
		return
	}
	if p.ID != "anthropic" {
		b, _ := json.Marshal(models)
		_ = s.store.SetUserSetting(r.Context(), u.ID, p.modelsSetting(), string(b))
	}
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), u.ID))
}

// checkKeyShape catches the usual wrong pastes before asking the provider.
func checkKeyShape(p apiProvider, key string) error {
	if len(key) < 20 || strings.ContainsAny(key, " \t\r\n") {
		return errors.New("That does not look like an API key. Copy the whole key from " + p.Site + ".")
	}
	switch p.ID {
	case "anthropic":
		if strings.HasPrefix(key, "sk-ant-admin") {
			return errors.New("That is an Admin key; create a normal API key instead (platform.claude.com → API keys → Create key).")
		}
		if strings.HasPrefix(key, "sk-ant-oat") {
			return errors.New("That is a Claude subscription token, not an API key. Create an API key at platform.claude.com → API keys.")
		}
		if !strings.HasPrefix(key, "sk-ant-") || len(key) < 30 {
			return errors.New("That is not an Anthropic API key: it starts with sk-ant- (copy it from platform.claude.com → API keys).")
		}
	case "openai":
		if strings.HasPrefix(key, "sk-ant-") {
			return errors.New("That is an Anthropic key; paste it under Anthropic.")
		}
		if strings.HasPrefix(key, "sk-admin-") {
			return errors.New("That is an OpenAI Admin key; create a normal secret key instead (platform.openai.com → API keys).")
		}
		if !strings.HasPrefix(key, "sk-") {
			return errors.New("That is not an OpenAI API key: it starts with sk- (copy it from platform.openai.com → API keys).")
		}
	case "gemini":
		if strings.HasPrefix(key, "sk-") {
			return errors.New("That looks like an Anthropic or OpenAI key. A Gemini key comes from aistudio.google.com → Get API key.")
		}
	}
	return nil
}

// handlePatchAppAPIKey saves the preferred provider and each key's default model.
func (s *Server) handlePatchAppAPIKey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var in struct {
		Preferred *string           `json:"preferred"`
		Models    map[string]string `json:"models"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	if in.Preferred != nil {
		if _, ok := apiProviderByID(*in.Preferred); !ok && *in.Preferred != "" {
			writeErr(w, 400, "unknown provider")
			return
		}
		_ = s.store.SetUserSetting(r.Context(), u.ID, appAPIPreferredKey, *in.Preferred)
	}
	for id, m := range in.Models {
		p, ok := apiProviderByID(id)
		if !ok {
			writeErr(w, 400, "unknown provider")
			return
		}
		if m != "" && !slices.Contains(s.apiModels(r.Context(), u.ID, p), m) {
			writeErr(w, 400, p.Name+" has no model "+m)
			return
		}
		_ = s.store.SetUserSetting(r.Context(), u.ID, p.modelSetting(), m)
	}
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), u.ID))
}

func (s *Server) handleDeleteAppAPIKey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	p, ok := apiProviderByID(firstNonEmpty(r.URL.Query().Get("provider"), "anthropic"))
	if !ok {
		writeErr(w, 400, "unknown provider")
		return
	}
	for _, k := range []string{p.keySetting(), p.modelsSetting(), p.modelSetting()} {
		if err := s.store.SetUserSetting(r.Context(), u.ID, k, ""); err != nil {
			s.fail(w, err, "remove key")
			return
		}
	}
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), u.ID))
}

// apiKeyModels: what apps can pick thanks to the keys, added to the models
// of the person's logins: Claude's when there is no Claude list, and each
// other key's default model when its engine does not list it already.
func (s *Server) apiKeyModels(ctx context.Context, uid int64, listed []inferenceModel) []inferenceModel {
	keys := s.apiKeys(ctx, uid)
	has := func(id string) bool {
		return slices.ContainsFunc(listed, func(m inferenceModel) bool { return m.ID == id })
	}
	var out []inferenceModel
	for _, p := range apiProviders {
		if keys[p.ID] == "" {
			continue
		}
		switch p.ID {
		case "anthropic":
			if !slices.ContainsFunc(listed, func(m inferenceModel) bool { return m.provider == "claude" }) {
				out = append(out, anthropicAppModels()...)
			}
		default:
			m := s.apiDefaultModel(ctx, uid, p)
			if id := p.Engine + "/" + m; m != "" && !has(id) && core.ValidInferenceModel(id) {
				out = append(out, inferenceModel{InferenceModel: core.InferenceModel{ID: id, Name: p.Name + " · " + m, Description: "on your " + p.Name + " API key"}, provider: p.Engine, model: m})
			}
		}
	}
	return out
}

// inferViaAPI answers an app request on one of the person's API keys.
func (s *Server) inferViaAPI(w http.ResponseWriter, r *http.Request, uid int64, st store.Settings, slug string, keys map[string]string, body *inferenceRequest) {
	model := appModelFor(st, slug)
	if body.Model != "" {
		model = body.Model
	}
	p, key, id, ok := s.apiRoute(r.Context(), uid, keys, model)
	if !ok {
		writeErr(w, 502, "No model to use with your API key; pick one in Pocket AI → Settings → App defaults → API keys for apps.")
		return
	}
	system := body.System
	if body.JSON {
		system += "\nReturn only one valid JSON object. No markdown fences or commentary."
	}
	var images []apiImage
	for _, im := range body.Images {
		images = append(images, apiImage{Mime: im.Mime, Data: im.Data})
	}
	ctx, cancel := context.WithTimeout(r.Context(), 140*time.Second)
	defer cancel()
	var (
		text string
		ti   agent.TurnInfo
		err  error
	)
	switch p.ID {
	case "anthropic":
		text, ti, err = completeViaAPI(ctx, key, id, st.AppEffort, system, body.Prompt, images)
	case "openai":
		text, ti, err = completeOpenAI(ctx, key, id, st.AppEffort, system, body.Prompt, images, body.JSON)
	case "gemini":
		text, ti, err = completeGemini(ctx, key, id, system, body.Prompt, images, body.JSON)
	}
	if err != nil {
		s.log.Warn("app inference (API key) failed", "user", uid, "app", slug, "provider", p.ID, "model", id, "err", err)
		s.noteAPIUse(r.Context(), uid, p, ti, err.Error())
		writeErr(w, 502, err.Error())
		return
	}
	s.noteAPIUse(r.Context(), uid, p, ti, "")
	if body.JSON {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"), "```"))
		if !json.Valid([]byte(text)) {
			writeErr(w, 502, p.Name+" returned invalid JSON")
			return
		}
	}
	writeJSON(w, 200, core.InferenceReply{Text: text, Model: p.ID + "-api/" + id, InputTokens: int(ti.InputTokens + ti.CachedTokens), OutputTokens: int(ti.OutputTokens)})
}
