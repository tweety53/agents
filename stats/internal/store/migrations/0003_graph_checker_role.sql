INSERT INTO role_pairs VALUES
	('graph-checker', 'base', 'opus/flow-medium', 0),
	('graph-checker', 'base', 'sonnet/flow-medium', 1)
ON CONFLICT DO NOTHING;
