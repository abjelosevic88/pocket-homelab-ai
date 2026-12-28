package server

import (
	"context"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func TestDeleteOldArchived(t *testing.T) {
	s, h, root := testServer(t)
	ctx := context.Background()
	alice, au := person(t, s, h, "alice@example.com", "admin", false)

	old := thread(t, s, au.ID, root)    // archived long ago: goes
	fav := thread(t, s, au.ID, root)    // archived long ago but a favorite: stays
	recent := thread(t, s, au.ID, root) // archived yesterday: stays
	active := thread(t, s, au.ID, root) // never archived: stays
	back := thread(t, s, au.ID, root)   // archived long ago, then moved out: stays
	for _, th := range []*store.Thread{old, fav, recent, back} {
		alice.want("PATCH", "/api/v1/threads/"+th.ID, map[string]any{"archived": true}, 200, nil)
	}
	alice.want("PATCH", "/api/v1/threads/"+fav.ID, map[string]any{"pinned": true}, 200, nil)
	long := store.FormatTime(time.Now().Add(-40 * 24 * time.Hour))
	for _, id := range []string{old.ID, fav.ID, back.ID} {
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET archived_at=? WHERE id=?`, long, id); err != nil {
			t.Fatal(err)
		}
	}
	alice.want("PATCH", "/api/v1/threads/"+back.ID, map[string]any{"archived": false}, 200, nil)
	var at string
	_ = s.store.DB.QueryRowContext(ctx, `SELECT archived_at FROM threads WHERE id=?`, recent.ID).Scan(&at)
	if at == "" {
		t.Fatal("archiving did not record when")
	}
	_ = s.store.DB.QueryRowContext(ctx, `SELECT archived_at FROM threads WHERE id=?`, back.ID).Scan(&at)
	if at != "" {
		t.Fatalf("moved out of the archive but archived_at = %q", at)
	}

	// Off by default: nothing goes.
	var st store.Settings
	alice.want("GET", "/api/v1/settings", nil, 200, &st)
	if st.ArchiveDeleteDays != 0 {
		t.Fatalf("default archive_delete_days = %d, want 0 (never)", st.ArchiveDeleteDays)
	}
	s.deleteOldArchived(ctx, au.ID)
	if _, err := s.store.GetThread(ctx, au.ID, old.ID); err != nil {
		t.Fatal("deleted with the setting off")
	}

	alice.want("PUT", "/api/v1/settings", map[string]any{"archive_delete_days": -1}, 400, nil)
	alice.want("PUT", "/api/v1/settings", map[string]any{"archive_delete_days": 30}, 200, &st)
	if st.ArchiveDeleteDays != 30 {
		t.Fatalf("archive_delete_days = %d, want 30", st.ArchiveDeleteDays)
	}
	s.deleteOldArchived(ctx, au.ID)
	if _, err := s.store.GetThread(ctx, au.ID, old.ID); err == nil {
		t.Fatal("old archived conversation kept")
	}
	for _, th := range []*store.Thread{fav, recent, active, back} {
		if _, err := s.store.GetThread(ctx, au.ID, th.ID); err != nil {
			t.Fatalf("%s deleted: %v", th.ID, err)
		}
	}
}

type stopIdleSession struct {
	agent.Session
	closed bool
}

func (s *stopIdleSession) Close() error { s.closed = true; return nil }

func TestDeleteOldInactive(t *testing.T) {
	s, h, root := testServer(t)
	ctx := context.Background()
	alice, au := person(t, s, h, "alice@example.com", "admin", false)

	old := thread(t, s, au.ID, root)      // old idle unarchived: goes
	fav := thread(t, s, au.ID, root)      // old favorite: stays
	recent := thread(t, s, au.ID, root)   // recent activity: stays
	archived := thread(t, s, au.ID, root) // archived: stays (handled by archive_delete_days)
	panel := thread(t, s, au.ID, root)    // panel participant: stays
	running := thread(t, s, au.ID, root)  // running: stays
	hb := thread(t, s, au.ID, root)       // has active heartbeat: stays
	def := thread(t, s, au.ID, root)      // has waiting deferred prompt: stays
	rc := thread(t, s, au.ID, root)       // has Remote Control: stays

	alice.want("PATCH", "/api/v1/threads/"+fav.ID, map[string]any{"pinned": true}, 200, nil)
	alice.want("PATCH", "/api/v1/threads/"+archived.ID, map[string]any{"archived": true}, 200, nil)

	long := store.FormatTime(time.Now().Add(-15 * 24 * time.Hour))
	for _, id := range []string{old.ID, fav.ID, archived.ID, panel.ID, running.ID, hb.ID, def.ID, rc.ID} {
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET activity_at=? WHERE id=?`, long, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET source='panel' WHERE id=?`, panel.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET status='running' WHERE id=?`, running.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO heartbeats (thread_id, user_id, prompt, spec, next_at, created_at) VALUES (?, ?, 'check', 'in 1h', ?, ?)`,
		hb.ID, au.ID, store.FormatTime(time.Now().Add(time.Hour)), store.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO deferred_prompts (id, user_id, thread_id, after_thread_id, after_title, after_turns, text, status) VALUES ('dp1', ?, ?, ?, 'other', 1, 'next', 'waiting')`,
		au.ID, def.ID, recent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO thread_remote (thread_id, bridge_session_id, session_url, updated_at) VALUES (?, 'b1', 'https://claude.ai/code/1', ?)`,
		rc.ID, store.Now()); err != nil {
		t.Fatal(err)
	}

	// Off by default: nothing goes.
	var st store.Settings
	alice.want("GET", "/api/v1/settings", nil, 200, &st)
	if st.InactiveDeleteDays != 0 {
		t.Fatalf("default inactive_delete_days = %d, want 0", st.InactiveDeleteDays)
	}
	s.deleteOldInactive(ctx, au.ID)
	if _, err := s.store.GetThread(ctx, au.ID, old.ID); err != nil {
		t.Fatal("deleted with the setting off")
	}

	alice.want("PUT", "/api/v1/settings", map[string]any{"inactive_delete_days": -1}, 400, nil)
	alice.want("PUT", "/api/v1/settings", map[string]any{"inactive_delete_days": 7}, 200, &st)
	if st.InactiveDeleteDays != 7 {
		t.Fatalf("inactive_delete_days = %d, want 7", st.InactiveDeleteDays)
	}
	s.deleteOldInactive(ctx, au.ID)
	if _, err := s.store.GetThread(ctx, au.ID, old.ID); err == nil {
		t.Fatal("old inactive conversation kept")
	}
	for _, th := range []*store.Thread{fav, recent, archived, panel, running, hb, def, rc} {
		if _, err := s.store.GetThread(ctx, au.ID, th.ID); err != nil {
			t.Fatalf("%s deleted: %v", th.ID, err)
		}
	}
}

func TestTabCloseActionAndStopIdle(t *testing.T) {
	s, h, root := testServer(t)
	ctx := context.Background()
	alice, au := person(t, s, h, "alice@example.com", "admin", false)

	var st store.Settings
	alice.want("GET", "/api/v1/settings", nil, 200, &st)
	if st.TabCloseAction != "keep" {
		t.Fatalf("default tab_close_action = %q, want keep", st.TabCloseAction)
	}
	alice.want("PUT", "/api/v1/settings", map[string]any{"tab_close_action": "nope"}, 400, nil)
	alice.want("PUT", "/api/v1/settings", map[string]any{"tab_close_action": "archive"}, 200, &st)
	if st.TabCloseAction != "archive" {
		t.Fatalf("tab_close_action = %q, want archive", st.TabCloseAction)
	}
	alice.want("PUT", "/api/v1/settings", map[string]any{"tab_close_action": "stop"}, 200, &st)
	if st.TabCloseAction != "stop" {
		t.Fatalf("tab_close_action = %q, want stop", st.TabCloseAction)
	}
	alice.want("PUT", "/api/v1/settings", map[string]any{"tab_close_action": ""}, 200, &st)
	if st.TabCloseAction != "keep" {
		t.Fatalf("empty tab_close_action = %q, want keep", st.TabCloseAction)
	}

	// if_idle archive skips favorites, running threads, and threads with heartbeats.
	idle := thread(t, s, au.ID, root)
	fav := thread(t, s, au.ID, root)
	busy := thread(t, s, au.ID, root)
	hb := thread(t, s, au.ID, root)
	alice.want("PATCH", "/api/v1/threads/"+fav.ID, map[string]any{"pinned": true}, 200, nil)
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET status='running' WHERE id=?`, busy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO heartbeats (thread_id, user_id, prompt, spec, next_at, created_at) VALUES (?, ?, 'check', 'in 1h', ?, ?)`,
		hb.ID, au.ID, store.FormatTime(time.Now().Add(time.Hour)), store.Now()); err != nil {
		t.Fatal(err)
	}

	var got store.Thread
	alice.want("PATCH", "/api/v1/threads/"+idle.ID, map[string]any{"archived": true, "if_idle": true}, 200, &got)
	if !got.Archived {
		t.Fatal("idle thread was not archived")
	}
	for _, th := range []*store.Thread{fav, busy, hb} {
		alice.want("PATCH", "/api/v1/threads/"+th.ID, map[string]any{"archived": true, "if_idle": true}, 200, &got)
		if got.Archived {
			t.Fatalf("%s was archived despite if_idle", th.ID)
		}
	}
	// Manual archive (without if_idle) still archives favorites.
	alice.want("PATCH", "/api/v1/threads/"+fav.ID, map[string]any{"archived": true}, 200, &got)
	if !got.Archived {
		t.Fatal("manual archive did not archive favorite")
	}

	// POST /threads/{id}/stop-idle stops an idle live process and leaves busy ones alone.
	liveIdle := thread(t, s, au.ID, root)
	liveBusy := thread(t, s, au.ID, root)
	idleSess := &stopIdleSession{}
	busySess := &stopIdleSession{}
	_, idleCancel := context.WithCancel(ctx)
	_, busyCancel := context.WithCancel(ctx)
	s.rt.mu.Lock()
	s.rt.runs[liveIdle.ID] = &run{threadID: liveIdle.ID, sess: idleSess, cancel: idleCancel, pending: map[string]bool{}}
	s.rt.runs[liveBusy.ID] = &run{threadID: liveBusy.ID, sess: busySess, cancel: busyCancel, running: true, pending: map[string]bool{}}
	s.rt.mu.Unlock()

	var resp struct {
		Stopped bool `json:"stopped"`
	}
	alice.want("POST", "/api/v1/threads/"+liveIdle.ID+"/stop-idle", nil, 200, &resp)
	if !resp.Stopped || !idleSess.closed {
		t.Fatalf("stop-idle on idle thread: stopped=%v closed=%v", resp.Stopped, idleSess.closed)
	}
	alice.want("POST", "/api/v1/threads/"+liveIdle.ID+"/stop-idle", nil, 200, &resp)
	if resp.Stopped {
		t.Fatal("stop-idle reported stopped when no process was running")
	}
	alice.want("POST", "/api/v1/threads/"+liveBusy.ID+"/stop-idle", nil, 200, &resp)
	if resp.Stopped || busySess.closed {
		t.Fatalf("stop-idle interrupted busy thread: stopped=%v closed=%v", resp.Stopped, busySess.closed)
	}
}

func TestSidebarArchiveButtonSetting(t *testing.T) {
	s, h, _ := testServer(t)
	alice, _ := person(t, s, h, "alice@example.com", "admin", false)
	bob, _ := person(t, s, h, "bob@example.com", "member", false)

	var st store.Settings
	alice.want("GET", "/api/v1/settings", nil, 200, &st)
	if st.SidebarArchiveButton {
		t.Fatal("default sidebar_archive_button = true, want false")
	}
	alice.want("PUT", "/api/v1/settings", map[string]any{"sidebar_archive_button": true}, 200, &st)
	if !st.SidebarArchiveButton {
		t.Fatal("PUT sidebar_archive_button = false, want true")
	}
	alice.want("GET", "/api/v1/settings", nil, 200, &st)
	if !st.SidebarArchiveButton {
		t.Fatal("GET sidebar_archive_button = false after save, want true")
	}
	// Setting is per-user: bob keeps the default (false).
	var bobSt store.Settings
	bob.want("GET", "/api/v1/settings", nil, 200, &bobSt)
	if bobSt.SidebarArchiveButton {
		t.Fatal("bob sidebar_archive_button = true, want false")
	}
	alice.want("PUT", "/api/v1/settings", map[string]any{"sidebar_archive_button": false}, 200, &st)
	if st.SidebarArchiveButton {
		t.Fatal("PUT sidebar_archive_button=false stayed true")
	}
}
