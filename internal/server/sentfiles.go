package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// Files the agent sent the person (Claude Code's SendUserFile or Pocket's file tool). The CLI only
// hands over the path; Pocket AI copies the file as soon as it is sent (the
// agent may change or delete it later, a worktree may be cleaned up) and
// serves the copy: DATA_DIR/sent/<thread>/<item>-<n>.

// sentMax: bigger files are not copied (the card says so).
const sentMax = 100 << 20

func offersFileTool(t *store.Thread) bool {
	return agentToolsOn(t) && (t.Provider == "codex" || t.Provider == "antigravity")
}

var sendFileTool = askTool{
	Name:        "pocket_agent_send_file",
	Description: "Attach a finished file to this conversation for inline preview and download. Use once per file you deliver, up to 100 MiB. The saved copy is visible to everyone who can view the conversation.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"File inside the conversation folder, relative or absolute."},"caption":{"type":"string","description":"Optional short description."}},"required":["path"],"additionalProperties":false}`),
}

// Save before replying to the CLI. It can remove the original immediately.
// Only the running conversation supplies the user, machine and working folder.
func (s *Server) sendWorkspaceFile(ctx context.Context, t *store.Thread, sink *runSink, raw json.RawMessage) json.RawMessage {
	var in struct{ Path, Caption string }
	if json.Unmarshal(raw, &in) != nil || in.Path == "" || strings.ContainsRune(in.Path, 0) || !filepath.IsAbs(t.Cwd) {
		return toolFailure("Choose a file in the conversation folder")
	}
	if s.rt.turnSender(t) != t.UserID {
		return toolFailure("Only the conversation owner can send files from this folder")
	}
	path := filepath.Clean(in.Path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(t.Cwd, path)
	}
	rel, err := filepath.Rel(t.Cwd, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." || (t.HostID == 0 && !s.ownFolder(ctx, t.UserID, path)) {
		return toolFailure("Save the file inside the conversation folder before sending it")
	}
	key := "sent-" + uuid.NewString()
	f := agent.SentFile{Name: filepath.Base(path), Path: path}
	p := s.sentPath(t.ID, key, 0)
	size, err := s.copySent(ctx, t, p, path, true)
	if err != nil {
		return toolFailure("Could not attach " + f.Name + ": " + err.Error())
	}
	if !sink.beginEvent() {
		_ = os.Remove(p)
		return toolFailure("Could not keep the attachment")
	}
	defer sink.r.eventMu.Unlock()
	if s.rt.get(t.ID) != sink.r || ctx.Err() != nil {
		_ = os.Remove(p)
		return toolFailure("This session has ended")
	}
	f.Size = size
	f.Mime, _ = sentType(f)
	f.Image = strings.HasPrefix(f.Mime, "image/")
	tool := &agent.Tool{Kind: "file", Name: "SendUserFile", Title: f.Name, Files: []agent.SentFile{f}, Status: "done"}
	if caption := oneLine(in.Caption, 300); caption != "" {
		tool.Title = caption
		tool.Input, _ = json.Marshal(map[string]string{"caption": caption})
	}
	if s.rt.saveItem(t.ID, agent.Item{Key: key, Kind: "tool", Tool: tool}) == nil {
		_ = os.Remove(p)
		return toolFailure("Could not save the attachment")
	}
	return toolResult(map[string]any{"attached": f.Name, "size": f.Size}, false)
}

// sentRead prints a file as base64 (one way for this server, a person's
// jail and a machine over ssh). $1 path, $2 the most bytes.
const sentRead = `[ -f "$1" ] || { echo "it is not there any more" >&2; exit 3; }
n=$(wc -c < "$1") || exit 3
[ "$n" -le "$2" ] || { echo "it is too big to show here ($n bytes)" >&2; exit 4; }
base64 < "$1"
`

var errSentGone = errors.New("sent file gone")

// sentLocks: one copy of a file at a time (the save after the tool result and
// the first look at it can race).
var sentLocks = struct {
	sync.Mutex
	m map[string]*sync.Mutex
}{m: map[string]*sync.Mutex{}}

