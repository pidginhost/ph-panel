-- Restoring the seed is intentionally a no-op: the historical password
-- hash was a security liability, and the install flow now creates the
-- operator user explicitly. Reverting this migration leaves the
-- deployment without the seeded admin, which is the desired end state.
SELECT 1;
