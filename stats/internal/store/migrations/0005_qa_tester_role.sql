INSERT INTO role_pairs VALUES
	('qa-tester', 'base', 'opus/flow-medium', 0),
	('qa-tester', 'base', 'sonnet/flow-medium', 1)
ON CONFLICT DO NOTHING;
