-- What else a plan's phase carries (JSON): the phases it waits for, the issue
-- it was filed as in Pocket Projects, and the automatic run's check on it.
ALTER TABLE panel_phases ADD COLUMN extra TEXT NOT NULL DEFAULT '{}';
