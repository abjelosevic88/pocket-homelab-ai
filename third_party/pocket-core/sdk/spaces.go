package sdk

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Spaces (docs/spaces.md): who an item is shared with, the same way in every
// app. Everything stays private to its owner unless the owner shares it with
//
//	""            only me (the default)
//	"household"   everyone with an account on this box
//	"space:<n>"   a space: a partner, the kids, a group the people made in Core
//
// The app stores that one word next to the item (a `share` column) and asks
// Core who may see it. People make and change spaces in Core (Your spaces);
// apps never keep their own copy of the groups. Core puts core.space.changed
// on the bus when a space or its members change.

// Share values every app understands.
const (
	SharePrivate   = ""
	ShareHousehold = "household"
)

// Space is a group of people an item can be shared with.
type Space struct {
	// ID is the share value: "household" or "space:<n>".
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Kind    string        `json:"kind"` // household | partner | custom
	Members []SpaceMember `json:"members"`
}

// SpaceMember is one person in a space.
type SpaceMember struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

type spacesCached struct {
	v  []Space
	at time.Time
}

// spacesTTL keeps a person's spaces for a short while: sharing checks run on
// every list, and a change shows within this time (or at once on the event).
const spacesTTL = 30 * time.Second

// Spaces lists the spaces the person is in, the household first. Cached for
// 30 seconds per person; ForgetSpaces drops the cache (on core.space.changed).
func (c *Client) Spaces(ctx context.Context, email string) ([]Space, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	key := strings.ToLower(strings.TrimSpace(email))
	c.mu.RLock()
	hit, ok := c.spaces[key]
	c.mu.RUnlock()
	if ok && time.Since(hit.at) < spacesTTL {
		return hit.v, nil
	}
	var out []Space
	if _, err := c.do(ctx, http.MethodGet, "/api/v1/spaces?"+url.Values{"user": {email}}.Encode(), c.Token(), nil, &out); err != nil {
		if ok {
			return hit.v, nil // Core away: the last answer rather than nothing
		}
		return nil, err
	}
	c.mu.Lock()
	c.spaces[key] = spacesCached{v: out, at: time.Now()}
	c.mu.Unlock()
	return out, nil
}

// ForgetSpaces drops every cached answer, so the next check asks Core.
func (c *Client) ForgetSpaces() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.spaces = map[string]spacesCached{}
	c.mu.Unlock()
}

// ValidShare reports whether a share value has the right shape ("" counts).
func ValidShare(share string) bool {
	if share == SharePrivate || share == ShareHousehold {
		return true
	}
	n, ok := strings.CutPrefix(share, "space:")
	if !ok || n == "" || len(n) > 12 {
		return false
	}
	for _, r := range n {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// InShare reports whether the person is one of the people an item shared as
// share reaches. "" (only me) is always false: the app checks the owner
// itself. Without Core nothing is shared.
func (c *Client) InShare(ctx context.Context, share, email string) bool {
	if share == SharePrivate || email == "" || !ValidShare(share) {
		return false
	}
	spaces, err := c.Spaces(ctx, email)
	if err != nil {
		return false
	}
	for _, s := range spaces {
		if s.ID == share {
			return true
		}
	}
	return false
}

// ShareMembers lists the people an item the owner shared as share reaches,
// the owner left out (for "shared with" lines and notifications). Only the
// owner's own spaces count: an owner who left a space shares with nobody there.
func (c *Client) ShareMembers(ctx context.Context, owner, share string) []SpaceMember {
	if share == SharePrivate || !ValidShare(share) {
		return nil
	}
	spaces, err := c.Spaces(ctx, owner)
	if err != nil {
		return nil
	}
	for _, s := range spaces {
		if s.ID != share {
			continue
		}
		out := []SpaceMember{}
		for _, m := range s.Members {
			if !strings.EqualFold(m.Email, owner) {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// ShareChoice is one line of a share picker.
type ShareChoice struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

// SpacesPath is where an app answers its own pages' share picker.
const SpacesPath = "/api/v1/pocket/spaces"

// SpacesHandler answers GET /api/v1/pocket/spaces for the app's web pages
// (the sdk/ui ShareSelect component): "Only me", then the person's spaces
// with who is in them. Mount it behind the app's normal sign-in. Without
// Core only "Only me" comes back, so the picker hides itself.
func (c *Client) SpacesHandler(email func(*http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who := email(r)
		if who == "" {
			capabilityJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in first"})
			return
		}
		out := []ShareChoice{{Value: SharePrivate, Label: "Only me"}}
		if c.Configured() {
			spaces, _ := c.Spaces(r.Context(), who)
			for _, s := range spaces {
				var names []string
				for _, m := range s.Members {
					if strings.EqualFold(m.Email, who) {
						continue
					}
					n := strings.Fields(m.Name)
					if len(n) == 0 {
						n = []string{m.Email}
					}
					names = append(names, n[0])
				}
				if len(names) == 0 {
					continue // nobody else in it yet: sharing there reaches no one
				}
				detail := strings.Join(names, ", ")
				if len(names) > 4 {
					detail = strings.Join(names[:3], ", ") + " and " + strconv.Itoa(len(names)-3) + " more"
				}
				out = append(out, ShareChoice{Value: s.ID, Label: s.Name, Detail: detail})
			}
		}
		capabilityJSON(w, http.StatusOK, map[string]any{"choices": out})
	}
}
