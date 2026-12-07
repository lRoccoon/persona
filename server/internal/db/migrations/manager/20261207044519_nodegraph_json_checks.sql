-- The NodeGraph JSON columns (20261206100000_nodegraph_l0.sql) get the shape or the opaque note that
-- scripts/ci/migration_enum_check.py asks of every JSON column (docs/plans/plan-typed-core.md, step P9).
--
-- nodes.labels is a map of strings: server/internal/db/nodegraph.go marshals the node's non-nil Labels map, and an
-- endpoint node is inserted with {}. NOT VALID enforces inserts and updates without scanning existing rows.
ALTER TABLE nodes
    DROP CONSTRAINT IF EXISTS nodes_labels_shape,
    ADD CONSTRAINT nodes_labels_shape
        CHECK (jsonb_typeof(labels) = 'object') NOT VALID;

-- connections.meta is a nodegraphwire.OpaqueJSON stored verbatim, like nodes.meta (an empty one is written as {}).
COMMENT ON COLUMN connections.meta IS 'opaque: the payload of the connection''s owner; the graph stores it without reading it';
