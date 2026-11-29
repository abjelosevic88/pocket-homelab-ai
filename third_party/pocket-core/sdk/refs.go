package sdk

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Cross-app links (docs/refs.md). Every item in a Pocket app has one address,
//
//	pocket://<app>/<kind>/<id>        pocket://notes/note/12
//
// An app tells Core which other items one of its items points to (SetRefs:
// pocket:// addresses or the plain web address of an item in another Pocket
// app, which Core turns into its pocket:// one), and asks Core what points to
// one of its own items (Backlinks) to show a "Linked from" list. Core keeps
// the index per person; nobody else's links are ever seen.
//
// Manifest.Entities says which kinds an app holds and the path that opens
// one, so Core can turn an address into a web address and back.

// Entity is one kind of item an app holds and the path in the app that opens
// one: {Kind: "note", Name: "Note", Path: "/note/{id}"}. The path may carry a
// query ("/?task={id}"); {id} is replaced by the item's id, path-escaped.
type Entity struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Path string `json:"path"`
	// Also are other web addresses that open the same item (older links,
	// a page that needs a parent id), so pasted ones count as links too:
	// "/list/{_}?task={id}", "/index.php/apps/notes/note/{id}". {_} is any one
	// path part or query value. At most 4; Path is what Core opens.
	Also []string `json:"also,omitempty"`
}

// URIScheme starts every item address.
const URIScheme = "pocket://"

var (
	refSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	refKindRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	// a pocket:// address or a web address inside text; trailing punctuation is trimmed after.
	refFindRe = regexp.MustCompile(`(?i)\b(?:pocket://[a-z0-9-]+/[a-z0-9_-]+/[^\s<>"'\x60]+|https?://[^\s<>"'\x60]+)`)
)

// Ref is a parsed item address.
type Ref struct {
	App  string `json:"app"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// URI is the address of an item: pocket://app/kind/id (the id path-escaped).
func URI(app, kind, id string) string {
	return URIScheme + app + "/" + kind + "/" + url.PathEscape(id)
}

// String is the item's address.
func (r Ref) String() string { return URI(r.App, r.Kind, r.ID) }

// ParseURI reads a pocket:// address; false when it is not one.
func ParseURI(s string) (Ref, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 400 || !strings.HasPrefix(strings.ToLower(s), URIScheme) {
		return Ref{}, false
	}
	parts := strings.SplitN(s[len(URIScheme):], "/", 3)
	if len(parts) != 3 {
		return Ref{}, false
	}
	app, kind := strings.ToLower(parts[0]), strings.ToLower(parts[1])
	id, err := url.PathUnescape(parts[2])
	if err != nil || !refSlugRe.MatchString(app) || !refKindRe.MatchString(kind) || id == "" || len(id) > 200 || strings.ContainsAny(id, "\x00\n\r") {
		return Ref{}, false
	}
	return Ref{App: app, Kind: kind, ID: id}, true
}

// FindLinks picks the pocket:// and web addresses out of text (a note, a
// description), in order, without repeats; at most 200. Hand them to SetRefs
// as they are: Core keeps only the ones that are items in a Pocket app.
func FindLinks(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range refFindRe.FindAllString(text, -1) {
		m = strings.TrimRight(m, ".,;:!?)]}*_~")
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
		if len(out) == 200 {
			break
		}
	}
	return out
}

// RefFrom is the item that points somewhere: its address, the title a
// "Linked from" list shows and (optional) the path or web address that opens
// it; empty = Core builds it from the manifest's Entities.
type RefFrom struct {
	URI   string `json:"uri"`
	Title string `json:"title"`
	URL   string `json:"url,omitempty"`
}

// Backlink is one item that points to the asked one.
type Backlink struct {
	URI       string `json:"uri"`
	App       string `json:"app"`
	AppName   string `json:"app_name"`
	Icon      string `json:"icon,omitempty"`
	Kind      string `json:"kind"`
	KindName  string `json:"kind_name,omitempty"`
	Title     string `json:"title"`
	URL       string `json:"url,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// SetRefs says what one of the app's items points to now, for one person:
// it replaces what was said before (an empty list removes them). from.URI
// must be one of this app's addresses. It returns the addresses Core kept.
// Call it after the item is saved; a failure only means "Linked from" lags.
func (c *Client) SetRefs(ctx context.Context, email string, from RefFrom, to []string) ([]string, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if to == nil {
		to = []string{}
	}
	var out struct {
		To []string `json:"to"`
	}
	_, err := c.do(ctx, http.MethodPut, "/api/v1/refs", c.Token(), map[string]any{"user": email, "from": from, "to": to}, &out)
	return out.To, err
}

// DropRefs forgets an item that was deleted: what it pointed to and what
// pointed to it, for the person.
func (c *Client) DropRefs(ctx context.Context, email, uri string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	q := url.Values{"user": {email}, "uri": {uri}}
	_, err := c.do(ctx, http.MethodDelete, "/api/v1/refs?"+q.Encode(), c.Token(), nil, nil)
	return err
}

// Backlinks lists what points to one of the app's own items, for the person,
// newest first. URLs come back absolute.
func (c *Client) Backlinks(ctx context.Context, email, uri string) ([]Backlink, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var out []Backlink
	q := url.Values{"user": {email}, "uri": {uri}}
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/refs/backlinks?"+q.Encode(), c.Token(), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// BacklinksPath is where an app answers its own pages' "Linked from" list.
const BacklinksPath = "/api/v1/pocket/backlinks"

// BacklinksHandler answers GET /api/v1/pocket/backlinks?kind=&id= for the
// app's web pages (the sdk/ui LinkedFrom component): mount it behind the
// app's normal sign-in. email names the signed-in person ("" = refuse).
// Without Core it answers an empty list, so the page shows nothing.
func (c *Client) BacklinksHandler(app string, email func(*http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who := email(r)
		if who == "" {
			capabilityJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in first"})
			return
		}
		kind, id := strings.TrimSpace(r.URL.Query().Get("kind")), strings.TrimSpace(r.URL.Query().Get("id"))
		if !refKindRe.MatchString(kind) || id == "" || len(id) > 200 {
			capabilityJSON(w, http.StatusBadRequest, map[string]string{"error": "kind and id required"})
			return
		}
		items := []Backlink{}
		if c.Configured() {
			if got, err := c.Backlinks(r.Context(), who, URI(app, kind, id)); err == nil && got != nil {
				items = got
			}
		}
		capabilityJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}
