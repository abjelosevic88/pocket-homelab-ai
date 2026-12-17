package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// What a run says about itself (the "pocket-result:" line of its log, see
// link_deploy.go) and the files of its report, read from the machine it ran on.

const (
	deployResultMark = "pocket-result:"
	deployResultMax  = 64 << 10
)

func isResultLine(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), deployResultMark) }

// deployResult is the JSON object of the log's last result line; nil when
// there is none, or when that line is not a JSON object of at most 64 KB (an
// earlier line never stands in for a broken last one).
func deployResult(log string) json.RawMessage {
	lines := strings.Split(log, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !isResultLine(lines[i]) {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), deployResultMark))
		var obj map[string]json.RawMessage
		if len(raw) > deployResultMax || !strings.HasPrefix(raw, "{") || json.Unmarshal([]byte(raw), &obj) != nil {
			return nil
		}
		return json.RawMessage(raw)
	}
	return nil
}

// deployReportDir is the folder of the run's report on its machine (the
// result's "dir"); "" when the run named none that can be read from.
func deployReportDir(d *store.Deploy) string {
	var v struct {
		Dir any `json:"dir"`
	}
	if len(d.Result) == 0 || json.Unmarshal(d.Result, &v) != nil {
		return ""
	}
	dir, _ := v.Dir.(string)
	if !strings.HasPrefix(dir, "/") || len(dir) > 1024 || strings.ContainsAny(dir, "\x00\n\r") || path.Clean(dir) == "/" {
		return ""
	}
	return path.Clean(dir)
}

// deployFilePath checks the path of a report file: inside the folder (not
// absolute, no ".."), nothing a shell or a header could trip over. An empty
// path, or one ending in "/", is that folder's index.html.
func deployFilePath(raw string) (string, bool) {
	if len(raw) > 1024 || strings.ContainsAny(raw, "\x00\n\r\\") || strings.HasPrefix(raw, "/") {
		return "", false
	}
	if raw == "" || strings.HasSuffix(raw, "/") {
		raw += "index.html"
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", false
		}
	}
	p := path.Clean(raw)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

// deployFileType: what a report file is served as, by its name.
func deployFileType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json"
	case ".txt", ".log", ".mjs", ".md":
		return "text/plain; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".zip":
		return "application/zip"
	case ".webm":
		return "video/webm"
	}
	return "application/octet-stream"
}

// deployFileMax: bigger report files are not read (413).
const deployFileMax = 25 << 20

// wtDeployFile: $1 the report's folder, $2 a file in it, $3 the most bytes.
// Prints none=1 (not there, not a plain file, or a link that leads out of the
// folder), big=<bytes>, or "@@file" and the file as base64. $f is a full
// path, so no "--" before it (busybox's realpath takes that for a file).
const wtDeployFile = `root=$(cd -P -- "$1" 2>/dev/null && pwd -P) || { echo "none=1"; exit 0; }
f="$root/$2"
[ -f "$f" ] || { echo "none=1"; exit 0; }
if command -v realpath >/dev/null 2>&1; then
  real=$(realpath "$f" 2>/dev/null) || { echo "none=1"; exit 0; }
else
  # no realpath there: the folder with its links followed; the file may not be a link
  [ -L "$f" ] && { echo "none=1"; exit 0; }
  dir=$(cd -P -- "$(dirname "$f")" 2>/dev/null && pwd -P) || { echo "none=1"; exit 0; }
  real="$dir/$(basename "$f")"
fi
case "$real" in "$root"/*) ;; *) echo "none=1"; exit 0 ;; esac
n=$(wc -c < "$real" 2>/dev/null | tr -d ' ')
[ -n "$n" ] || { echo "none=1"; exit 0; }
[ "$n" -le "$3" ] || { echo "big=$n"; exit 0; }
echo "@@file"
base64 < "$real"
`

var (
	errDeployFileNone = errors.New("this run has no such file")
	errDeployFileBig  = errors.New("that file is too big to show here (over 25 MB)")
)

// Report files read lately, kept in memory: a report with many pictures is
// read once, not once per picture per viewer. Short commands already share
// one ssh connection per machine, but every file is still a round trip (and
// a base64 of the file) each time. A finished run's files don't change.
const (
	deployFilesKeep     = 15 * time.Minute
	deployFilesMissKeep = time.Minute // "no such file" is asked again sooner
	deployFilesMost     = 200
	deployFilesMostSize = 64 << 20
)

