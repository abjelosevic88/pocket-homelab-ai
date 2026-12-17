-- What a UI test run says about itself: the JSON of its "pocket-result:" line
-- (null = the run printed none).
ALTER TABLE deploys ADD COLUMN result TEXT;
