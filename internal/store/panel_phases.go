package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// PanelPhase is one phase of a plan a Refine panel keeps: read from the plan
// by a model, then tracked by the person and the agents that work on it.
type PanelPhase struct {
	ID       int64       `json:"id"`
	PanelID  string      `json:"-"`
	Idx      int         `json:"idx"`
	Title    string      `json:"title"`
	Goal     string      `json:"goal"`
	DoneWhen string      `json:"done_when"`
	Steps    []PhaseStep `json:"steps"`
	Status   string      `json:"status"` // todo | started | done | skipped
	Gone     bool        `json:"gone"`   // no longer in the plan; kept for what was done on it
	Report   PhaseReport `json:"report"`
	Updated  string      `json:"updated_at"`
}

// PhaseStep is one piece of work in a phase. Added: the person or a report
// added it (it is kept when the phases are read again from a new version).
type PhaseStep struct {
	Text  string `json:"text"`
	Done  bool   `json:"done"`
	Added bool   `json:"added,omitempty"`
}

// PhaseReport is what an agent said about its phase, waiting for the person
// to take it (State "" = there is none).
type PhaseReport struct {
	State   string `json:"state,omitempty"` // done | partly | blocked
	Summary string `json:"summary,omitempty"`
	// DoneSteps: the steps it says are done, by their text (numbers move when the
	// phases are read again from a new version; the words stay findable).
	DoneSteps []string `json:"done_steps,omitempty"`
	StepsDone []int    `json:"steps_done,omitempty"` // reports from 0.135: 1-based numbers
	Left      []string `json:"left,omitempty"`
	ThreadID  string   `json:"thread_id,omitempty"`
	At        string   `json:"at,omitempty"`
}

// PhaseRead is which version a panel's phases were read from.
type PhaseRead struct {
	PanelID  string `json:"-"`
	VersionN int    `json:"version_n"`
	State    string `json:"state"` // reading | ready | failed
	Error    string `json:"error,omitempty"`
	Updated  string `json:"updated_at"`
}

const phaseCols = `id, panel_id, idx, title, goal, done_when, steps, status, gone, report, updated_at`

func scanPhase(sc interface{ Scan(...any) error }) (*PanelPhase, error) {
	var ph PanelPhase
	var steps, report string
	if err := sc.Scan(&ph.ID, &ph.PanelID, &ph.Idx, &ph.Title, &ph.Goal, &ph.DoneWhen, &steps, &ph.Status, &ph.Gone, &report, &ph.Updated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(steps), &ph.Steps)
	if ph.Steps == nil {
		ph.Steps = []PhaseStep{}
	}
	_ = json.Unmarshal([]byte(report), &ph.Report)
	return &ph, nil
}

// PanelPhases lists a panel's phases in order (those gone from the plan last).
func (s *Store) PanelPhases(ctx context.Context, panelID string) ([]*PanelPhase, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+phaseCols+` FROM panel_phases WHERE panel_id = ? ORDER BY gone, idx, id`, panelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PanelPhase{}
	for rows.Next() {
		ph, err := scanPhase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ph)
	}
	return out, rows.Err()
}