type deployFileKept struct {
	data []byte
	err  error // errDeployFileNone, errDeployFileBig
	at   time.Time
}

func (f *deployFileKept) fresh(now time.Time) bool {
	keep := deployFilesKeep
	if f.err != nil {
		keep = deployFilesMissKeep
	}
	return now.Sub(f.at) < keep
}

type deployFileCache struct {
	sync.Mutex
	m    map[string]*deployFileKept
	size int
}

var deployFiles = &deployFileCache{m: map[string]*deployFileKept{}}

func (c *deployFileCache) get(key string) *deployFileKept {
	c.Lock()
	defer c.Unlock()
	f := c.m[key]
	if f == nil || !f.fresh(time.Now()) {
		return nil
	}
	return f
}

func (c *deployFileCache) drop(key string) {
	if f := c.m[key]; f != nil {
		c.size -= len(f.data)
		delete(c.m, key)
	}
}

func (c *deployFileCache) put(key string, f *deployFileKept) {
	c.Lock()
	defer c.Unlock()
	now := time.Now()
	c.drop(key)
	for k, old := range c.m {
		if !old.fresh(now) {
			c.drop(k)
		}
	}
	c.m[key], c.size = f, c.size+len(f.data)
	for len(c.m) > deployFilesMost || c.size > deployFilesMostSize {
		oldest := ""
		for k, old := range c.m {
			if oldest == "" || old.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
		c.drop(oldest) // the one just put goes last: it is the newest
	}
}

// deployFile reads a file of the run's report from the machine it ran on.
// rel went through deployFilePath.
func (s *Server) deployFile(ctx context.Context, d *store.Deploy, rel string) ([]byte, error) {
	dir := deployReportDir(d)
	if dir == "" {
		return nil, errDeployFileNone
	}
	key := strconv.FormatInt(d.ID, 10) + "|" + rel
	if f := deployFiles.get(key); f != nil {
		return f.data, f.err
	}
	defer sentLock("deploy-file|" + key)() // many viewers of one picture: one read
	if f := deployFiles.get(key); f != nil {
		return f.data, f.err
	}
	h, err := s.host(ctx, d.HostID)
	if err != nil {
		return nil, errDeployFileNone // the machine is not set up any more
	}
	out, errOut, err := shOn(agent.Repeatable(ctx), h, 2*time.Minute, wtDeployFile, dir, rel, strconv.Itoa(deployFileMax))
	if err != nil {
		where := "this server"
		if h != nil {
			where = h.Name
		}
		return nil, errors.New("could not read the file from " + where + ": " + oneLine(firstNonEmpty(remoteErr(errOut, err), err.Error()), 300))
	}
	f := &deployFileKept{at: time.Now()}
	meta, b64, found := strings.Cut(out, "@@file\n")
	switch m := kv(meta); {
	case found:
		f.data, err = base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, b64))
		if err != nil {
			return nil, errors.New("the file did not come through whole; try again")
		}
	case m["big"] != "":
		f.err = errDeployFileBig
	default:
		f.err = errDeployFileNone
	}
	deployFiles.put(key, f)
	return f.data, f.err
}

// handleLinkDeployFile serves a file of a run's report (a UI test's pages and
// pictures), read from the folder its result names on the machine it ran on.
// GET /link/deploys/{id}/file?path=<file in that folder>
func (s *Server) handleLinkDeployFile(w http.ResponseWriter, r *http.Request) {
	u := s.linkUser(w, r)
	if u == nil {
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	d, err := s.store.GetDeploy(r.Context(), id)
	if err != nil {
		s.fail(w, err, "deploy")
		return
	}
	rel, ok := deployFilePath(r.URL.Query().Get("path"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "that is not a file of this run's report")
		return
	}
	data, err := s.deployFile(r.Context(), d, rel)
	switch {
	case errors.Is(err, errDeployFileNone):
		writeErr(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, errDeployFileBig):
		writeErr(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	// It comes from a test run: it must never run as this origin.
	w.Header().Set("Content-Type", deployFileType(rel))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", "private, max-age=900")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
