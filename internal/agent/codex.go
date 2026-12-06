package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// CodexModes are the approval/sandbox pairs offered for Codex.
var CodexModes = []Mode{
	{ID: "untrusted", Name: "Ask first", Description: "Asks before running anything that is not a plain read."},
	{ID: "on-request", Name: "Sandboxed", Description: "Works inside the folder freely; asks before leaving the sandbox."},
	{ID: "read-only", Name: "Read only", Description: "Can look but not change anything; asks before writing."},
	{ID: "full-access", Name: "Full access", Description: "No sandbox, never asks. Runs anything as the server user."},
}

// codexSandboxPolicy is the per-turn form of the sandbox for a mode.
func codexSandboxPolicy(mode string) map[string]any {
	_, sb := codexPolicy(mode)
	switch sb {
	case "danger-full-access":
		return map[string]any{"type": "dangerFullAccess"}
	case "read-only":
		return map[string]any{"type": "readOnly"}
	}
	return map[string]any{"type": "workspaceWrite"}
}

func codexPolicy(mode string) (approval, sandbox string) {
	switch mode {
	case "untrusted":
		return "untrusted", "workspace-write"
	case "read-only":
		return "on-request", "read-only"
	case "full-access":
		return "never", "danger-full-access"
	default:
		return "on-request", "workspace-write"
	}
}

// rpc is a JSON-RPC client over a codex app-server process.
type rpc struct {
	l     *link
	next  atomic.Int64
	mu    sync.Mutex
	calls map[int64]chan rpcReply
	done  chan struct{}
	err   error // how the process ended, once done is closed
	errb  *tail
	// onNotify / onRequest are called in order from a dispatcher goroutine
	// (not the reader), so handlers may make calls of their own.
	onNotify  func(method string, params json.RawMessage)
	onRequest func(id json.RawMessage, method string, params json.RawMessage)

	qmu   sync.Mutex
	qcond *sync.Cond
	queue []rpcIn
	qdone bool
	// v2: every message says "jsonrpc":"2.0" (ACP agents insist; Codex
	// does without).
	v2 bool
}

// rpcError is an error answer, with its JSON-RPC code and data.
type rpcError struct {
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *rpcError) Error() string { return e.Message }

type rpcIn struct {
	id     json.RawMessage
	method string
	params json.RawMessage
	fn     func() // a step of the client's own, in order with what came in
}

func (c *rpc) dispatch() {
	for {
		c.qmu.Lock()
		for len(c.queue) == 0 && !c.qdone {
			c.qcond.Wait()
		}
		if len(c.queue) == 0 && c.qdone {
			c.qmu.Unlock()
			return
		}
		m := c.queue[0]
		c.queue = c.queue[1:]
		c.qmu.Unlock()
		if m.fn != nil {
			m.fn()
			continue
		}
		if len(m.id) > 0 {
			if c.onRequest != nil {
				c.onRequest(m.id, m.method, m.params)
			} else {
				_ = c.replyError(m.id, "not supported")
			}
		} else if c.onNotify != nil {
			c.onNotify(m.method, m.params)
		}
	}
}

func (c *rpc) enqueue(m rpcIn) {
	c.qmu.Lock()
	c.queue = append(c.queue, m)
	c.qmu.Unlock()
	c.qcond.Signal()
}

type rpcReply struct {
	Result json.RawMessage
	Err    error
}

func startRPC(bin, cwd string, env []string, remote ...*Remote) (*rpc, error) {
	var r *Remote
	if len(remote) > 0 {
		r = remote[0]
	}
	return openRPC(context.Background(), Options{Cwd: cwd, Env: env, Remote: r}, bin, nil)
}

// openRPC starts `codex app-server` where o says, held when o.Hold is set.
func openRPC(ctx context.Context, o Options, bin string, sink Sink) (*rpc, error) {
	if bin == "" {
		bin = "codex"
	}
	return openRPCWith(ctx, o, bin, []string{"app-server"}, codexMarks, sink)
}

// openRPCWith starts bin with args as a JSON-RPC peer over stdio.
func openRPCWith(ctx context.Context, o Options, bin string, args []string, m marks, sink Sink) (*rpc, error) {
	c := &rpc{calls: map[int64]chan rpcReply{}, done: make(chan struct{}), errb: &tail{n: 8 << 10}}
	c.qcond = sync.NewCond(&c.qmu)
	l, err := openLink(ctx, o, m, bin, args, c.errb, sink)
	if err != nil {
		return nil, err
	}
	c.l = l
	if l.h != nil {
		// answers to an earlier connection's calls may still come: number past them
		c.next.Store(time.Now().UnixMilli() << 10)
	}
	go c.read()
	go c.dispatch()
	return c, nil
}

