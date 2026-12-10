package server

// The Anthropic side of API keys for apps (app_api_key.go): the Messages API
// through the official SDK.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// anthropicBaseURL is the API's address (a var for tests).
var anthropicBaseURL = "https://api.anthropic.com"

// anthropicModels: what an Anthropic key answers models of other engines with.
var anthropicModels = []string{"claude-sonnet-5-5", "claude-haiku-5-5", "claude-opus-5-5", "claude-fable-5-2"}

// anthropicAppModels: Claude models apps can pick when only the key is there
// (no Claude Code login to list models from).
func anthropicAppModels() []inferenceModel {
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	return []inferenceModel{
		{InferenceModel: core.InferenceModel{ID: "sonnet", Name: "Sonnet", Description: "Claude Sonnet 5.5 · a good default"}, provider: "claude", model: "sonnet", efforts: efforts},
		{InferenceModel: core.InferenceModel{ID: "haiku", Name: "Haiku", Description: "Claude Haiku 5.5 · cheapest, for simple jobs"}, provider: "claude", model: "haiku", efforts: efforts},
		{InferenceModel: core.InferenceModel{ID: "opus", Name: "Opus", Description: "Claude Opus 5.5 · most capable, costs most"}, provider: "claude", model: "opus", efforts: efforts},
	}
}

type apiImage struct {
	Mime string
	Data string // base64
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
