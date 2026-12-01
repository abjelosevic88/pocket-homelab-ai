package store

import (
	"context"
	"encoding/json"
	"time"
)

// PanelDraft is a panel another app prepared for the person, not started yet.
type PanelDraft struct {
	ID        string `json:"id"`
	UserID    int64  `json:"-"`
	App       string `json:"app"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Question  string `json:"question"`
	Material  string `json:"material"`
	Cwd       string `json:"cwd"`
	HostID    int64  `json:"host_id"`
	CreatedAt string `json:"created_at"`
	// Link: the item it is about (nil = none); the panel keeps it
	Link *PanelLink `json:"link,omitempty"`
}

const panelDraftCols = `id, user_id, app, kind, title, question, material, cwd, host_id, created_at, link`

// SavePanelDraft keeps a new draft; drafts older than two weeks go.
func (s *Store) SavePanelDraft(ctx context.Context, d *PanelDraft) error {
	d.CreatedAt = Now()
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM panel_drafts WHERE created_at < ?`, time.Now().UTC().Add(-14*24*time.Hour).Format(time.RFC3339Nano))
	link := ""
	if d.Link != nil {
		b, _ := json.Marshal(d.Link)
		link = string(b)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO panel_drafts (`+panelDraftCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.UserID, d.App, d.Kind, d.Title, d.Question, d.Material, d.Cwd, d.HostID, d.CreatedAt, link)
	return err
}

// GetPanelDraft is one of the person's drafts.
func (s *Store) GetPanelDraft(ctx context.Context, userID int64, id string) (*PanelDraft, error) {
	var d PanelDraft
	var link string
	err := s.DB.QueryRowContext(ctx, `SELECT `+panelDraftCols+` FROM panel_drafts WHERE id = ? AND user_id = ?`, id, userID).
		Scan(&d.ID, &d.UserID, &d.App, &d.Kind, &d.Title, &d.Question, &d.Material, &d.Cwd, &d.HostID, &d.CreatedAt, &link)
	if err != nil {
		return nil, notFound(err)
	}
	if link != "" {
		var l PanelLink
		if json.Unmarshal([]byte(link), &l) == nil && l.Ref != "" {
			d.Link = &l
		}
	}
	return &d, nil
}

// DeletePanelDraft drops a draft (started, or thrown away).
func (s *Store) DeletePanelDraft(ctx context.Context, userID int64, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM panel_drafts WHERE id = ? AND user_id = ?`, id, userID)
	return err
}
