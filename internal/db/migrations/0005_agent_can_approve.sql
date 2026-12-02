INSERT INTO settings (key, value)
VALUES ('agent_can_approve', COALESCE((SELECT value FROM settings WHERE key = 'mcp_can_approve'), 'false'))
ON CONFLICT(key) DO NOTHING;

DELETE FROM settings WHERE key = 'mcp_can_approve';
