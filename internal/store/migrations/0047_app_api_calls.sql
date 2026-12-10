-- Every request an app made on one of a person's API keys (Settings → App
-- defaults → API keys for apps), for the usage view; kept 400 days.
CREATE TABLE app_api_calls (
	id            INTEGER PRIMARY KEY,
	user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	at            TEXT    NOT NULL,
	provider      TEXT    NOT NULL,
	model         TEXT    NOT NULL,
	app           TEXT    NOT NULL DEFAULT '',
	background    INTEGER NOT NULL DEFAULT 0,
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0,
	cost_usd      REAL    NOT NULL DEFAULT 0,
	duration_ms   INTEGER NOT NULL DEFAULT 0,
	error         TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX app_api_calls_user_at ON app_api_calls(user_id, provider, at);