func (c *rpc) send(v map[string]any) error {
	if c.v2 {
		v["jsonrpc"] = "2.0"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.l.Write(append(b, '\n'))
}

func (c *rpc) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.next.Add(1)
	ch := make(chan rpcReply, 1)
	c.mu.Lock()
	c.calls[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, id)
		c.mu.Unlock()
	}()
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		return r.Result, r.Err
	case <-c.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *rpc) reply(id json.RawMessage, result any) error {
	return c.send(map[string]any{"id": id, "result": result})
}

func (c *rpc) replyError(id json.RawMessage, msg string) error {
	return c.send(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": msg}})
}

func (c *rpc) read() {
	c.err = c.l.Lines(func(line []byte) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &m) != nil {
			return
		}
		switch {
		case m.Method != "":
			c.enqueue(rpcIn{id: m.ID, method: m.Method, params: m.Params})
		case len(m.ID) > 0:
			var id int64
			_ = json.Unmarshal(m.ID, &id)
			c.mu.Lock()
			ch := c.calls[id]
			c.mu.Unlock()
			if ch != nil {
				rep := rpcReply{Result: m.Result}
				if m.Error != nil {
					rep.Err = &rpcError{Code: m.Error.Code, Message: m.Error.Message, Data: m.Error.Data}
				}
				ch <- rep
			}
		}
	})
	close(c.done)
	c.qmu.Lock()
	c.qdone = true
	c.qmu.Unlock()
	c.qcond.Broadcast()
}

// close ends the app-server (a held one stays when Pocket AI is stopping)
// and returns once it is gone, or after the kill escalation.
func (c *rpc) close() {
	c.l.Close(c.done)
	select {
	case <-c.done:
	case <-time.After(25 * time.Second):
	}
}

func (c *rpc) initialize(ctx context.Context, version string) error {
	return c.initializeWithCapabilities(ctx, version, nil)
}

func (c *rpc) initializeWithCapabilities(ctx context.Context, version string, capabilities map[string]any) error {
	params := map[string]any{"clientInfo": map[string]any{"name": "pocket-ai", "title": "Pocket AI", "version": version}}
	if capabilities != nil {
		params["capabilities"] = capabilities
	}
	_, err := c.call(ctx, "initialize", params)
	if err != nil {
		return err
	}
	return c.send(map[string]any{"method": "initialized"})
}

// ---------- session ----------

type codexSession struct {
	opts     Options
	sink     Sink
	c        *rpc
	threadID string
	ctx      context.Context

	mu         sync.Mutex
	turnID     string
	running    bool
	turnFrom   time.Time
	pending    map[string]codexPending
	tokensBase struct{ in, out, cached int64 }
	tokensNow  struct{ in, out, cached int64 }
	// model / tier: what the app-server said it runs, for pricing; cost is
	// the running turn's price so far.
	model, tier string
	cost        float64
	closed      bool
	exited      chan struct{}
	mcpErrs     map[string]string // MCP server → why it failed to start
}

type codexPending struct {
	rpcID     json.RawMessage
	method    string
	params    json.RawMessage
	questions []Question
}

// Version is reported to the CLIs as the client version.
var Version = "dev"

// StartCodex starts `codex app-server` and opens (or resumes, or forks) a thread.
func StartCodex(ctx context.Context, o Options, sink Sink) (Session, error) {
	c, err := openRPC(ctx, o, o.Bin, sink)
	if err != nil {
		return nil, err
	}
	s := &codexSession{opts: o, sink: sink, c: c, ctx: ctx, pending: map[string]codexPending{}, exited: make(chan struct{})}
	if o.Model != "default" {
		s.model = o.Model // until the app-server names it
	}
	c.onNotify = s.notify
	c.onRequest = s.request
	if c.l.h != nil && !c.l.Header.Started {
		// a held app-server that was running already: its thread is loaded,
		// and the replay of the running turn (if any) tells its id
		s.threadID = o.ResumeID
		if c.l.Header.Busy {
			s.running, s.turnFrom = true, time.Now()
			sink.TurnStarted()
		}
		s.watch(ctx)
		return s, nil
	}
	ictx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := c.initialize(ictx, Version); err != nil {
		c.close()
		return nil, fmt.Errorf("codex: %w%s", err, stderrHint(c.errb))
	}
	approval, sandbox := codexPolicy(o.Mode)
	params := map[string]any{"cwd": o.Cwd, "approvalPolicy": approval, "sandbox": sandbox}
	if o.Model != "" && o.Model != "default" {
		params["model"] = o.Model
	}
	if strings.TrimSpace(o.SystemPrompt) != "" {
		params["developerInstructions"] = o.SystemPrompt
	}
	if o.MCPConfig != "" {
		config, err := codexPocketConfig(o.MCPConfig)
		if err != nil {
			c.close()
			return nil, err
		}
		if o.Restricted {
			// Pocket Ask: the Pocket tools and nothing else
			for k, v := range codexAskConfig(o.Env) {
				config[k] = v
			}
		}
		params["config"] = config
	}
	if o.Speed != "" {
		params["serviceTier"] = o.Speed
	}
	if o.Ephemeral && o.ResumeID == "" {
		// one answer for an app (CompleteInput): nothing saved, no web
		// search, connectors or the login's own MCP servers
		params["ephemeral"] = true
		params["config"] = codexTextOnlyConfig(o.Env)
	}
	method := "thread/start"
	if o.ResumeID != "" {
		params["threadId"] = o.ResumeID
		params["excludeTurns"] = true
		method = "thread/resume"
		if o.Fork {
			method = "thread/fork"
		}
	}
	res, err := c.call(ictx, method, params)
	if err != nil {
		c.close()
		return nil, fmt.Errorf("codex %s: %w%s", method, err, stderrHint(c.errb))
	}
	var r struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model       string `json:"model"`
		ServiceTier string `json:"serviceTier"`
	}
	_ = json.Unmarshal(res, &r)
	if r.Model != "" {
		s.model = r.Model
	}
	s.tier = r.ServiceTier
	if o.Fork && (r.Thread.ID == "" || r.Thread.ID == o.ResumeID) {
		c.close()
		return nil, fmt.Errorf("codex: the agent did not create a separate session")
	}
	s.threadID = r.Thread.ID
	if s.threadID == "" {
		s.threadID = o.ResumeID
	}
	sink.SessionID(s.threadID)
	s.watch(ctx)
	return s, nil
}

