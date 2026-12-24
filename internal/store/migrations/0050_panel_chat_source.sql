-- Panel participant conversations that the person continued directly (or starred)
-- become "panel-chat" so they appear in the thread list, "Running now", live SSE
-- updates, and tabs while keeping their "Part of a panel" link via source_ref.
UPDATE threads
SET source = 'panel-chat'
WHERE source = 'panel'
  AND (
    pinned = 1
    OR EXISTS (
      SELECT 1
      FROM panels p
      JOIN items i ON i.thread_id = threads.id
      WHERE p.id = threads.source_ref
        AND p.finished_at != ''
        AND i.kind = 'user'
        AND julianday(i.created_at) > julianday(p.finished_at)
        AND i.body NOT LIKE 'The person who started the panel writes to you about the text, in the panel''s chat.%'
    )
    OR EXISTS (
      SELECT 1
      FROM panels p
      WHERE p.id = threads.source_ref
        AND p.status != 'running'
        AND threads.status IN ('running', 'waiting')
    )
  );
