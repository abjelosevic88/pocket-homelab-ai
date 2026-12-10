package server

// An Anthropic API key for connected apps.
//
// Apps ask Pocket AI for text in two ways: because the person pressed
// something (a button, a question), or by themselves (Money sorting every new
// expense, PR Review writing walkthroughs, Voice tidying memos). Anthropic's
// terms keep a Claude subscription for people using Claude Code and Claude
// themselves; software that calls Claude on its own should use an API key.
// So:
//
//   - with a key, every app request runs on it (the Messages API, billed to
//     the person's Claude Console account), whatever the app's model is;
//   - without one, a request the app marks as automatic ("background") is
//     refused with code api_key_required and the address of the setup steps,
//     and requests a person made run on their Claude Code login as before.
//
// The key is the person's own (user_settings, sealed like every other
// secret); it is never sent back to the browser, only its last four
// characters. What it used is counted per month for the settings page.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

const (
	appAPIKeyKey   = "app_api_key"   // user setting: the sealed key
	appAPIUsageKey = "app_api_usage" // user setting: this month's use (apiUsage JSON)
	appAPIModel    = "claude-sonnet-5-5"
)

// anthropicBaseURL is the API's address (a var for tests).
var anthropicBaseURL = "https://api.anthropic.com"

func (s *Server) appAPIKeyRoutes(r chi.Router) {
	r.Get("/settings/app-api-key", s.handleGetAppAPIKey)
	r.Put("/settings/app-api-key", s.handlePutAppAPIKey)
	r.Delete("/settings/app-api-key", s.handleDeleteAppAPIKey)
}

// appAPIKey is the person's key ("" when they have none).
func (s *Server) appAPIKey(ctx context.Context, uid int64) string {
	sealed := s.store.UserSetting(ctx, uid, appAPIKeyKey)
	if sealed == "" {
		return ""
	}
	key, err := s.open(sealed)
	if err != nil {
		s.log.Warn("app API key: cannot open", "user", uid, "err", err)
		return ""
	}
	return key
}

// apiKeySetupURL is where the setup steps are.
func (s *Server) apiKeySetupURL() string {
	return s.cfg.BaseURL + "/settings/app-defaults#api-key"
}

// apiKeyRequiredMsg is what an app shows when something automatic needs a key.
func (s *Server) apiKeyRequiredMsg() string {
	return "This runs by itself, so it needs an Anthropic API key (Anthropic's terms keep a Claude subscription for your own use). Add one in Pocket AI → Settings → App defaults → API key for apps: " + s.apiKeySetupURL()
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
	CostUSD  float64 `json:"cost_usd"`
	LastUsed string  `json:"last_used,omitempty"`
	LastErr  string  `json:"last_error,omitempty"`
}

func (s *Server) apiUsageOf(ctx context.Context, uid int64) apiUsage {
	var u apiUsage
	_ = json.Unmarshal([]byte(s.store.UserSetting(ctx, uid, appAPIUsageKey)), &u)
	if month := time.Now().Format("2006-01"); u.Month != month {
		u = apiUsage{Month: month, LastErr: u.LastErr}
	}
	return u
}

func (s *Server) noteAPIUse(ctx context.Context, uid int64, ti agent.TurnInfo, failure string) {
	s.apiUsageMu.Lock()
	defer s.apiUsageMu.Unlock()
	u := s.apiUsageOf(ctx, uid)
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
	_ = s.store.SetUserSetting(ctx, uid, appAPIUsageKey, string(b))
}

type appAPIKeyView struct {
	Set      bool     `json:"set"`
	Last4    string   `json:"last4,omitempty"`
	Model    string   `json:"model"` // what a Claude model runs as on the API
	Usage    apiUsage `json:"usage"`
	SetupURL string   `json:"setup_url"`
}

func (s *Server) appAPIKeyView(ctx context.Context, uid int64) appAPIKeyView {
	v := appAPIKeyView{Usage: s.apiUsageOf(ctx, uid), SetupURL: s.apiKeySetupURL()}
	if key := s.appAPIKey(ctx, uid); key != "" {
		v.Set, v.Last4 = true, key[max(0, len(key)-4):]
	}
	st, _ := s.store.GetSettings(ctx, uid)
	v.Model = apiModelID(appDefaultModel(st))
	return v
}

func (s *Server) handleGetAppAPIKey(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), userFrom(r.Context()).ID))
}