// watch reports the app-server's end to the sink.
func (s *codexSession) watch(ctx context.Context) {
	c, o, sink := s.c, s.opts, s.sink
	go func() {
		lost := ""
		select {
		case <-c.done:
			lost = lostLink(o.Remote, c.err, c.errb.String())
		case <-ctx.Done():
			c.close()
		}
		if errors.Is(c.err, errDetached) {
			close(s.exited)
			return // it runs on, for the next Pocket AI to attach to
		}
		s.mu.Lock()
		running := s.running
		turnID, turnFrom := s.turnID, s.turnFrom
		s.running = false
		s.closed = true
		s.mu.Unlock()
		if running {
			why := "Codex exited" + stderrHint(c.errb)
			if lost != "" {
				why = lost
			}
			sink.TurnDone(TurnInfo{ID: turnID, OK: false, DurationMS: time.Since(turnFrom).Milliseconds(), Error: why})
		}
		close(s.exited)
		if lost != "" {
			sink.Exited(errors.New(lost))
		} else {
			sink.Exited(nil)
		}
	}()
}

func stderrHint(t *tail) string {
	if s := t.String(); s != "" {
		return ": " + oneLine(lastLines(s, 3), 300)
	}
	return ""
}

func (s *codexSession) Done() <-chan struct{} { return s.exited }

func (s *codexSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	go s.c.close()
	return nil
}

func (s *codexSession) Send(in Input) error {
	if handled, err := s.command(in); handled {
		return err
	}
	input := []map[string]any{}
	text := in.Text
	if strings.TrimSpace(text) == "" && len(in.Images) > 0 {
		text = "(see the attached image)"
	}
	input = append(input, map[string]any{"type": "text", "text": text})
	for _, im := range in.Images {
		if s.opts.Remote == nil {
			input = append(input, map[string]any{"type": "localImage", "path": im.Path})
			continue
		}
		// the file is here, the agent is not: send the picture itself
		data, err := os.ReadFile(im.Path)
		if err != nil {
			return fmt.Errorf("read image: %w", err)
		}
		input = append(input, map[string]any{"type": "image", "url": "data:" + im.Mime + ";base64," + base64.StdEncoding.EncodeToString(data)})
	}
	params := map[string]any{"threadId": s.threadID, "input": input}
	s.mu.Lock()
	mode := s.opts.Mode
	s.mu.Unlock()
	approval, _ := codexPolicy(mode)
	params["approvalPolicy"] = approval
	params["sandboxPolicy"] = codexSandboxPolicy(mode)
	if s.opts.Effort != "" {
		params["effort"] = s.opts.Effort
	}
	if s.opts.Speed != "" {
		params["serviceTier"] = s.opts.Speed
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		// Steer the running turn with the extra message.
		err := s.steer(input)
		if err == nil || !strings.Contains(err.Error(), "no active turn") {
			return err
		}
		// Codex has no turn running (its end was missed): the message
		// starts the next one instead of waiting for an end that never comes.
		s.mu.Lock()
		s.running, s.turnID = false, ""
	}
	s.running = true
	s.turnFrom = time.Now()
	s.tokensBase = s.tokensNow
	s.cost = 0
	s.mu.Unlock()
	s.sink.TurnStarted()
	res, err := s.c.call(s.ctx, "turn/start", params)
	if err != nil {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		s.sink.TurnDone(TurnInfo{OK: false, Error: err.Error()})
		return err
	}
	var r struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(res, &r)
	s.mu.Lock()
	if s.turnID == "" || r.Turn.ID != "" {
		s.turnID = r.Turn.ID
	}
	s.mu.Unlock()
	return nil
}

