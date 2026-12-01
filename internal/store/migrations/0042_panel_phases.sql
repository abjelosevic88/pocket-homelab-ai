-- The phases of a plan a Refine panel keeps: read from its current version by
-- a model, then tracked (not started, started, done, skipped) with the
-- conversations that work on each and what their agents report back.
CREATE TABLE panel_phases (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  panel_id     TEXT NOT NULL REFERENCES panels(id) ON DELETE CASCADE,
  idx          INTEGER NOT NULL,
  title        TEXT NOT NULL,
  goal         TEXT NOT NULL DEFAULT '',
  done_when    TEXT NOT NULL DEFAULT '',
  steps        TEXT NOT NULL DEFAULT '[]', -- JSON [{text, done, added}]
  status       TEXT NOT NULL DEFAULT 'todo', -- todo | started | done | skipped
  gone         INTEGER NOT NULL DEFAULT 0, -- no longer in the plan, kept for what was done on it
  report       TEXT NOT NULL DEFAULT '{}', -- JSON: the last report an agent sent, until the person takes it or not
  updated_at   TEXT NOT NULL
);
CREATE INDEX panel_phases_panel ON panel_phases(panel_id, idx);

-- The conversations started on (or reporting on) a phase.
CREATE TABLE panel_phase_threads (
  phase_id   INTEGER NOT NULL REFERENCES panel_phases(id) ON DELETE CASCADE,
  panel_id   TEXT NOT NULL REFERENCES panels(id) ON DELETE CASCADE,
  thread_id  TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (phase_id, thread_id)
);
CREATE INDEX panel_phase_threads_thread ON panel_phase_threads(thread_id);

-- Which version the phases were read from, and how that reading went.
CREATE TABLE panel_phase_reads (
  panel_id   TEXT PRIMARY KEY REFERENCES panels(id) ON DELETE CASCADE,
  version_n  INTEGER NOT NULL DEFAULT 0,
  state      TEXT NOT NULL DEFAULT '', -- reading | ready | failed
  error      TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL
);
