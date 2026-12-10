package store

import (
	"context"
	"time"
)

// APITime is how app_api_calls.at is written: fixed width, so text order is
// time order (RFC3339Nano drops trailing zeros and is not).
const APITime = "2006-01-02T15:04:05.000000Z"

// APICall is one app request on a person's API key (app_api_calls).
type APICall struct {
	At         string  `json:"at"`
	Provider   string  `json:"provider"`
	Model      string  `json:"model"`
	App        string  `json:"app"`
	Background bool    `json:"background"`
	Input      int64   `json:"input_tokens"`
	Output     int64   `json:"output_tokens"`
	Cached     int64   `json:"cached_tokens"`
	CostUSD    float64 `json:"cost_usd"`
	DurationMS int64   `json:"duration_ms"`
	Error      string  `json:"error,omitempty"`
}

// AddAPICall records one request and drops what is older than 400 days.
func (s *Store) AddAPICall(ctx context.Context, userID int64, c APICall) error {
	if c.At == "" {
		c.At = time.Now().UTC().Format(APITime)
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_api_calls (user_id, at, provider, model, app, background, input_tokens, output_tokens, cached_tokens, cost_usd, duration_ms, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, c.At, c.Provider, c.Model, c.App, c.Background, c.Input, c.Output, c.Cached, c.CostUSD, c.DurationMS, c.Error)
	if err != nil {
		return err
	}
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM app_api_calls WHERE user_id = ? AND at < ?`, userID, time.Now().UTC().Add(-400*24*time.Hour).Format(APITime))
	return nil
}

// APIUsageRow is a total over some requests (one app, one day, one model…).
type APIUsageRow struct {
	Key       string  `json:"key"`
	Requests  int     `json:"requests"`
	Failed    int     `json:"failed"`
	Automatic int     `json:"automatic"`
	Input     int64   `json:"input_tokens"`
	Output    int64   `json:"output_tokens"`
	CostUSD   float64 `json:"cost_usd"`
}

// APIUsage totals one person's requests on one provider's key since a time,
// grouped by what ("app", "day", "model").
func (s *Store) APIUsage(ctx context.Context, userID int64, provider string, since time.Time, by string) ([]APIUsageRow, error) {
	col := map[string]string{"app": "app", "day": "substr(at, 1, 10)", "model": "model"}[by]
	if col == "" {
		col = "''"
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+col+` AS k, COUNT(*), SUM(error <> ''), SUM(background), SUM(input_tokens + cached_tokens), SUM(output_tokens), SUM(cost_usd)
		FROM app_api_calls WHERE user_id = ? AND provider = ? AND at >= ? GROUP BY k ORDER BY `+map[bool]string{true: "k", false: "SUM(cost_usd) DESC, COUNT(*) DESC"}[by == "day"],
		userID, provider, since.UTC().Format(APITime))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIUsageRow{}
	for rows.Next() {
		var r APIUsageRow
		if err := rows.Scan(&r.Key, &r.Requests, &r.Failed, &r.Automatic, &r.Input, &r.Output, &r.CostUSD); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecentAPICalls: the newest requests on one provider's key.
func (s *Store) RecentAPICalls(ctx context.Context, userID int64, provider string, limit int) ([]APICall, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT at, provider, model, app, background, input_tokens, output_tokens, cached_tokens, cost_usd, duration_ms, error
		FROM app_api_calls WHERE user_id = ? AND provider = ? ORDER BY at DESC, id DESC LIMIT ?`, userID, provider, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APICall{}
	for rows.Next() {
		var c APICall
		if err := rows.Scan(&c.At, &c.Provider, &c.Model, &c.App, &c.Background, &c.Input, &c.Output, &c.Cached, &c.CostUSD, &c.DurationMS, &c.Error); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// APISpentSince: what one provider's key cost (list price) since a time.
func (s *Store) APISpentSince(ctx context.Context, userID int64, provider string, since string) (float64, error) {
	var v float64
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_usd), 0) FROM app_api_calls WHERE user_id = ? AND provider = ? AND at >= ?`, userID, provider, since).Scan(&v)
	return v, err
}