func sentLock(k string) func() {
	sentLocks.Lock()
	l := sentLocks.m[k]
	if l == nil {
		l = &sync.Mutex{}
		sentLocks.m[k] = l
	}
	sentLocks.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		sentLocks.Lock()
		delete(sentLocks.m, k)
		sentLocks.Unlock()
	}
}

func (s *Server) sentDir(threadID string) string {
	return filepath.Join(s.cfg.DataDir, "sent", threadID)
}

func (s *Server) sentPath(threadID, key string, n int) string {
	h := sha256.Sum256([]byte(key))
	return filepath.Join(s.sentDir(threadID), hex.EncodeToString(h[:12])+"-"+strconv.Itoa(n))
}

// keepSent copies what a SendUserFile call sent, right after it is done.
func (s *Server) keepSent(threadID string, it agent.Item) {
	if it.Tool == nil || it.Tool.Kind != "file" || it.Tool.Status != "done" {
		return
	}
	ctx, cancel := context.WithTimeout(s.rt.ctx, 5*time.Minute)
	defer cancel()
	t, err := s.store.GetThreadAny(ctx, threadID)
	if err != nil {
		return
	}
	for n, f := range it.Tool.Files {
		if _, err := s.sentCopy(ctx, t, it.Key, n, f); err != nil {
			s.log.Warn("sent file: no copy", "thread", threadID, "file", f.Path, "err", err)
		}
	}
}

// sentCopy returns the copy of a sent file, making it first when there is none.
func (s *Server) sentCopy(ctx context.Context, t *store.Thread, key string, n int, f agent.SentFile) (string, error) {
	p := s.sentPath(t.ID, key, n)
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	defer sentLock(p)()
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	// Pocket's own file tool always takes a snapshot before publishing.
	// A missing snapshot must never be replaced by a later file at that path.
	if strings.HasPrefix(key, "sent-") {
		return "", errSentGone
	}
	_, err := s.copySent(ctx, t, p, f.Path, false)
	return p, err
}

func (s *Server) copySent(ctx context.Context, t *store.Thread, p, path string, workspaceOnly bool) (int64, error) {
	data, err := s.readSent(ctx, t, path, workspaceOnly)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return 0, err
	}
	tmp := p + ".tmp"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return 0, err
	}
	return int64(len(data)), os.Rename(tmp, p)
}

// readSent reads a file where the thread's agent runs: on this server (in
// its person's jail when they have one) or on its machine over ssh.
func (s *Server) readSent(ctx context.Context, t *store.Thread, path string, workspaceOnly bool) ([]byte, error) {
	if path == "" {
		return nil, errSentGone
	}
	if !strings.HasPrefix(path, "/") {
		if t.Cwd == "" {
			return nil, errSentGone
		}
		path = filepath.Join(t.Cwd, path)
	}
	script := sentRead
	args := []string{path, strconv.Itoa(sentMax)}
	if workspaceOnly {
		// Resolve the parent on the agent's machine, inside its jail if any.
		// Stay in that directory for the read and refuse a linked leaf.
		script = `cd -P "$3" || exit 3
root=$(pwd -P) || exit 3
cd -P "${1%/*}/" || exit 3
case "$(pwd -P)/" in "${root%/}/"*) ;; *) echo "outside the conversation folder" >&2; exit 3;; esac
set -- "./${1##*/}" "$2"
[ ! -L "$1" ] || { echo "send the file itself, not a symbolic link" >&2; exit 3; }
` + sentRead
		args = append(args, t.Cwd)
	}
	var out, errOut string
	var err error
	h, herr := s.host(ctx, t.HostID)
	if herr != nil {
		return nil, herr
	}
	if h != nil {
		if !s.mayUseHost(ctx, t.UserID, h) {
			return nil, errSentGone
		}
		out, errOut, err = remoteOf(h).Run(agent.Repeatable(ctx), 3*time.Minute, script, args...)
	} else {
		dir := ""
		if s.jailed(ctx, t.UserID) {
			dir = s.personHome(t.UserID)
		}
		cmd, cerr := agent.LocalCmd(ctx, dir, nil, "sh", append([]string{"-c", script, "sh"}, args...)...)
		if cerr != nil {
			return nil, cerr
		}
		var ob, eb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &ob, &eb
		err = cmd.Run()
		out, errOut = ob.String(), strings.TrimSpace(eb.String())
	}
	if err != nil {
		if errOut == "" {
			return nil, err
		}
		return nil, errors.New(errOut)
	}
	return base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, out))
}

