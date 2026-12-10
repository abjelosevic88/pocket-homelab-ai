-- Shared AI is gone: lending the owner's Claude Code / Codex / agent
-- sign-ins to other people is against Anthropic's (and OpenAI's) terms.
-- Logins that were lent go with it; every person signs in with their own.
DELETE FROM accounts WHERE shared_from IS NOT NULL;
DROP TABLE IF EXISTS ai_share_usage;
DROP TABLE IF EXISTS ai_shares;
ALTER TABLE accounts DROP COLUMN shared_from;
DELETE FROM settings WHERE key LIKE 'ai\_share\_%' ESCAPE '\';
