-- A shared conversation is read-only for the people it is shared with: the
-- agent runs on the owner's sign-in, and the providers' terms do not let an
-- account be made available to anyone else. Shares saved as "chat" become "view".
UPDATE thread_shares SET role = 'view' WHERE role <> 'view';
