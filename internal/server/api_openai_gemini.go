package server

// The OpenAI and Google Gemini side of API keys for apps (app_api_key.go):
// plain HTTPS to OpenAI's Chat Completions and Gemini's generateContent.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// The APIs' addresses (vars for tests).
var (
	openaiBaseURL = "https://api.openai.com"
	geminiBaseURL = "https://generativelanguage.googleapis.com"
)

var apiHTTP = &http.Client{Timeout: 150 * time.Second}

// apiStatusError is an API's answer that was not 2xx.
type apiStatusError struct {
	Status  int
	Message string // the API's own words
	Code    string // its error code/status ("insufficient_quota", "API_KEY_INVALID"…)
}

func (e *apiStatusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message) }

// apiDo sends one request and decodes a 2xx JSON answer into out.
func apiDo(ctx context.Context, method, url string, header map[string]string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := apiHTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if res.StatusCode/100 != 2 {
		// OpenAI: {"error":{"message","type","code"}}; Gemini: {"error":{"code","message","status","details":[{"reason"}]}}
		var e struct {
			Error struct {
				Message string          `json:"message"`
				Type    string          `json:"type"`
				Code    json.RawMessage `json:"code"`
				Status  string          `json:"status"`
				Details []struct {
					Reason string `json:"reason"`
				} `json:"details"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		code := strings.Trim(string(e.Error.Code), `"`)
		if _, err := strconv.Atoi(code); err == nil || code == "null" {
			code = ""
		}
		for _, d := range e.Error.Details {
			if d.Reason != "" {
				code = d.Reason
			}
		}
		code = firstNonEmpty(code, e.Error.Status, e.Error.Type)
		return &apiStatusError{Status: res.StatusCode, Message: oneLine(firstNonEmpty(e.Error.Message, string(raw)), 300), Code: code}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// openaiErrText / geminiErrText: an API error as a sentence a person can act on.
func openaiErrText(err error, prefix string) string {
	var ae *apiStatusError
	if !errors.As(err, &ae) {
		return prefix + ": " + oneLine(err.Error(), 200)
	}
	switch {
	case ae.Status == 401:
		return prefix + ": the key is wrong or was deleted. Create a new one at platform.openai.com → API keys."
	case ae.Code == "insufficient_quota" || ae.Status == 402:
		return prefix + ": the account has no credit left or reached its budget. Check platform.openai.com → Settings → Billing and Limits."
	case ae.Status == 429:
		return prefix + ": too many requests right now; try again shortly."
	case ae.Status == 403:
		return prefix + ": the key may not use this (check the key's project and permissions at platform.openai.com)."
	case ae.Status == 404:
		return prefix + ": the model is not available to this key (" + ae.Message + ")."
	case ae.Status >= 500:
		return prefix + ": OpenAI's API is having trouble; try again shortly."
	}
	return prefix + ": " + ae.Message
}

func geminiErrText(err error, prefix string) string {
	var ae *apiStatusError
	if !errors.As(err, &ae) {
		return prefix + ": " + oneLine(err.Error(), 200)
	}
	switch {
	case ae.Code == "API_KEY_INVALID" || ae.Status == 401 || (ae.Status == 400 && strings.Contains(strings.ToLower(ae.Message), "api key")):
		return prefix + ": the key is wrong or was deleted. Create a new one at aistudio.google.com → Get API key."
	case ae.Status == 403:
		return prefix + ": the key may not use the Gemini API (check its restrictions in Google Cloud, or create a new key in AI Studio)."
	case ae.Status == 429:
		return prefix + ": the key's quota is used up for now. On the free tier wait a bit; for more, turn on billing for its project in AI Studio."
	case ae.Status == 404:
		return prefix + ": the model is not available to this key (" + ae.Message + ")."
	case ae.Status >= 500:
		return prefix + ": Google's Gemini API is having trouble; try again shortly."
	}
	return prefix + ": " + ae.Message
}

// --- OpenAI ---

func openaiHeader(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}

// openaiSkip: model ids that are not for text answers.
var openaiSkip = []string{"audio", "realtime", "tts", "transcribe", "whisper", "image", "dall-e", "embedding", "moderation", "search", "instruct", "computer-use", "babbage", "davinci", "sora", "-16k"}

var datedID = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$|-\d{4}$`)

// listOpenAIModels checks the key and lists the chat models it may use.
func listOpenAIModels(ctx context.Context, key string) ([]string, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := apiDo(ctx, "GET", openaiBaseURL+"/v1/models", openaiHeader(key), nil, &out); err != nil {
		return nil, errors.New(openaiErrText(err, "OpenAI did not accept the key"))
	}
	var ids []string
next:
	for _, m := range out.Data {
		id := m.ID
		if !(strings.HasPrefix(id, "gpt-") || regexp.MustCompile(`^o\d`).MatchString(id)) || datedID.MatchString(id) {
			continue
		}
		for _, bad := range openaiSkip {
			if strings.Contains(id, bad) {
				continue next
			}
		}
		ids = append(ids, id)
	}
	sortModels(ids)
	return ids, nil
}

var versionRe = regexp.MustCompile(`^(?:gpt|gemini)-(\d+)(?:\.(\d+))?`)

// modelVersion: 5.5 for "gpt-5.5-mini", 3 for "gemini-3-flash"; 0 when unknown.
func modelVersion(id string) float64 {
	m := versionRe.FindStringSubmatch(id)
	if m == nil {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1]+"."+firstNonEmpty(m[2], "0"), 64)
	return v
}

// sortModels: newest family first, then by name.
func sortModels(ids []string) {
	sort.SliceStable(ids, func(i, j int) bool {
		if a, b := modelVersion(ids[i]), modelVersion(ids[j]); a != b {
			return a > b
		}
		return ids[i] < ids[j]
	})
}

// pickOpenAIDefault: the newest plain "gpt-N(.M)", else the newest "-mini",
// else the first.
func pickOpenAIDefault(ids []string) string {
	plain := regexp.MustCompile(`^gpt-\d+(\.\d+)?$`)
	best := ""
	for _, id := range ids {
		if plain.MatchString(id) && (best == "" || modelVersion(id) > modelVersion(best)) {
			best = id
		}
	}
	if best != "" {
		return best
	}
	for _, id := range ids {
		if strings.HasPrefix(id, "gpt-") && strings.HasSuffix(id, "-mini") && (best == "" || modelVersion(id) > modelVersion(best)) {
			best = id
		}
	}
	if best == "" && len(ids) > 0 {
		best = ids[0]
	}
	return best
}

// openaiReasons: models that take reasoning_effort.
var openaiReasons = regexp.MustCompile(`^(o\d|gpt-[5-9]|gpt-\d\d)`)

func completeOpenAI(ctx context.Context, key, model, effort, system, prompt string, images []apiImage, wantJSON bool) (string, agent.TurnInfo, error) {
	start := time.Now()
	content := []map[string]any{{"type": "text", "text": prompt}}
	for _, im := range images {
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + im.Mime + ";base64," + im.Data}})
	}
	msgs := []map[string]any{}
	if strings.TrimSpace(system) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": content})
	body := map[string]any{"model": model, "messages": msgs}
	if wantJSON {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	if openaiReasons.MatchString(model) {
		switch effort {
		case "low", "medium", "high":
			body["reasoning_effort"] = effort
		case "xhigh", "max":
			body["reasoning_effort"] = "high"
		}
	}
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
			Details    struct {
				Cached int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	err := apiDo(ctx, "POST", openaiBaseURL+"/v1/chat/completions", openaiHeader(key), body, &out)
	var ae *apiStatusError
	if errors.As(err, &ae) && ae.Status == 400 && body["reasoning_effort"] != nil && strings.Contains(ae.Message, "reasoning") {
		delete(body, "reasoning_effort") // a model that does not take it
		err = apiDo(ctx, "POST", openaiBaseURL+"/v1/chat/completions", openaiHeader(key), body, &out)
	}
	if err != nil {
		return "", agent.TurnInfo{}, errors.New(openaiErrText(err, "The OpenAI API refused the request"))
	}
	ti := agent.TurnInfo{OK: true, DurationMS: time.Since(start).Milliseconds(),
		InputTokens: out.Usage.Prompt - out.Usage.Details.Cached, CachedTokens: out.Usage.Details.Cached, OutputTokens: out.Usage.Completion}
	if len(out.Choices) == 0 {
		return "", ti, errors.New("the OpenAI API returned no answer")
	}
	c := out.Choices[0]
	if c.Message.Refusal != "" || c.FinishReason == "content_filter" {
		return "", ti, errors.New("the OpenAI model declined this request")
	}
	if strings.TrimSpace(c.Message.Content) == "" {
		return "", ti, errors.New("the OpenAI API returned no text")
	}
	return c.Message.Content, ti, nil
}

// --- Google Gemini ---

func geminiHeader(key string) map[string]string { return map[string]string{"x-goog-api-key": key} }

var geminiSkip = []string{"embedding", "tts", "image", "live", "aqa", "audio", "veo", "imagen", "robotics", "computer-use", "learnlm", "gemma"}

// listGeminiModels checks the key and lists the text models it may use.
func listGeminiModels(ctx context.Context, key string) ([]string, error) {
	var ids []string
	page := ""
	for range 5 {
		var out struct {
			Models []struct {
				Name    string   `json:"name"`
				Methods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			Next string `json:"nextPageToken"`
		}
		url := geminiBaseURL + "/v1beta/models?pageSize=1000"
		if page != "" {
			url += "&pageToken=" + page
		}
		if err := apiDo(ctx, "GET", url, geminiHeader(key), nil, &out); err != nil {
			return nil, errors.New(geminiErrText(err, "Google did not accept the key"))
		}
	next:
		for _, m := range out.Models {
			id := strings.TrimPrefix(m.Name, "models/")
			if !strings.HasPrefix(id, "gemini-") || !containsStr(m.Methods, "generateContent") {
				continue
			}
			for _, bad := range geminiSkip {
				if strings.Contains(id, bad) {
					continue next
				}
			}
			ids = append(ids, id)
		}
		if page = out.Next; page == "" {
			break
		}
	}
	sortModels(ids)
	return ids, nil
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// pickGeminiDefault: the newest stable Flash (not Lite), else the newest
// Flash, else the first. Flash is quick and cheap, fine for app jobs.
func pickGeminiDefault(ids []string) string {
	score := func(id string) float64 {
		if !strings.Contains(id, "flash") || strings.Contains(id, "lite") {
			return -500
		}
		v := modelVersion(id) * 10
		if strings.Contains(id, "preview") || strings.Contains(id, "exp") || datedID.MatchString(id) {
			v -= 100 // a stable model first
		}
		if strings.HasPrefix(id, "gemini-flash-latest") {
			v = -50 // an alias; prefer a named model
		}
		return v
	}
	best, bestScore := "", -1000.0
	for _, id := range ids {
		if sc := score(id); sc > bestScore {
			best, bestScore = id, sc
		}
	}
	return best
}

func completeGemini(ctx context.Context, key, model, system, prompt string, images []apiImage, wantJSON bool) (string, agent.TurnInfo, error) {
	start := time.Now()
	parts := []map[string]any{}
	for _, im := range images {
		parts = append(parts, map[string]any{"inlineData": map[string]string{"mimeType": im.Mime, "data": im.Data}})
	}
	parts = append(parts, map[string]any{"text": prompt})
	body := map[string]any{"contents": []map[string]any{{"role": "user", "parts": parts}}}
	if strings.TrimSpace(system) != "" {
		body["systemInstruction"] = map[string]any{"parts": []map[string]string{{"text": system}}}
	}
	if wantJSON {
		body["generationConfig"] = map[string]any{"responseMimeType": "application/json"}
	}
	var out struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Usage struct {
			Prompt   int64 `json:"promptTokenCount"`
			Output   int64 `json:"candidatesTokenCount"`
			Thoughts int64 `json:"thoughtsTokenCount"`
			Cached   int64 `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	url := geminiBaseURL + "/v1beta/models/" + model + ":generateContent"
	if err := apiDo(ctx, "POST", url, geminiHeader(key), body, &out); err != nil {
		return "", agent.TurnInfo{}, errors.New(geminiErrText(err, "The Gemini API refused the request"))
	}
	ti := agent.TurnInfo{OK: true, DurationMS: time.Since(start).Milliseconds(),
		InputTokens: out.Usage.Prompt - out.Usage.Cached, CachedTokens: out.Usage.Cached, OutputTokens: out.Usage.Output + out.Usage.Thoughts}
	if out.PromptFeedback.BlockReason != "" {
		return "", ti, errors.New("the Gemini model declined this request")
	}
	if len(out.Candidates) == 0 {
		return "", ti, errors.New("the Gemini API returned no answer")
	}
	var text strings.Builder
	for _, p := range out.Candidates[0].Content.Parts {
		if !p.Thought {
			text.WriteString(p.Text)
		}
	}
	switch out.Candidates[0].FinishReason {
	case "SAFETY", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "RECITATION":
		if strings.TrimSpace(text.String()) == "" {
			return "", ti, errors.New("the Gemini model declined this request")
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", ti, errors.New("the Gemini API returned no text")
	}
	return text.String(), ti, nil
}