// handleSentFile serves a file the agent sent.
// GET /threads/{id}/sent-file?key=<tool item>&n=<index>[&download=1]
func (s *Server) handleSentFile(w http.ResponseWriter, r *http.Request) {
	t := s.threadAs(w, r, accessView)
	if t == nil {
		return
	}
	key := r.URL.Query().Get("key")
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	st, gerr := s.store.GetItem(r.Context(), t.ID, key)
	if key == "" || err != nil || gerr != nil {
		writeErr(w, http.StatusNotFound, "no such file")
		return
	}
	var it agent.Item
	if json.Unmarshal(st.Data, &it) != nil || it.Tool == nil || it.Tool.Kind != "file" || n < 0 || n >= len(it.Tool.Files) {
		writeErr(w, http.StatusNotFound, "no such file")
		return
	}
	f := it.Tool.Files[n]
	var p string
	if t.UserID != me(r) {
		// Shared viewers only read snapshots already saved for the thread;
		// never trigger an on-demand shell or SSH read on the owner's machine.
		p = s.sentPath(t.ID, key, n)
		if _, err = os.Stat(p); err != nil {
			writeErr(w, http.StatusNotFound, "Pocket AI has no copy of "+f.Name)
			return
		}
	} else {
		p, err = s.sentCopy(r.Context(), t, key, n, f)
		if err != nil {
			writeErr(w, http.StatusNotFound, "Pocket AI has no copy of "+f.Name+": "+err.Error())
			return
		}
	}
	fh, err := os.Open(p)
	if err != nil {
		s.fail(w, err, "sent file")
		return
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		s.fail(w, err, "sent file")
		return
	}
	ctype, active := sentType(f)
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=604800")
	if active {
		// The agent's page runs as nobody: no cookies, no Pocket AI API.
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox allow-forms allow-modals allow-downloads")
	}
	disp := "inline"
	if r.URL.Query().Get("download") == "1" || ctype == "application/octet-stream" {
		disp = "attachment"
	}
	w.Header().Set("Content-Disposition", disp+"; filename*=UTF-8''"+url.PathEscape(f.Name))
	http.ServeContent(w, r, f.Name, fi.ModTime(), fh)
}

// sentType: what a sent file is served as; active = it can run scripts
// (HTML, SVG, XML) and is fenced off.
func sentType(f agent.SentFile) (ctype string, active bool) {
	ext := strings.ToLower(filepath.Ext(f.Name))
	m := f.Mime
	if m == "" {
		m = mime.TypeByExtension(ext)
	}
	if base, _, err := mime.ParseMediaType(m); err == nil {
		m = base
	}
	switch {
	case m == "text/html" || ext == ".html" || ext == ".htm":
		return "text/html; charset=utf-8", true
	case m == "image/svg+xml" || ext == ".svg":
		return "image/svg+xml", true
	case strings.HasSuffix(m, "xml") || ext == ".xml" || ext == ".xhtml":
		return "text/plain; charset=utf-8", false
	case strings.HasPrefix(m, "image/"), strings.HasPrefix(m, "audio/"), strings.HasPrefix(m, "video/"), m == "application/pdf":
		return m, false
	case strings.HasPrefix(m, "text/"), m == "application/json", m == "application/x-ndjson", m == "application/yaml", m == "application/toml",
		m == "application/javascript", m == "application/x-sh", textExt(ext):
		return "text/plain; charset=utf-8", false
	case m != "":
		return m, false
	}
	return "application/octet-stream", false
}

func textExt(ext string) bool {
	switch ext {
	case ".md", ".markdown", ".txt", ".log", ".csv", ".tsv", ".json", ".jsonl", ".yaml", ".yml", ".toml", ".ini", ".conf", ".env",
		".go", ".py", ".js", ".mjs", ".ts", ".tsx", ".jsx", ".css", ".sh", ".zsh", ".bash", ".sql", ".rs", ".rb", ".java", ".kt",
		".swift", ".c", ".h", ".cpp", ".hpp", ".cs", ".php", ".lua", ".nix", ".diff", ".patch":
		return true
	}
	return false
}