// PanelPhase is one phase of a panel (ErrNotFound when it is not that panel's).
func (s *Store) PanelPhase(ctx context.Context, panelID string, id int64) (*PanelPhase, error) {
	ph, err := scanPhase(s.DB.QueryRowContext(ctx, `SELECT `+phaseCols+` FROM panel_phases WHERE id = ? AND panel_id = ?`, id, panelID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return ph, err
}

// SavePanelPhase writes a phase (a new one when its ID is 0).
func (s *Store) SavePanelPhase(ctx context.Context, ph *PanelPhase) error {
	return savePhase(ctx, s.DB, ph)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func savePhase(ctx context.Context, db execer, ph *PanelPhase) error {
	if ph.Steps == nil {
		ph.Steps = []PhaseStep{}
	}
	steps, _ := json.Marshal(ph.Steps)
	report, _ := json.Marshal(ph.Report)
	ph.Updated = Now()
	if ph.Status == "" {
		ph.Status = "todo"
	}
	if ph.ID == 0 {
		res, err := db.ExecContext(ctx, `INSERT INTO panel_phases (panel_id, idx, title, goal, done_when, steps, status, gone, report, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			ph.PanelID, ph.Idx, ph.Title, ph.Goal, ph.DoneWhen, string(steps), ph.Status, ph.Gone, string(report), ph.Updated)
		if err != nil {
			return err
		}
		ph.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := db.ExecContext(ctx, `UPDATE panel_phases SET idx = ?, title = ?, goal = ?, done_when = ?, steps = ?, status = ?, gone = ?, report = ?, updated_at = ? WHERE id = ? AND panel_id = ?`,
		ph.Idx, ph.Title, ph.Goal, ph.DoneWhen, string(steps), ph.Status, ph.Gone, string(report), ph.Updated, ph.ID, ph.PanelID)
	return err
}

// ReplacePanelPhases makes list a panel's phases in one go: phases with an
// ID are updated, the others added, and those of the panel not in list
// deleted (with their conversation links).
func (s *Store) ReplacePanelPhases(ctx context.Context, panelID string, list []*PanelPhase) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	keep := map[int64]bool{}
	for _, ph := range list {
		ph.PanelID = panelID
		if err := savePhase(ctx, tx, ph); err != nil {
			return err
		}
		keep[ph.ID] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM panel_phases WHERE panel_id = ?`, panelID)
	if err != nil {
		return err
	}
	var drop []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && !keep[id] {
			drop = append(drop, id)
		}
	}
	rows.Close()
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM panel_phase_threads WHERE phase_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM panel_phases WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PanelPhaseRead is how a panel's phases were last read (nil = never).
func (s *Store) PanelPhaseRead(ctx context.Context, panelID string) (*PhaseRead, error) {
	var r PhaseRead
	err := s.DB.QueryRowContext(ctx, `SELECT panel_id, version_n, state, error, updated_at FROM panel_phase_reads WHERE panel_id = ?`, panelID).
		Scan(&r.PanelID, &r.VersionN, &r.State, &r.Error, &r.Updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) SetPanelPhaseRead(ctx context.Context, r *PhaseRead) error {
	r.Updated = Now()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO panel_phase_reads (panel_id, version_n, state, error, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT(panel_id) DO UPDATE SET version_n = excluded.version_n, state = excluded.state, error = excluded.error, updated_at = excluded.updated_at`,
		r.PanelID, r.VersionN, r.State, r.Error, r.Updated)
	return err
}

// LinkPhaseThread ties a conversation to a phase it works on.
func (s *Store) LinkPhaseThread(ctx context.Context, panelID string, phaseID int64, threadID string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO panel_phase_threads (phase_id, panel_id, thread_id, created_at) VALUES (?,?,?,?)`, phaseID, panelID, threadID, Now())
	return err
}

// PanelPhaseThreads is the conversations of a panel's phases, by phase, oldest first.
func (s *Store) PanelPhaseThreads(ctx context.Context, panelID string) (map[int64][]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT phase_id, thread_id FROM panel_phase_threads WHERE panel_id = ? ORDER BY created_at, rowid`, panelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var tid string
		if err := rows.Scan(&id, &tid); err != nil {
			return nil, err
		}
		out[id] = append(out[id], tid)
	}
	return out, rows.Err()
}

// PhaseOfThread is the panel and phase a conversation works on (the latest
// it was tied to); ErrNotFound when none.
func (s *Store) PhaseOfThread(ctx context.Context, threadID string) (panelID string, phaseID int64, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT panel_id, phase_id FROM panel_phase_threads WHERE thread_id = ? ORDER BY created_at DESC LIMIT 1`, threadID).Scan(&panelID, &phaseID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}