// codexFoundTurn is the running turn's id in Codex's answer to a steer that
// named another one ("expected active turn id `a` but found `b`").
var codexFoundTurn = regexp.MustCompile("but found `([^`]+)`")

// steer hands the message to the running turn. A turn id Pocket AI has not
// heard of yet (a held app-server taken back mid-turn) is learned from Codex's
// refusal and the steer tried once more with it.
func (s *codexSession) steer(input []map[string]any) error {
	s.mu.Lock()
	tid := s.turnID
	s.mu.Unlock()
	_, err := s.c.call(s.ctx, "turn/steer", map[string]any{"threadId": s.threadID, "input": input, "expectedTurnId": tid})
	if err == nil {
		return nil
	}
	m := codexFoundTurn.FindStringSubmatch(err.Error())
	if m == nil || m[1] == tid {
		return err
	}
	s.mu.Lock()
	s.turnID = m[1]
	s.mu.Unlock()
	_, err = s.c.call(s.ctx, "turn/steer", map[string]any{"threadId": s.threadID, "input": input, "expectedTurnId": m[1]})
	return err
}

// otherThread: a notification about another thread on this app-server — a
// sub-agent Codex spawned. Its turns are not this conversation's: taking its
// turn/completed for ours ended our turn early (or left it "running" after
// Codex was done, so Send now hit "no active turn to steer").
func (s *codexSession) otherThread(params json.RawMessage) bool {
	var p struct {
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(params, &p) != nil || p.ThreadID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadID != "" && p.ThreadID != s.threadID
}

// SetMode takes effect with the next turn (the policy is sent on turn/start).
func (s *codexSession) SetMode(mode string) error {
	if s.opts.Restricted {
		return errors.New("Pocket Ask permissions cannot be changed")
	}
	s.mu.Lock()
	s.opts.Mode = mode
	s.mu.Unlock()
	return nil
}

func (s *codexSession) Interrupt() error {
	s.mu.Lock()
	tid := s.turnID
	s.mu.Unlock()
	if tid == "" {
		return nil
	}
	_, err := s.c.call(s.ctx, "turn/interrupt", map[string]any{"threadId": s.threadID, "turnId": tid})
	return err
}

func (s *codexSession) Respond(id string, r Response) error {
	s.mu.Lock()
	p, ok := s.pending[id]
	if ok {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	if !ok {
		return errors.New("that request is no longer waiting")
	}
	switch p.method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		d := "accept"
		switch r.Decision {
		case "allow_session":
			d = "acceptForSession"
		case "deny", "defer":
			d = "decline"
		}
		return s.c.reply(p.rpcID, map[string]any{"decision": d})
	case "execCommandApproval", "applyPatchApproval":
		d := "approved"
		switch r.Decision {
		case "allow_session":
			d = "approved_for_session"
		case "deny", "defer":
			d = "denied"
		}
		return s.c.reply(p.rpcID, map[string]any{"decision": d})
	case "item/tool/requestUserInput":
		answers := map[string]any{}
		for _, q := range p.questions {
			a := r.Answers[q.ID]
			if r.Decision == "defer" {
				a = []string{r.Message} // its person is away: the answer says so
			}
			if a == nil {
				a = []string{}
			}
			answers[q.ID] = map[string]any{"answers": a}
		}
		return s.c.reply(p.rpcID, map[string]any{"answers": answers})
	case "item/permissions/requestApproval":
		if r.Decision == "deny" || r.Decision == "defer" {
			return s.c.reply(p.rpcID, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
		}
		scope := "turn"
		if r.Decision == "allow_session" {
			scope = "session"
		}
		var params struct {
			Permissions json.RawMessage `json:"permissions"`
		}
		_ = json.Unmarshal(p.params, &params)
		return s.c.reply(p.rpcID, map[string]any{"permissions": params.Permissions, "scope": scope})
	}
	return s.c.replyError(p.rpcID, "unsupported")
}

// refuse answers a waiting approval with no.
func (s *codexSession) refuse(p codexPending) error {
	switch p.method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		return s.c.reply(p.rpcID, map[string]any{"decision": "decline"})
	case "execCommandApproval", "applyPatchApproval":
		return s.c.reply(p.rpcID, map[string]any{"decision": "denied"})
	case "item/permissions/requestApproval":
		return s.c.reply(p.rpcID, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
	}
	return s.c.replyError(p.rpcID, "Pocket Ask only permits Pocket tools")
}

// request handles server→client requests: approvals and questions.
func (s *codexSession) request(id json.RawMessage, method string, params json.RawMessage) {
	key := "rq-" + strings.Trim(string(id), `"`)
	var p map[string]any
	_ = json.Unmarshal(params, &p)
	sv := func(k string) string {
		v, _ := p[k].(string)
		return v
	}
	r := Request{ID: key, Type: "permission", Status: "pending", CanAllowSession: true, Input: params}
	pend := codexPending{rpcID: id, method: method, params: params}
	if s.opts.Restricted && method != "item/tool/requestUserInput" && method != "mcpServer/elicitation/request" {
		// Pocket Ask: no command, edit or wider sandbox, and no question to
		// the person about one
		pend.questions = nil
		_ = s.refuse(pend)
		return
	}
	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		r.ToolName = "Shell"
		cmd := sv("command")
		if acts, ok := p["commandActions"].([]any); ok && len(acts) > 0 {
			if a, ok := acts[0].(map[string]any); ok {
				if c, _ := a["command"].(string); c != "" {
					cmd = c
				}
			}
		}
		if cmd == "" {
			if arr, ok := p["command"].([]any); ok {
				parts := []string{}
				for _, x := range arr {
					parts = append(parts, fmt.Sprint(x))
				}
				cmd = strings.Join(parts, " ")
			}
		}
		r.Title = "Run " + oneLine(cmd, 160)
		if reason := sv("reason"); reason != "" {
			r.Title += " — " + oneLine(reason, 120)
		}
		r.Input = rawJSON(map[string]any{"command": cmd, "cwd": sv("cwd"), "reason": sv("reason")})
	case "item/fileChange/requestApproval", "applyPatchApproval":
		r.ToolName = "Edit files"
		r.Title = "Change files"
		if reason := sv("reason"); reason != "" {
			r.Title += " — " + oneLine(reason, 120)
		}
		if root := sv("grantRoot"); root != "" {
			r.Title = "Allow writing in " + root
		}
	case "item/tool/requestUserInput":
		r.Type = "question"
		r.Title = "Codex has a question"
		r.CanAllowSession = false
		var in struct {
			Questions []struct {
				ID       string `json:"id"`
				Header   string `json:"header"`
				Question string `json:"question"`
				IsOther  bool   `json:"isOther"`
				Options  []struct {
					Label       string `json:"label"`
					Description string `json:"description"`
				} `json:"options"`
			} `json:"questions"`
		}
		_ = json.Unmarshal(params, &in)
		for _, q := range in.Questions {
			qq := Question{ID: q.ID, Header: q.Header, Question: q.Question, Other: q.IsOther || len(q.Options) == 0}
			for _, o := range q.Options {
				qq.Options = append(qq.Options, Option{Label: o.Label, Description: o.Description})
			}
			r.Questions = append(r.Questions, qq)
		}
		pend.questions = r.Questions
	case "item/permissions/requestApproval":
		r.ToolName = "Permissions"
		r.Title = "Codex wants more permissions"
		if reason := sv("reason"); reason != "" {
			r.Title += " — " + oneLine(reason, 160)
		}
	case "mcpServer/elicitation/request":
		_ = s.c.reply(id, map[string]any{"action": "decline"})
		return
	default:
		_ = s.c.replyError(id, "Pocket AI does not handle "+method)
		return
	}
	s.mu.Lock()
	s.pending[key] = pend
	s.mu.Unlock()
	s.sink.Request(r)
}

func (s *codexSession) notify(method string, params json.RawMessage) {
	switch method {
	case "turn/started", "turn/completed", "turn/plan/updated", "thread/tokenUsage/updated", "thread/compacted":
		if s.otherThread(params) {
			return
		}
	}
	switch method {
	case "item/started", "item/completed":
		var p struct {
			Item json.RawMessage `json:"item"`
		}
		if json.Unmarshal(params, &p) == nil {
			// the user's own message is already on the timeline
			if it, ok := CodexItem(p.Item); ok && it.Kind != "user" {
				s.sink.Item(it)
			}
		}
	case "item/agentMessage/delta", "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &p) == nil && p.Delta != "" {
			s.sink.Delta(p.ItemID, "text", p.Delta)
		}
	case "item/commandExecution/outputDelta":
		var p struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &p) == nil && p.Delta != "" {
			s.sink.Delta(p.ItemID, "output", p.Delta)
		}
	case "turn/plan/updated":
		var p struct {
			TurnID string `json:"turnId"`
			Plan   []struct {
				Step   string `json:"step"`
				Status string `json:"status"`
			} `json:"plan"`
		}
		if json.Unmarshal(params, &p) == nil && len(p.Plan) > 0 {
			todos := []Todo{}
			for _, st := range p.Plan {
				status := st.Status
				switch status {
				case "inProgress":
					status = "in_progress"
				case "completed", "pending":
				default:
					status = "pending"
				}
				todos = append(todos, Todo{Text: st.Step, Status: status})
			}
			s.sink.Item(Item{Key: "plan-" + p.TurnID, Kind: "todos", Todos: todos})
		}
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct {
				Total struct {
					InputTokens       int64 `json:"inputTokens"`
					CachedInputTokens int64 `json:"cachedInputTokens"`
					OutputTokens      int64 `json:"outputTokens"`
				} `json:"total"`
				Last struct {
					InputTokens           int64 `json:"inputTokens"`
					CachedInputTokens     int64 `json:"cachedInputTokens"`
					CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
					OutputTokens          int64 `json:"outputTokens"`
				} `json:"last"`
				ModelContextWindow int64 `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(params, &p) == nil {
			s.mu.Lock()
			// One update per model response, priced on its own (the long-context
			// rate is per request); a repeat of the last one leaves the total as is.
			tot, l := p.TokenUsage.Total, p.TokenUsage.Last
			if s.running && tot.InputTokens+tot.OutputTokens > s.tokensNow.in+s.tokensNow.out {
				tier := s.opts.Speed
				if tier == "" {
					tier = s.tier
				}
				s.cost += codexCost(s.model, tier, codexUsage{Input: l.InputTokens, Cached: l.CachedInputTokens, Write: l.CacheWriteInputTokens, Output: l.OutputTokens})
			}
			s.tokensNow.in = p.TokenUsage.Total.InputTokens
			s.tokensNow.out = p.TokenUsage.Total.OutputTokens
			s.tokensNow.cached = p.TokenUsage.Total.CachedInputTokens
			s.mu.Unlock()
			s.sink.Context(Context{Tokens: p.TokenUsage.Last.InputTokens + p.TokenUsage.Last.OutputTokens, Window: p.TokenUsage.ModelContextWindow})
		}
	case "account/rateLimits/updated":
		var p struct {
			RateLimits struct {
				LimitID   string       `json:"limitId"`
				Primary   *codexWindow `json:"primary"`
				Secondary *codexWindow `json:"secondary"`
			} `json:"rateLimits"`
		}
		if json.Unmarshal(params, &p) == nil {
			var out []Window
			for _, w := range []*codexWindow{p.RateLimits.Primary, p.RateLimits.Secondary} {
				if w != nil {
					out = append(out, Window{ID: codexWindowID(p.RateLimits.LimitID, w.WindowDurationMins), Name: windowName(w.WindowDurationMins), Used: float64(w.UsedPercent) / 100, ResetsAt: unixISO(w.ResetsAt)})
				}
			}
			if len(out) > 0 {
				s.sink.Limits("codex", out)
			}
		}
	case "turn/started":
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) == nil && p.Turn.ID != "" {
			s.mu.Lock()
			s.turnID = p.Turn.ID
			s.mu.Unlock()
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				ID         string `json:"id"`
				Status     string `json:"status"`
				DurationMS int64  `json:"durationMs"`
				Error      *struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		s.mu.Lock()
		if p.Turn.ID != "" && s.turnID != "" && p.Turn.ID != s.turnID {
			s.mu.Unlock()
			return
		}
		s.running = false
		dur := p.Turn.DurationMS
		if dur == 0 {
			dur = time.Since(s.turnFrom).Milliseconds()
		}
		t := TurnInfo{ID: p.Turn.ID, OK: p.Turn.Status == "completed", DurationMS: dur, CostUSD: s.cost,
			InputTokens: s.tokensNow.in - s.tokensBase.in, OutputTokens: s.tokensNow.out - s.tokensBase.out,
			CachedTokens: s.tokensNow.cached - s.tokensBase.cached}
		s.turnID = ""
		for k := range s.pending {
			delete(s.pending, k)
		}
		s.mu.Unlock()
		if !t.OK {
			switch {
			case p.Turn.Error != nil && p.Turn.Error.Message != "":
				t.Error = p.Turn.Error.Message
			case p.Turn.Status == "interrupted":
				t.Interrupted = true
			default:
				t.Error = p.Turn.Status
			}
		}
		s.sink.TurnDone(t)
	case "error":
		var p struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			WillRetry bool `json:"willRetry"`
		}
		if json.Unmarshal(params, &p) == nil && p.Error.Message != "" {
			level := "error"
			if p.WillRetry {
				level = "warn"
			}
			s.sink.Item(Item{Key: fmt.Sprintf("err-%d", time.Now().UnixNano()), Kind: "notice", Level: level, Text: p.Error.Message})
		}
	case "mcpServer/startupStatus/updated":
		var p struct {
			Name   string  `json:"name"`
			Status string  `json:"status"`
			Error  *string `json:"error"`
		}
		if json.Unmarshal(params, &p) == nil && p.Name != "" {
			s.mu.Lock()
			if s.mcpErrs == nil {
				s.mcpErrs = map[string]string{}
			}
			if p.Error != nil && *p.Error != "" {
				s.mcpErrs[p.Name] = *p.Error
			} else {
				delete(s.mcpErrs, p.Name)
			}
			s.mu.Unlock()
		}
	case "thread/compacted":
		s.sink.Item(Item{Key: fmt.Sprintf("cmp-%d", time.Now().UnixNano()), Kind: "notice", Level: "info", Text: "Context compacted — older messages were summarised."})
	}
}

type codexWindow struct {
	UsedPercent        int   `json:"usedPercent"`
	ResetsAt           int64 `json:"resetsAt"`
	WindowDurationMins int64 `json:"windowDurationMins"`
}

func windowName(mins int64) string {
	switch {
	case mins <= 0:
		return "limit"
	case mins%(60*24*7) == 0:
		return fmt.Sprintf("%d days", mins/(60*24))
	case mins%(60*24) == 0:
		return fmt.Sprintf("%d days", mins/(60*24))
	case mins%60 == 0:
		return fmt.Sprintf("%d hours", mins/60)
	}
	return fmt.Sprintf("%d minutes", mins)
}

// CodexItem maps a Codex ThreadItem to a timeline item. User messages map
// too (for imported history); the live runtime writes its own.
func CodexItem(raw json.RawMessage) (Item, bool) {
	var it struct {
		Type           string          `json:"type"`
		ID             string          `json:"id"`
		Text           string          `json:"text"`
		Review         string          `json:"review"`
		Summary        []string        `json:"summary"`
		Content        json.RawMessage `json:"content"`
		Command        string          `json:"command"`
		CommandActions []struct {
			Command string `json:"command"`
			Type    string `json:"type"`
			Path    string `json:"path"`
			Query   string `json:"query"`
		} `json:"commandActions"`
		AggregatedOutput *string `json:"aggregatedOutput"`
		ExitCode         *int    `json:"exitCode"`
		Status           string  `json:"status"`
		Changes          []struct {
			Path string          `json:"path"`
			Kind json.RawMessage `json:"kind"`
			Diff string          `json:"diff"`
		} `json:"changes"`
		Server    string          `json:"server"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		Result    json.RawMessage `json:"result"`
		Error     json.RawMessage `json:"error"`
		Query     string          `json:"query"`
		Path      string          `json:"path"`
		Prompt    string          `json:"prompt"`
	}
	if json.Unmarshal(raw, &it) != nil || it.ID == "" {
		return Item{}, false
	}
	status := func() string {
		switch it.Status {
		case "inProgress", "":
			return "running"
		case "completed":
			if it.ExitCode != nil && *it.ExitCode != 0 {
				return "error"
			}
			return "done"
		case "declined":
			return "denied"
		default:
			return "error"
		}
	}
	switch it.Type {
	case "userMessage":
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(it.Content, &parts)
		var b []string
		for _, p := range parts {
			if p.Type == "text" {
				b = append(b, p.Text)
			}
		}
		return Item{Key: it.ID, Kind: "user", Text: strings.Join(b, "\n")}, true
	case "agentMessage":
		return Item{Key: it.ID, Kind: "assistant", Text: it.Text}, true
	case "reasoning":
		text := strings.Join(it.Summary, "\n\n")
		return Item{Key: it.ID, Kind: "thinking", Text: text}, true
	case "plan":
		return Item{Key: it.ID, Kind: "assistant", Text: it.Text}, true
	case "commandExecution":
		cmd := it.Command
		if len(it.CommandActions) == 1 && it.CommandActions[0].Command != "" {
			cmd = it.CommandActions[0].Command
		}
		t := &Tool{Name: "Shell", Kind: "bash", Title: oneLine(cmd, 160), Status: status(), ExitCode: it.ExitCode,
			Input: rawJSON(map[string]any{"command": cmd})}
		if len(it.CommandActions) == 1 {
			switch a := it.CommandActions[0]; a.Type {
			case "read":
				t.Kind, t.Title = "read", "Read "+firstNonEmpty(a.Path, cmd)
			case "search":
				t.Kind, t.Title = "search", "Search "+firstNonEmpty(a.Query, cmd)
			case "listFiles":
				t.Kind, t.Title = "search", "List "+firstNonEmpty(a.Path, cmd)
			}
		}
		if it.AggregatedOutput != nil {
			t.Output = clip(*it.AggregatedOutput, 60000)
		}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "fileChange":
		var b strings.Builder
		names := []string{}
		for _, c := range it.Changes {
			names = append(names, filepath.Base(c.Path))
			d := c.Diff
			if !strings.HasPrefix(d, "---") {
				d = "--- " + c.Path + "\n+++ " + c.Path + "\n" + d
			}
			b.WriteString(d)
			if !strings.HasSuffix(d, "\n") {
				b.WriteString("\n")
			}
		}
		t := &Tool{Name: "Edit", Kind: "edit", Title: "Edit " + strings.Join(names, ", "), Status: status(), Diff: clip(b.String(), 60000)}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "mcpToolCall":
		t := &Tool{Name: it.Server + "." + it.Tool, Kind: "mcp", Title: it.Server + " · " + it.Tool, Status: status(), Input: it.Arguments}
		if len(it.Result) > 0 && string(it.Result) != "null" {
			t.Output = clip(mcpText(it.Result), 60000)
		}
		if len(it.Error) > 0 && string(it.Error) != "null" {
			t.Output = clip(string(it.Error), 60000)
			t.Status = "error"
		}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "webSearch":
		t := &Tool{Name: "WebSearch", Kind: "search", Title: "Web search: " + oneLine(it.Query, 120), Status: "done"}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "imageView":
		t := &Tool{Name: "ViewImage", Kind: "read", Title: "View " + filepath.Base(it.Path), Status: "done"}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "collabAgentToolCall":
		t := &Tool{Name: "Agent", Kind: "task", Title: "Agent: " + oneLine(it.Prompt, 120), Status: status()}
		return Item{Key: it.ID, Kind: "tool", Tool: t}, true
	case "contextCompaction":
		return Item{Key: it.ID, Kind: "notice", Level: "info", Text: "Context compacted — older messages were summarised."}, true
	case "enteredReviewMode":
		return Item{Key: it.ID, Kind: "notice", Level: "info", Text: "Reviewing: " + oneLine(firstNonEmpty(it.Review, "the current changes"), 200)}, true
	case "exitedReviewMode":
		if strings.TrimSpace(it.Review) == "" {
			return Item{}, false
		}
		return Item{Key: it.ID, Kind: "assistant", Text: it.Review}, true
	}
	return Item{}, false
}

