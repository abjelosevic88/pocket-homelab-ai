package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
		if err := dec.Decode(&body); err != nil {
			writeErr(w, 400, inferenceDecodeError(err))
			return
		}
		if strings.TrimSpace(body.Prompt) == "" {
			writeErr(w, 400, "provide a prompt")
			return
		}
		if len(body.Prompt)+len(body.System) > 300000 {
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
	slug, appName := "", ""
	if in.App != nil {
		slug, appName = in.App.Slug, firstNonEmpty(in.App.Name, in.App.Slug)
	}
	if slug != "" && validAppSlug(slug) && st.AppSeen[slug] != appName {
		if err := s.store.NoteInferenceApp(r.Context(), u.ID, st.AppSeen, slug, appName); err != nil {
			s.log.Warn("note inference app", "app", slug, "err", err)
		}
	}
	// Apps are answered on the person's own API key, never on a Claude,
	// ChatGPT or Google subscription: a subscription is for that person's
	// own use of the agent, and Anthropic's, OpenAI's and Google's terms do
	// not let a product route other apps' requests through one. Without a
	// key the app is told where to add one (app_api_key.go), whether the
	// person pressed something or the app works by itself.
	keys := s.apiKeys(r.Context(), u.ID)
	if r.Method == http.MethodPost {
		if len(keys) == 0 {
			s.writeAPIKeyRequired(w)
			return
		}
		s.inferViaAPI(w, r, u.ID, st, slug, keys, &body)
		return
	}
	// the models the keys bring; none without a key, and the app shows
	// setup_url instead
	model := appModelFor(st, slug)
	out := struct {
		core.InferenceModels
		// APIKey: the person has an API key here, so apps get answers;
		// without one every request is refused with code api_key_required
		// (app_api_key.go).
		APIKey   bool   `json:"api_key"`
		SetupURL string `json:"setup_url"`
	}{InferenceModels: core.InferenceModels{Models: []core.InferenceModel{}, DefaultModel: model, DefaultName: model}, APIKey: len(keys) > 0, SetupURL: s.apiKeySetupURL()}
	for _, m := range s.apiKeyModels(r.Context(), u.ID, nil) {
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
// receipt. They go to the API with the request and are kept nowhere.
type inferenceRequest struct {
	core.InferenceRequest
	Images []inferenceImage `json:"images,omitempty"`
}

type inferenceImage struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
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
	}
	return ""
}

type inferenceModel struct {
	core.InferenceModel
	efforts  []string
	provider string // claude, codex or an ACP agent
	model    string // the id the engine itself knows it by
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

// The personal settings screen uses the same accounts and catalog as delegated
// generation; it never accesses somebody else's provider list or credentials.
func (s *Server) personalInferenceModels(ctx context.Context, u *store.User, st store.Settings) ([]inferenceModel, error) {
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
	models, claudeErr := s.appInferenceModels(ctx, u, st, cwd)
	if len(models) == 0 {
		if claudeErr == nil {
			claudeErr = errors.New("no models available")
		}
		return nil, claudeErr
	}
	return models, nil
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
	type appView struct {
		Slug  string `json:"slug"`
		Name  string `json:"name"`
		Model string `json:"model"` // "" = the default for all apps
		// Off: why the app cannot ask yet (its link in Core is off); "" = it can
		Off string `json:"off,omitempty"`
	}
	out := struct {
		core.InferenceModels
		ModelEfforts       map[string][]string `json:"model_efforts"`
		Engines            map[string]string   `json:"engines"` // model id → claude, codex, gemini, …
		DefaultEffort      string              `json:"default_effort"`
		ClaudeDefaultModel string              `json:"claude_default_model"`
		ClaudeDefaultName  string              `json:"claude_default_name"`
		ClaudeMissing      bool                `json:"claude_missing"` // the Claude list did not load
		Apps               []appView           `json:"apps"`
	}{ModelEfforts: map[string][]string{}, Engines: map[string]string{}, InferenceModels: core.InferenceModels{Models: []core.InferenceModel{}, DefaultModel: appDefaultModel(st), DefaultName: appDefaultModel(st)}, ClaudeDefaultModel: claudeDefaultModel(st), ClaudeDefaultName: claudeDefaultModel(st), Apps: []appView{}}
	for _, m := range models {
		out.Models = append(out.Models, m.InferenceModel)
		out.ModelEfforts[m.ID] = append([]string{}, m.efforts...)
		out.Engines[m.ID] = m.provider
		if m.ID == out.DefaultModel {
			out.DefaultName = m.Name
			out.DefaultEffort = inferenceEffort(st.AppEffort, m.efforts)
		}
		if m.ID == out.ClaudeDefaultModel {
			out.ClaudeDefaultName = m.Name
		}
	}
	out.ClaudeMissing = !slices.ContainsFunc(models, func(m inferenceModel) bool { return m.provider == "claude" })
	// every app with a text-generation link to Pocket AI (Core), then the
	// ones that asked before Core could say, then ones with a saved default
	listed := map[string]bool{}
	for _, a := range s.inferenceLinkedApps(r.Context(), u) {
		if validAppSlug(a.App) && !listed[a.App] {
			v := appView{Slug: a.App, Name: firstNonEmpty(a.Name, st.AppSeen[a.App], a.App), Model: st.AppModels[a.App]}
			if !a.On {
				v.Off = firstNonEmpty(a.Detail, "its Pocket AI link is off in Pocket Core")
			}
			out.Apps, listed[a.App] = append(out.Apps, v), true
		}
	}
	for slug, name := range st.AppSeen {
		if !listed[slug] {
			out.Apps, listed[slug] = append(out.Apps, appView{Slug: slug, Name: name, Model: st.AppModels[slug]}), true
		}
	}
	for slug, model := range st.AppModels {
		if !listed[slug] && model != "" {
			out.Apps, listed[slug] = append(out.Apps, appView{Slug: slug, Name: slug, Model: model}), true
		}
	}
	sort.Slice(out.Apps, func(i, j int) bool { return strings.ToLower(out.Apps[i].Name) < strings.ToLower(out.Apps[j].Name) })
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

// inferenceDecodeError says why a request could not be read. A field this
// Pocket AI does not know means the app is newer than it (an older Pocket AI
// answered every unreadable request "at most 300,000 bytes", which sent
// people looking at their prompt size; Pocket Flows GitHub issue #2).
func inferenceDecodeError(err error) string {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return "the request is larger than 24 MB"
	}
	if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return "this Pocket AI does not know the field " + field + " the app sent; the app is newer than Pocket AI, so update Pocket AI"
	}
	return "the request is not valid JSON: " + err.Error()
}
