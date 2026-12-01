-- Phase B: per-node labels for runtime scope routing. Empty array
-- preserves Phase A behaviour (label-less nodes receive only
-- fleet-wide runtimes — runtimes.scope = '{}'). Operators add
-- labels via the admin SPA node detail page; the FleetPusher's
-- runtime push filter intersects nodes.labels with runtimes.scope
-- to decide whether to push a given runtime to a given node.
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS labels TEXT[] NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS idx_nodes_labels ON nodes USING GIN (labels);
