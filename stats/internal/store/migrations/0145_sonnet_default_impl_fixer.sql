-- 0145_sonnet_default_impl_fixer.sql: promote sonnet/flow-low to position 0
-- (the default/fallback base pair) for implementer, fixer, and visual-verifier
-- when present in base, keeping every other base pair's relative order.
WITH ranked AS (
    SELECT role, tier, pair,
           row_number() OVER (
               PARTITION BY role, tier
               ORDER BY (pair <> 'sonnet/flow-low'), position, pair
           ) - 1 AS new_pos
    FROM role_pairs
    WHERE tier = 'base'
      AND role IN ('implementer', 'fixer', 'visual-verifier')
)
UPDATE role_pairs rp
SET position = r.new_pos
FROM ranked r
WHERE rp.role = r.role
  AND rp.tier = r.tier
  AND rp.pair = r.pair
  AND rp.position <> r.new_pos;
