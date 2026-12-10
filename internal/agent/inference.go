package agent

import (
	"context"
	"errors"
	"strings"
)

type completion struct {
	text string
	turn TurnInfo
	err  error
}

// CompleteClaude runs one text-only turn. The caller supplies a private empty
// workspace; no tools, hooks, MCP servers, session resume or file attachments.
func CompleteClaude(ctx context.Context, o Options, prompt string) (string, TurnInfo, error) {
	return CompleteClaudeInput(ctx, o, Input{Text: prompt})
}

// CompleteClaudeInput is CompleteClaude with pictures next to the prompt.
func CompleteClaudeInput(ctx context.Context, o Options, in Input) (string, TurnInfo, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.Ephemeral = true
	o.Restricted, o.MCPConfig, o.ResumeID = true, `{"mcpServers":{}}`, ""
	k := &completionSink{done: make(chan completion, 1), texts: map[string]string{}}
	s, err := StartClaude(ctx, o, k)
	if err != nil {
		return "", TurnInfo{}, err
	}
	defer s.Close()
	if err := s.Send(in); err != nil {
		return "", TurnInfo{}, err
	}
	select {
	case <-ctx.Done():
		return "", TurnInfo{}, ctx.Err()
	case out := <-k.done:
		return out.text, out.turn, out.err
	}
}

// CompleteInput runs one text-only turn on any provider: Claude Code as
// CompleteClaudeInput; Codex in an ephemeral, read-only thread with web
// search, connectors and the login's MCP servers off; an ACP agent (Gemini
// CLI, OpenCode, Qwen) in its ask-first mode with no MCP servers. Antigravity
// is refused here: Google's Antigravity Terms of Service prohibit repurposing
// the Antigravity harness as an inference backend. Whatever asks for
// permission (a command, an edit, a fetch) ends the generation with an error
// instead of running. The caller supplies a private empty workspace.
func CompleteInput(ctx context.Context, provider string, o Options, in Input) (string, TurnInfo, error) {
	if provider == "antigravity" {
		return "", TurnInfo{}, errors.New("Antigravity cannot be used as a text-generation backend")
	}
	if provider == "claude" || provider == "" {
		return CompleteClaudeInput(ctx, o, in)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.Ephemeral, o.MCPConfig, o.ResumeID, o.Fork, o.Hold, o.Remote = true, "", "", false, nil, nil
	if o.SystemPrompt != "" {
		o.SystemPrompt += "\n"
	}
	o.SystemPrompt += "Answer from the request alone: do not run commands, read or change files, or browse."
	k := &completionSink{done: make(chan completion, 1), texts: map[string]string{}}
	var (
		s   Session
		err error
	)
	switch {
	case provider == "codex":
		o.Mode = "read-only"
		s, err = StartCodex(ctx, o, k)
	default:
		ag, ok := ACPAgentByID(provider)
		if !ok {
			return "", TurnInfo{}, errors.New("unknown provider " + provider)
		}
		o.Mode = ag.DefaultMode
		s, err = StartACP(ctx, ag, o, k)
	}
	if err != nil {
		return "", TurnInfo{}, err
	}
	defer s.Close()
	select { // a model the agent would not switch to fails before the turn
	case out := <-k.done:
		return out.text, out.turn, out.err
	default:
	}
	if err := s.Send(in); err != nil {
		return "", TurnInfo{}, err
	}
	select {
	case <-ctx.Done():
		return "", TurnInfo{}, ctx.Err()
	case out := <-k.done:
		return out.text, out.turn, out.err
	}
}

type completionSink struct {
	done  chan completion
	texts map[string]string
	order []string
}

func (s *completionSink) finish(v completion) {
	select {
	case s.done <- v:
	default:
	}
}
func (s *completionSink) Item(it Item) {
	if it.Kind == "notice" && it.Level == "warn" && strings.HasPrefix(it.Text, "Could not switch ") && strings.Contains(it.Text, " to model ") {
		// an ACP agent kept its own model: never answer with a different one
		s.finish(completion{err: errors.New(it.Text)})
		return
	}
	if it.Kind != "assistant" {
		return
	}
	if _, ok := s.texts[it.Key]; !ok {
		s.order = append(s.order, it.Key)
	}
	s.texts[it.Key] = it.Text
}
func (*completionSink) Delta(string, string, string) {}
func (*completionSink) SessionID(string)             {}
func (*completionSink) Context(Context)              {}
func (*completionSink) Limits(string, []Window)      {}
func (*completionSink) TurnStarted()                 {}
func (*completionSink) Subagents([]Subagent)         {}
func (*completionSink) Tasks([]Task)                 {}
func (s *completionSink) Request(Request) {
	s.finish(completion{err: errors.New("text generation requested an unavailable tool")})
}
func (s *completionSink) Exited(err error) {
	if err == nil {
		err = errors.New("agent exited before completing the answer")
	}
	s.finish(completion{err: err})
}
func (s *completionSink) TurnDone(t TurnInfo) {
	if !t.OK {
		s.finish(completion{turn: t, err: errors.New("Pocket AI generation failed: " + t.Error)})
		return
	}
	var parts []string
	for _, key := range s.order {
		parts = append(parts, s.texts[key])
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		s.finish(completion{turn: t, err: errors.New("Pocket AI returned no answer")})
		return
	}
	s.finish(completion{text: text, turn: t})
}