func mcpText(raw json.RawMessage) string {
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &r) == nil && len(r.Content) > 0 {
		var b []string
		for _, c := range r.Content {
			if c.Type == "text" {
				b = append(b, c.Text)
			}
		}
		return strings.Join(b, "\n")
	}
	return string(raw)
}

// Translate the private, per-session MCP proxy config without writing global
// Codex configuration or handing the Core credential to the agent process.
// The config is a file here, or the JSON itself (a conversation on another
// machine).
// codexTextOnlyConfig turns off what could reach past the prompt: web
// search, apps (connectors) and every MCP server in the login's config.toml.
func codexTextOnlyConfig(env []string) map[string]any {
	home := ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "CODEX_HOME="); ok {
			home = v
		}
	}
	if home == "" {
		home = os.Getenv("CODEX_HOME")
	}
	if home == "" {
		home = filepath.Join(userHome(), ".codex")
	}
	config := map[string]any{"web_search": "disabled", "features.apps": false}
	if raw, err := os.ReadFile(filepath.Join(home, "config.toml")); err == nil {
		for _, m := range codexMCPSection.FindAllStringSubmatch(string(raw), -1) {
			name := strings.Trim(m[1], `"'`)
			config["mcp_servers."+name+".enabled"] = false
		}
	}
	return config
}

