-- A panel another Pocket app prepared for the person (an issue put to a panel
-- from Pocket Projects): the start sheet opens filled in with it, they change
-- the question and the participants, and starting it makes the panel with the
-- same id, so the app finds it again.
CREATE TABLE panel_drafts (
  id         TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  app        TEXT NOT NULL DEFAULT '',
  kind       TEXT NOT NULL DEFAULT '',
  title      TEXT NOT NULL DEFAULT '',
  question   TEXT NOT NULL DEFAULT '',
  material   TEXT NOT NULL DEFAULT '',
  cwd        TEXT NOT NULL DEFAULT '',
  host_id    INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
);
CREATE INDEX panel_drafts_user ON panel_drafts(user_id, created_at);
