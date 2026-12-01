-- The item a prepared panel is about (an issue in Pocket Projects): the
-- conversations started from the panel belong to it too.
ALTER TABLE panel_drafts ADD COLUMN link TEXT NOT NULL DEFAULT '';