// codexAskConfig locks a Pocket Ask session down to its Pocket tools: no
// shell, web search, browser, image generation, connectors, plugins or the
// login's own MCP servers (the sandbox is read-only on top of that).
func codexAskConfig(env []string) map[string]any {
	config := codexTextOnlyConfig(env)
	for _, f := range []string{"shell_tool", "unified_exec", "browser_use", "browser_use_external", "in_app_browser", "image_generation", "plugins", "apps", "memories", "tool_suggest",
		"code_mode_host", "multi_agent", "multi_agent_v2", "goals", "sleep_tool", "view_image"} {
		config["features."+f] = false
	}
	delete(config, "mcp_servers.pocket.enabled") // a login's own "pocket" server is replaced, not turned off
	return config
}

var codexMCPSection = regexp.MustCompile(`(?m)^\s*\[mcp_servers\.("[^"]+"|'[^']+'|[A-Za-z0-9_-]+)\]\s*$`)

func codexPocketConfig(path string) (map[string]any, error) {
	raw := []byte(path)
	if !strings.HasPrefix(strings.TrimSpace(path), "{") {
		var err error
		if raw, err = ReadConfined(path); err != nil {
			return nil, err
		}
	}
	var config struct {
		Servers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	pocket, ok := config.Servers["pocket"]
	if !ok || pocket.URL == "" {
		return nil, errors.New("missing Pocket tool connection")
	}
	return map[string]any{"mcp_servers.pocket": map[string]any{
		"url": pocket.URL, "http_headers": pocket.Headers, "enabled": true,
		"startup_timeout_sec": 15, "tool_timeout_sec": 660,
		"default_tools_approval_mode": "approve",
	}}, nil
}

func (s *codexSession) Park() bool            { return s.c.l.Park() }
func (s *codexSession) Wake() bool            { return s.c.l.Wake() }
func (s *codexSession) Parked() (int64, bool) { return s.c.l.Parked() }
func (s *codexSession) Reroute() bool         { return s.c.l.Reroute() }
