-- The four Antigravity pairs follow every judged role's own base pairs.
INSERT INTO role_pairs (role, tier, pair, position)
SELECT r.role, 'base', a.pair, r.top + a.n
FROM (
	SELECT role, COALESCE(MAX(position) FILTER (WHERE tier = 'base'), -1) AS top
	FROM role_pairs
	WHERE role NOT IN ('decider', 'pair-judge')
	GROUP BY role
) r
CROSS JOIN (VALUES ('agy/flash_lite', 1), ('agy/flash', 2), ('agy/pro', 3), ('agy/inherit', 4)) AS a(pair, n)
WHERE NOT EXISTS (SELECT 1 FROM role_pairs p WHERE p.role = r.role AND p.pair = a.pair);