func (s *Server) handlePutAppAPIKey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var in struct {
		Key string `json:"key"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	key := strings.TrimSpace(in.Key)
	if !strings.HasPrefix(key, "sk-ant-") || len(key) < 30 || strings.ContainsAny(key, " \t\r\n") {
		writeErr(w, 400, "That is not an Anthropic API key: it starts with sk-ant- (copy it from platform.claude.com → API keys).")
		return
	}
	if strings.HasPrefix(key, "sk-ant-admin") {
		writeErr(w, 400, "That is an Admin key; create a normal API key instead (platform.claude.com → API keys → Create key).")
		return
	}
	if strings.HasPrefix(key, "sk-ant-oat") {
		writeErr(w, 400, "That is a Claude subscription token, not an API key. Create an API key at platform.claude.com → API keys.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := checkAnthropicKey(ctx, key); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	sealed, err := s.seal(key)
	if err != nil {
		s.fail(w, err, "seal key")
		return
	}
	if err := s.store.SetUserSetting(r.Context(), u.ID, appAPIKeyKey, sealed); err != nil {
		s.fail(w, err, "save key")
		return
	}
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), u.ID))
}

func (s *Server) handleDeleteAppAPIKey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if err := s.store.SetUserSetting(r.Context(), u.ID, appAPIKeyKey, ""); err != nil {
		s.fail(w, err, "remove key")
		return
	}
	writeJSON(w, 200, s.appAPIKeyView(r.Context(), u.ID))
}

func anthropicClient(key string) anthropic.Client {
	return anthropic.NewClient(option.WithAPIKey(key), option.WithBaseURL(anthropicBaseURL), option.WithMaxRetries(2))
}

// checkAnthropicKey asks the API whether the key works (listing models costs
// nothing) and says in plain words what is wrong when it does not.
func checkAnthropicKey(ctx context.Context, key string) error {
	c := anthropicClient(key)
	_, err := c.Models.List(ctx, anthropic.ModelListParams{Limit: anthropic.Int(1)})
	if err == nil {
		return nil
	}
	return errors.New(apiErrText(err, "Anthropic did not accept the key"))
}

// apiErrText turns an API error into a sentence a person can act on.
func apiErrText(err error, prefix string) string {
	var ae *anthropic.Error
	if errors.As(err, &ae) {
		switch ae.StatusCode {
		case 401:
			return prefix + ": the key is wrong or was deleted. Create a new one at platform.claude.com → API keys."
		case 403:
			return prefix + ": the key may not use the API (check its workspace and permissions at platform.claude.com)."
		case 402:
			return prefix + ": the account has no credit left. Add credit at platform.claude.com → Billing."
		case 429:
			return prefix + ": too many requests or the spend limit is reached (platform.claude.com → Limits)."
		case 400:
			if strings.Contains(strings.ToLower(ae.Error()), "credit") {
				return prefix + ": the account has no credit left. Add credit at platform.claude.com → Billing."
			}
		}
		if ae.StatusCode >= 500 {
			return prefix + ": Anthropic's API is having trouble; try again shortly."
		}
		return prefix + " (HTTP " + http.StatusText(ae.StatusCode) + ")."
	}
	return prefix + ": " + oneLine(err.Error(), 200)
}

// apiModelID is the API's id for an app model: Claude Code's short names
// map to the current model of the family; ids of other engines (and
// "default") map to Sonnet, which is what an app gets on the API unless it
// names a Claude model.
func apiModelID(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	if i := strings.IndexByte(m, '['); i > 0 { // "opus[1m]"
		m = m[:i]
	}
	switch {
	case strings.HasPrefix(m, "claude-"):
		return m
	case m == "opus" || strings.HasPrefix(m, "opus"):
		return "claude-opus-5-5"
	case m == "haiku" || strings.HasPrefix(m, "haiku"):
		return "claude-haiku-5-5"
	case m == "fable" || strings.HasPrefix(m, "fable"):
		return "claude-fable-5-2"
	}
	return appAPIModel
}

// apiPrice is list price per million tokens (input, output, cache read),
// only to show what the month cost; the bill is Anthropic's.
func apiPrice(model string) (in, out, cached float64) {
	switch {
	case strings.HasPrefix(model, "claude-fable-5-2"):
		return 8, 40, 0.20
	case strings.HasPrefix(model, "claude-opus-5-5"):
		return 4, 20, 0.20
	case strings.HasPrefix(model, "claude-haiku-5-5"):
		return 0.10, 0.50, 0.01
	case strings.HasPrefix(model, "claude-sonnet-5-5"):
		return 2, 10, 0.10
	case strings.Contains(model, "opus"):
		return 5, 25, 0.50
	case strings.Contains(model, "haiku"):
		return 1, 5, 0.10
	}
	return 3, 15, 0.30
}

type apiImage struct {
	Mime string
	Data string // base64
}

// completeViaAPI runs one app request on the Messages API. Opus and Sonnet
// get Anthropic's server-side fallback so a request a safety check declines
// is answered by another model instead of failing.
func completeViaAPI(ctx context.Context, key, model, effort, system, prompt string, images []apiImage) (string, agent.TurnInfo, error) {
	start := time.Now()
	blocks := []anthropic.BetaContentBlockParamUnion{}
	for _, im := range images {
		blocks = append(blocks, anthropic.BetaContentBlockParamUnion{OfImage: &anthropic.BetaImageBlockParam{
			Source: anthropic.BetaImageBlockParamSourceUnion{OfBase64: &anthropic.BetaBase64ImageSourceParam{Data: im.Data, MediaType: anthropic.BetaBase64ImageSourceMediaType(im.Mime)}},
		}})
	}
	blocks = append(blocks, anthropic.NewBetaTextBlock(prompt))
	p := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: 16000,
		Messages:  []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(blocks...)},
	}
	if strings.TrimSpace(system) != "" {
		p.System = []anthropic.BetaTextBlockParam{{Text: system}}
	}
	switch effort {
	case "low", "medium", "high", "xhigh", "max":
		p.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(effort)}
	}
	if strings.HasPrefix(model, "claude-opus-5-5") || strings.HasPrefix(model, "claude-sonnet-5-5") || strings.HasPrefix(model, "claude-fable-5-2") {
		p.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}
	c := anthropicClient(key)
	msg, err := c.Beta.Messages.New(ctx, p)
	if err != nil {
		return "", agent.TurnInfo{}, errors.New(apiErrText(err, "The Anthropic API refused the request"))
	}
	var text strings.Builder
	for _, b := range msg.Content {
		if t, ok := b.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	u := msg.Usage
	in, out, cached := apiPrice(string(msg.Model))
	ti := agent.TurnInfo{OK: true, DurationMS: time.Since(start).Milliseconds(),
		InputTokens: u.InputTokens + u.CacheCreationInputTokens, OutputTokens: u.OutputTokens, CachedTokens: u.CacheReadInputTokens}
	ti.CostUSD = (float64(u.InputTokens)*in + float64(u.CacheCreationInputTokens)*in*1.25 + float64(u.CacheReadInputTokens)*cached + float64(u.OutputTokens)*out) / 1e6
	if msg.StopReason == anthropic.BetaStopReasonRefusal {
		return "", ti, errors.New("Claude declined this request")
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", ti, errors.New("the Anthropic API returned no text")
	}
	return text.String(), ti, nil
}

// apiOnlyModels: what apps can pick when only the API key is there (no
// Claude Code login to list models from).
func apiOnlyModels() []inferenceModel {
	return []inferenceModel{
		{InferenceModel: core.InferenceModel{ID: "sonnet", Name: "Sonnet", Description: "Claude Sonnet 5.5 · a good default"}, provider: "claude", model: "sonnet", efforts: []string{"low", "medium", "high", "xhigh", "max"}},
		{InferenceModel: core.InferenceModel{ID: "haiku", Name: "Haiku", Description: "Claude Haiku 5.5 · cheapest, for simple jobs"}, provider: "claude", model: "haiku", efforts: []string{"low", "medium", "high", "xhigh", "max"}},
		{InferenceModel: core.InferenceModel{ID: "opus", Name: "Opus", Description: "Claude Opus 5.5 · most capable, costs most"}, provider: "claude", model: "opus", efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	}
}

// inferViaAPI answers an app request on the person's API key.
func (s *Server) inferViaAPI(w http.ResponseWriter, r *http.Request, uid int64, st store.Settings, slug, key string, body *inferenceRequest) {
	model := appModelFor(st, slug)
	if body.Model != "" {
		model = body.Model
	}
	if p, _ := splitEngineModel(model); p != "claude" {
		model = appAPIModel // another engine's model: Claude on the key instead
	}
	id := apiModelID(model)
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
	text, ti, err := completeViaAPI(ctx, key, id, st.AppEffort, system, body.Prompt, images)
	if err != nil {
		s.log.Warn("app inference (API key) failed", "user", uid, "app", slug, "model", id, "err", err)
		s.noteAPIUse(r.Context(), uid, ti, err.Error())
		writeErr(w, 502, err.Error())
		return
	}
	s.noteAPIUse(r.Context(), uid, ti, "")
	if body.JSON {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"), "```"))
		if !json.Valid([]byte(text)) {
			writeErr(w, 502, "Claude returned invalid JSON")
			return
		}
	}
	writeJSON(w, 200, core.InferenceReply{Text: text, Model: "anthropic-api/" + id, InputTokens: int(ti.InputTokens + ti.CachedTokens), OutputTokens: int(ti.OutputTokens)})
}
