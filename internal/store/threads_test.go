package store

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
)

// Favorites lists a person's pinned threads, archived ones too, and nobody else's.
func TestListThreadsFavorites(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a := &User{Email: "a@example.com", Name: "A", Role: "admin"}
	b := &User{Email: "b@example.com", Name: "B", Role: "member"}
	for _, u := range []*User{a, b} {
		if err := s.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, th := range []*Thread{
		{ID: "fav", UserID: a.ID, Pinned: true},
		{ID: "fav-archived", UserID: a.ID, Pinned: true, Archived: true},
		{ID: "plain", UserID: a.ID},
		{ID: "theirs", UserID: b.ID, Pinned: true},
	} {
		pinned, archived := th.Pinned, th.Archived
		if err := s.CreateThread(ctx, th); err != nil {
			t.Fatal(err)
		}
		th.Pinned, th.Archived = pinned, archived
		if err := s.UpdateThread(ctx, th); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListThreads(ctx, a.ID, ThreadFilter{Favorites: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, th := range list {
		got[th.ID] = true
	}
	if len(list) != 2 || !got["fav"] || !got["fav-archived"] {
		t.Fatalf("favorites = %v", got)
	}
	list, _ = s.ListThreads(ctx, a.ID, ThreadFilter{})
	if len(list) != 2 { // fav + plain: the archived favorite stays out of the usual list
		t.Fatalf("usual list has %d threads", len(list))
	}
}

func TestPanelChatBackfillMigration(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u := &User{Email: "m@example.com", Name: "M", Role: "admin"}
	if err := s.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	finishedAt := "2026-12-20T10:00:00Z"
	if err := s.CreatePanel(ctx, &Panel{
		ID: "p1", UserID: u.ID, Kind: "refine", Title: "Plan", Question: "Q",
		Status: "done", FinishedAt: finishedAt,
	}, nil); err != nil {
		t.Fatal(err)
	}

	mk := func(id string, pinned bool, status string) {
		th := &Thread{ID: id, UserID: u.ID, Provider: "claude", Source: "panel", SourceRef: "p1", Status: status}
		if err := s.CreateThread(ctx, th); err != nil {
			t.Fatal(err)
		}
		if pinned || status != "" {
			th.Pinned, th.Status = pinned, status
			if err := s.UpdateThread(ctx, th); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("untouched", false, "idle")
	mk("editor-chat", false, "idle")
	mk("continued", false, "idle")
	mk("starred", true, "idle")
	mk("still-working", false, "running")

	addItem := func(tid, key, body, at string) {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO items (thread_id, key, kind, data, body, created_at, updated_at) VALUES (?, ?, 'user', '{}', ?, ?, ?)`, tid, key, body, at, at); err != nil {
			t.Fatal(err)
		}
	}
	addItem("untouched", "u1", "panel round prompt", "2026-12-20T09:55:00Z")
	addItem("editor-chat", "u1", "The person who started the panel writes to you about the text, in the panel's chat. The current version is version 1.", "2026-12-20T10:05:00Z")
	addItem("continued", "u1", "typing is not working properly", "2026-12-24T09:30:00Z")

	sqlBytes, err := migrationFS.ReadFile("migrations/0050_panel_chat_source.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, string(sqlBytes)); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"untouched":     "panel",
		"editor-chat":   "panel",
		"continued":     "panel-chat",
		"starred":       "panel-chat",
		"still-working": "panel-chat",
	}
	for id, w := range want {
		th, err := s.GetThreadAny(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if th.Source != w {
			t.Errorf("thread %s source = %q, want %q", id, th.Source, w)
		}
	}
}
