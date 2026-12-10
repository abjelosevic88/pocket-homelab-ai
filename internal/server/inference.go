package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// handleInference accepts only app-bound delegation. It is deliberately outside
// general account authentication: this scope cannot read threads or run tools.
func (s *Server) handleInference(w http.ResponseWriter, r *http.Request) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer pcx_") || !s.core.Configured() {
		writeErr(w, 401, "a Pocket Core app-link token is required")
		return
	}
	in, err := s.core.Introspect(r.Context(), strings.TrimPrefix(h, "Bearer "))
	if err != nil || in == nil || !in.Active || !in.Delegated() || in.Audience != "ai" || !in.HasScope(core.InferenceScope) || in.User == nil || in.User.Email == "" {
		writeErr(w, 403, "Pocket AI text-generation link rejected")
		return
	}
	u, err := s.coreIdentityUser(r.Context(), in)
	if err != nil {
		s.fail(w, err, "resolve AI identity")
		return
	}
	var body inferenceRequest
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 24<<20)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || strings.TrimSpace(body.Prompt) == "" || len(body.Prompt)+len(body.System) > 300000 {
			writeErr(w, 400, "provide a prompt and system instructions totaling at most 300,000 bytes")
			return
		}
		if dec.Decode(new(any)) != io.EOF {
			writeErr(w, 400, "provide one JSON request object")
			return
		}
		if msg := body.checkImages(); msg != "" {
			writeErr(w, 400, msg)
			return
		}
	}

	select {
	case s.inferenceSlots <- struct{}{}:
		defer func() { <-s.inferenceSlots }()
	default:
		writeErr(w, 429, "Pocket AI is busy; try again shortly")
		return
	}
	st, err := s.store.GetSettings(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err, "AI settings")
		return
	}
	slug := ""
	if in.App != nil {
		slug = in.App.Slug
	}
	hasKey := false
	if r.Method == http.MethodPost {
		// an API key runs everything; without one, what runs by itself waits
		// for a key (app_api_key.go)
		if keys := s.apiKeys(r.Context(), u.ID); len(keys) > 0 {
			s.inferViaAPI(w, r, u.ID, st, slug, keys, &body)
			return
		}
		if body.Background {
			s.writeAPIKeyRequired(w)
			return
		}
	} else {
		hasKey = s.hasAPIKey(r.Context(), u.ID)
	}
	home, err := s.inferenceHome(r.Context(), u, st)
	if err != nil {
		if hasKey { // no Claude Code login for apps, but the key runs them
			s.writeInferenceCatalog(w, appDefaultModel(st), s.apiKeyModels(r.Context(), u.ID, nil), true)
			return
		}
		writeErr(w, 403, err.Error())
		return
	}
	base := filepath.Join(s.cfg.DataDir, "inference")
	if err := os.MkdirAll(base, 0700); err != nil {
		s.fail(w, err, "inference workspace")
		return
	}
	cwd, err := os.MkdirTemp(base, "request-")
	if err != nil {
		s.fail(w, err, "inference workspace")
		return
	}
	defer os.RemoveAll(cwd)
	cwd, _ = filepath.Abs(cwd)
	model := appDefaultModel(st)
	models, err := s.inferenceModels(r.Context(), fmt.Sprintf("%d:%s", u.ID, home), home, cwd)
	if err != nil && hasKey {
		models, err = nil, nil
	}
	if err != nil {
		writeErr(w, 503, "Could not load models from your Claude account; try again shortly")
		return
	}
	if r.Method == http.MethodGet {
		if hasKey {
			models = append(models, s.apiKeyModels(r.Context(), u.ID, models)...)
		}
		s.writeInferenceCatalog(w, model, models, hasKey)
		return
	}
	if body.Model != "" {
		model = body.Model
	}
	var selected *inferenceModel
	for i := range models {
		if models[i].ID == model {
			selected = &models[i]
			break
		}
	}
	if selected == nil {
		writeErr(w, 400, "This model is no longer offered by your Claude account; choose another model in this app or update Pocket AI Settings → App defaults")
		return
	}
	effort := inferenceEffort(st.AppEffort, selected.efforts)
	system := body.System
	if body.JSON {
		system += "\nReturn only one valid JSON object. No markdown fences or commentary."
	}
	ctx, cancel := context.WithTimeout(r.Context(), 140*time.Second)
	defer cancel()
	input := agent.Input{Text: body.Prompt}
	for i, im := range body.Images {
		path := filepath.Join(cwd, fmt.Sprintf("image-%d", i))
		if err := os.WriteFile(path, im.raw, 0600); err != nil {
			s.fail(w, err, "inference image")
			return
		}
		input.Images = append(input.Images, agent.ImageFile{Path: path, Mime: im.Mime})
	}
	text, usage, err := agent.CompleteClaudeInput(ctx, agent.Options{Bin: s.cfg.ClaudeBin, Cwd: cwd, Model: model, Effort: effort, SystemPrompt: system, Env: s.homeEnv(ctx, "claude", home), Log: s.log}, input)
	if err != nil {
		s.log.Warn("app inference failed", "user", u.ID, "err", err)
		writeErr(w, 502, "Pocket AI could not generate an answer; check your Claude account in Pocket AI")
		return
	}
	if body.JSON {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"), "```"))
		if !json.Valid([]byte(text)) {
			writeErr(w, 502, "Pocket AI returned invalid JSON")
			return
		}
	}
	writeJSON(w, 200, core.InferenceReply{Text: text, Model: "pocket-ai/" + model, InputTokens: int(usage.InputTokens), OutputTokens: int(usage.OutputTokens)})
}

// writeInferenceCatalog answers GET /inference/models. APIKey: the person
// has an API key here (Anthropic, OpenAI or Gemini), so what an app does by itself can run; without one
// such requests are refused with code api_key_required (app_api_key.go).
func (s *Server) writeInferenceCatalog(w http.ResponseWriter, model string, models []inferenceModel, hasKey bool) {
	out := struct {
		core.InferenceModels
		APIKey   bool   `json:"api_key"`
		SetupURL string `json:"setup_url"`
	}{InferenceModels: core.InferenceModels{Models: []core.InferenceModel{}, DefaultModel: model, DefaultName: model}, APIKey: hasKey, SetupURL: s.apiKeySetupURL()}
	for _, m := range models {
		out.Models = append(out.Models, m.InferenceModel)
		if m.ID == model {
			out.DefaultName = m.Name
		}
	}
	writeJSON(w, 200, out)
}

// inferenceRequest is core.InferenceRequest with optional pictures: an app
// may send up to four (JPEG, PNG, WebP or GIF, base64, 5 MB each) for the
// model to look at with the prompt — a photo of a piece of clothing, a
// receipt. They are written to the request's own temporary folder and
// removed with it.
type inferenceRequest struct {
	core.InferenceRequest
	Images []inferenceImage `json:"images,omitempty"`
}

type inferenceImage struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
	raw  []byte
}

func (b *inferenceRequest) checkImages() string {
	if len(b.Images) > 4 {
		return "send at most four images"
	}
	for i := range b.Images {
		im := &b.Images[i]
		switch im.Mime {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
		default:
			return "images are JPEG, PNG, WebP or GIF"
		}
		raw, err := base64.StdEncoding.DecodeString(im.Data)
		if err != nil || len(raw) == 0 {
			return "an image is not valid base64"
		}
		if len(raw) > 5<<20 {
			return "an image is larger than 5 MB"
		}
		im.raw = raw
	}
	return ""
}

type inferenceModel struct {
	core.InferenceModel
	efforts  []string
	provider string // claude, or the engine an API key's model belongs to
	model    string // the id the engine itself knows it by
}

// splitEngineModel: "codex/gpt-5" → codex, gpt-5; a plain id is Claude's.
func splitEngineModel(id string) (provider, model string) {
	if p, m, ok := strings.Cut(id, "/"); ok && m != "" && agent.KnownProvider(p) {
		return p, m
	}
	return "claude", id
}

// appModelFor is the model an app gets when it does not name one. This line
// has no per-app defaults, so it is the person's default for all apps.
func appModelFor(st store.Settings, _ string) string {
	return appDefaultModel(st)
}

type inferenceModelEntry struct {
	models []inferenceModel
	at     time.Time
}

// Cache only catalog data, scoped to the caller and selected account. Account
// access and Core grants are checked on every request before consulting this.
func (s *Server) inferenceModels(ctx context.Context, key, home, cwd string) ([]inferenceModel, error) {
	s.inferenceModelsMu.Lock()
	defer s.inferenceModelsMu.Unlock()
	if cached, ok := s.inferenceModelCache[key]; ok && time.Since(cached.at) < 5*time.Minute {
		return cached.models, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	provider := agent.ProbeInferenceClaude(ctx, s.cfg.ClaudeBin, cwd, s.homeEnv(ctx, "claude", home))
	models := []inferenceModel{}
	for _, m := range provider.Models {
		// "default" is represented by the explicit follow-Pocket-AI option.
		if m.ID != "default" && m.ID != "" && core.ValidInferenceModel(m.ID) {
			models = append(models, inferenceModel{InferenceModel: core.InferenceModel{ID: m.ID, Name: m.Name, Description: m.Description}, efforts: m.Efforts, provider: "claude", model: m.ID})
		}
	}
	if !provider.Available || len(models) == 0 {
		return nil, errors.New("model discovery unavailable")
	}
	if s.inferenceModelCache == nil {
		s.inferenceModelCache = map[string]inferenceModelEntry{}
	}
	// Evict expired entries so old accounts do not accumulate indefinitely.
	for k, v := range s.inferenceModelCache {
		if time.Since(v.at) >= 5*time.Minute {
			delete(s.inferenceModelCache, k)
		}
	}
	s.inferenceModelCache[key] = inferenceModelEntry{models: models, at: time.Now()}
	return models, nil
}

func claudeDefaultModel(st store.Settings) string {
	if st.Claude.Model == "" || st.Claude.Model == "default" {
		return "sonnet"
	}
	return st.Claude.Model
}

func appDefaultModel(st store.Settings) string {
	if st.AppModel != "" {
		return st.AppModel
	}
	return claudeDefaultModel(st)
}

func (s *Server) inferenceHome(ctx context.Context, u *store.User, st store.Settings) (string, error) {
	id := st.Claude.Account
	if st.AppAccount >= 0 {
		id = st.AppAccount
	}
	if err := s.checkAccount(ctx, u, "claude", id); err != nil {
		return "", err
	}
	home := s.defaultHome("claude")
	if id != 0 {
		a, err := s.store.GetAccount(ctx, id)
		if err != nil || !s.mayUseAccount(ctx, u, a) || a.Provider != "claude" {
			return "", errors.New("Claude account unavailable")
		}
		home = a.Home
	}
	return home, nil
}

// The personal settings screen uses the same account and catalog as delegated
// generation; it never accesses somebody else's provider list or credentials.
func (s *Server) personalInferenceModels(ctx context.Context, u *store.User, st store.Settings) ([]inferenceModel, error) {
	home, err := s.inferenceHome(ctx, u, st)
	if err != nil {
		return nil, err
	}
	select {
	case s.inferenceSlots <- struct{}{}:
		defer func() { <-s.inferenceSlots }()
	default:
		return nil, errors.New("Pocket AI is busy; try again shortly")
	}
	base := filepath.Join(s.cfg.DataDir, "inference")
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	cwd, err := os.MkdirTemp(base, "models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	cwd, _ = filepath.Abs(cwd)
	return s.inferenceModels(ctx, fmt.Sprintf("%d:%s", u.ID, home), home, cwd)
}

func (s *Server) handleAppModels(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	st, err := s.store.GetSettings(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err, "settings")
		return
	}
	models, err := s.personalInferenceModels(r.Context(), u, st)
	if err != nil {
		writeErr(w, 503, err.Error())
		return
	}
	out := struct {
		core.InferenceModels
		ModelEfforts       map[string][]string `json:"model_efforts"`
		DefaultEffort      string              `json:"default_effort"`
		ClaudeDefaultModel string              `json:"claude_default_model"`
		ClaudeDefaultName  string              `json:"claude_default_name"`
	}{ModelEfforts: map[string][]string{}, InferenceModels: core.InferenceModels{Models: []core.InferenceModel{}, DefaultModel: appDefaultModel(st), DefaultName: appDefaultModel(st)}, ClaudeDefaultModel: claudeDefaultModel(st), ClaudeDefaultName: claudeDefaultModel(st)}
	for _, m := range models {
		out.Models = append(out.Models, m.InferenceModel)
		out.ModelEfforts[m.ID] = append([]string{}, m.efforts...)
		if m.ID == out.DefaultModel {
			out.DefaultName = m.Name
			out.DefaultEffort = inferenceEffort(st.AppEffort, m.efforts)
		}
		if m.ID == out.ClaudeDefaultModel {
			out.ClaudeDefaultName = m.Name
		}
	}
	writeJSON(w, 200, out)
}

func supportsEffort(levels []string, effort string) bool {
	for _, level := range levels {
		if level == effort {
			return true
		}
	}
	return false
}

// A shared effort also applies to app-specific models. Unsupported levels use
// Automatic: medium when available, otherwise let the model choose.
func inferenceEffort(preferred string, supported []string) string {
	if preferred != "" && supportsEffort(supported, preferred) {
		return preferred
	}
	if supportsEffort(supported, "medium") {
		return "medium"
	}
	return ""
}
