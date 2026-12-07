package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type dbExec interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// NodeGraphStore reads and writes the L0 nodes, connections, and signal tables.
type NodeGraphStore struct {
	pool *guardedPool
}

// NodeGraph returns a store backed by the unified L0 nodegraph tables.
func (d *DB) NodeGraph() *NodeGraphStore {
	if d == nil {
		return nil
	}
	return &NodeGraphStore{pool: d.pool}
}

func defaultGraphConnID(src nodegraphwire.NodeID, kind nodegraphwire.ConnectionKind, dst nodegraphwire.NodeID) nodegraphwire.ConnectionID {
	return nodegraphwire.ConnectionID(src.String() + "|" + string(kind) + "|" + dst.String())
}

func normalizeNodeForIndex(node nodegraphwire.Node, now time.Time) nodegraphwire.Node {
	if node.Kind == "" {
		node.Kind = node.ID.Kind
	}
	if node.State == "" {
		node.State = nodegraphwire.NodeState("active")
	}
	if node.Labels == nil {
		node.Labels = map[string]string{}
	}
	if node.CreatedAt.IsZero() {
		node.CreatedAt = now
	}
	if node.UpdatedAt.IsZero() {
		node.UpdatedAt = now
	}
	return node
}

const graphNodeColumns = "node_id, kind, scope, entity_id, state, labels, meta, revision, created_at, updated_at"
const graphEdgeColumns = "id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, epoch, expires_at, created_at, updated_at"

func graphSystemTime() time.Time { return time.Now().UTC() }

func optionalGraphTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	v := t
	return &v
}

func scanGraphNodeRow(row pgx.Row) (nodegraphwire.Node, bool, error) {
	var nodeIDRaw, kindRaw, scopeRaw, entityRaw, stateRaw string
	var revision int64
	var labelsJSON []byte
	var meta []byte
	var createdAt, updatedAt time.Time
	err := row.Scan(&nodeIDRaw, &kindRaw, &scopeRaw, &entityRaw, &stateRaw, &labelsJSON, &meta, &revision, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nodegraphwire.Node{}, false, nil
	}
	if err != nil {
		return nodegraphwire.Node{}, false, err
	}
	parsedID, err := nodegraphwire.ParseNodeID(nodeIDRaw)
	if err != nil {
		parsedID = nodegraphwire.NewNodeID(nodegraphwire.NodeKind(kindRaw), nodegraphwire.ScopeID(scopeRaw), nodegraphwire.EntityID(entityRaw))
	}
	labels := map[string]string{}
	if len(labelsJSON) > 0 {
		if err := json.Unmarshal(labelsJSON, &labels); err != nil {
			return nodegraphwire.Node{}, false, fmt.Errorf("decode node labels: %w", err)
		}
	}
	return nodegraphwire.Node{
		ID:        parsedID,
		Kind:      nodegraphwire.NodeKind(kindRaw),
		State:     nodegraphwire.NodeState(stateRaw),
		Labels:    labels,
		Meta:      nodegraphwire.OpaqueJSON(meta),
		Revision:  revision,
		CreatedAt: createdAt.UTC(),
		UpdatedAt: updatedAt.UTC(),
	}, true, nil
}

func scanGraphConnRow(row pgx.Row) (nodegraphwire.Connection, bool, error) {
	var idRaw, srcRaw, dstRaw, kindRaw, sourceRaw string
	var permsRaw []string
	var locked bool
	var metaJSON []byte
	var rev, epoch int64
	var expiresAt *time.Time
	var createdAt, updatedAt time.Time
	err := row.Scan(&idRaw, &srcRaw, &dstRaw, &kindRaw, &permsRaw, &sourceRaw, &locked, &metaJSON, &rev, &epoch, &expiresAt, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nodegraphwire.Connection{}, false, nil
	}
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	srcID, err := nodegraphwire.ParseNodeID(srcRaw)
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	dstID, err := nodegraphwire.ParseNodeID(dstRaw)
	if err != nil {
		return nodegraphwire.Connection{}, false, err
	}
	perms := make([]nodegraphwire.Perm, 0, len(permsRaw))
	for _, p := range permsRaw {
		perms = append(perms, nodegraphwire.Perm(p))
	}
	var meta nodegraphwire.OpaqueJSON
	if len(metaJSON) > 0 && string(metaJSON) != "{}" {
		meta = append(nodegraphwire.OpaqueJSON(nil), metaJSON...)
	}
	var exp time.Time
	if expiresAt != nil {
		exp = expiresAt.UTC()
	}
	return nodegraphwire.Connection{
		ID:        nodegraphwire.ConnectionID(idRaw),
		Src:       srcID,
		Dst:       dstID,
		Kind:      nodegraphwire.ConnectionKind(kindRaw),
		Perms:     perms,
		Source:    nodegraphwire.EdgeSource(sourceRaw),
		Locked:    locked,
		Meta:      meta,
		Revision:  rev,
		Epoch:     epoch,
		ExpiresAt: exp,
		CreatedAt: createdAt.UTC(),
		UpdatedAt: updatedAt.UTC(),
	}, true, nil
}

func ensureGraphNodeEndpointTx(ctx context.Context, exec dbExec, id nodegraphwire.NodeID, now time.Time) error {
	if id.IsZero() {
		return fmt.Errorf("nodegraph: endpoint node id is required")
	}
	_, err := exec.Exec(ctx, `INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'active', '{}'::jsonb, $5, $5)
		ON CONFLICT (node_id) DO NOTHING`,
		id.String(), string(id.Kind), string(id.Scope), string(id.Entity), now)
	return err
}

func upsertGraphNodeTx(ctx context.Context, exec dbExec, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	return upsertGraphNodeAt(ctx, exec, node, graphSystemTime())
}

func upsertGraphNodeAt(ctx context.Context, exec dbExec, node nodegraphwire.Node, now time.Time) (nodegraphwire.Node, error) {
	if err := nodegraphwire.CheckNode(node); err != nil {
		return nodegraphwire.Node{}, err
	}
	norm := normalizeNodeForIndex(node, now)
	labelsJSON, err := json.Marshal(norm.Labels)
	if err != nil {
		return nodegraphwire.Node{}, err
	}
	saved, _, err := scanGraphNodeRow(exec.QueryRow(ctx, `INSERT INTO nodes
		(node_id, kind, scope, entity_id, state, labels, created_at, updated_at, meta)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (node_id) DO UPDATE SET
			kind = EXCLUDED.kind,
			scope = EXCLUDED.scope,
			entity_id = EXCLUDED.entity_id,
			state = EXCLUDED.state,
			labels = EXCLUDED.labels,
			meta = EXCLUDED.meta,
			revision = nodes.revision + 1,
			updated_at = EXCLUDED.updated_at
		RETURNING `+graphNodeColumns,
		norm.ID.String(), string(norm.Kind), string(norm.ID.Scope), string(norm.ID.Entity),
		string(norm.State), labelsJSON, norm.CreatedAt, norm.UpdatedAt, []byte(norm.Meta)))
	return saved, err
}

func putGraphConnectionTx(ctx context.Context, exec dbExec, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	return putGraphConnectionAt(ctx, exec, conn, graphSystemTime())
}

func putGraphConnectionAt(ctx context.Context, exec dbExec, conn nodegraphwire.Connection, now time.Time) (nodegraphwire.Connection, error) {
	if err := nodegraphwire.CheckConnection(conn); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if conn.Epoch < 0 {
		return nodegraphwire.Connection{}, fmt.Errorf("%w: negative edge epoch", nodegraphwire.ErrFenced)
	}
	if err := ensureGraphNodeEndpointTx(ctx, exec, conn.Src, now); err != nil {
		return nodegraphwire.Connection{}, err
	}
	if err := ensureGraphNodeEndpointTx(ctx, exec, conn.Dst, now); err != nil {
		return nodegraphwire.Connection{}, err
	}

	prev, existed, err := scanGraphConnRow(exec.QueryRow(ctx,
		`SELECT `+graphEdgeColumns+` FROM connections WHERE src_node_id = $1 AND dst_node_id = $2 AND kind = $3 FOR UPDATE`,
		conn.Src.String(), conn.Dst.String(), string(conn.Kind)))
	if err != nil {
		return nodegraphwire.Connection{}, err
	}

	id := conn.ID
	rev := max(1, conn.Revision)
	epoch := conn.Epoch
	createdAt := conn.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := conn.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	if existed {
		switch {
		case epoch == 0:
			epoch = prev.Epoch
		case epoch < prev.Epoch:
			return nodegraphwire.Connection{}, fmt.Errorf("%w: connection %s epoch %d is behind %d", nodegraphwire.ErrFenced, prev.ID, epoch, prev.Epoch)
		}
		rev = prev.Revision + 1
		if !prev.CreatedAt.IsZero() {
			createdAt = prev.CreatedAt
		}
		if id == "" {
			id = prev.ID
		} else if id != prev.ID {
			// An explicit ID replacement retires the old ID and any grant hops referencing it.
			if _, err := exec.Exec(ctx, `DELETE FROM connections WHERE id = $1`, string(prev.ID)); err != nil {
				return nodegraphwire.Connection{}, err
			}
			existed = false
		}
	} else if id == "" {
		id = defaultGraphConnID(conn.Src, conn.Kind, conn.Dst)
	}

	srcKind := conn.Source
	if srcKind == "" {
		srcKind = nodegraphwire.EdgeSource("runtime")
	}
	perms := make([]string, len(conn.Perms))
	for i, p := range conn.Perms {
		perms[i] = string(p)
	}
	meta := []byte(conn.Meta)
	if len(meta) == 0 {
		meta = []byte(`{}`)
	}

	if existed {
		saved, _, err := scanGraphConnRow(exec.QueryRow(ctx, `UPDATE connections SET
			perms = $2,
			source = $3,
			locked = $4,
			meta = $5,
			revision = $6,
			epoch = $7,
			expires_at = $8,
			updated_at = $9
		WHERE id = $1
		RETURNING `+graphEdgeColumns,
			string(id), perms, string(srcKind), conn.Locked, meta, rev, epoch, optionalGraphTime(conn.ExpiresAt), updatedAt))
		return saved, err
	}

	saved, _, err := scanGraphConnRow(exec.QueryRow(ctx, `INSERT INTO connections
		(id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at, epoch, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING `+graphEdgeColumns,
		string(id), conn.Src.String(), conn.Dst.String(), string(conn.Kind),
		perms, string(srcKind), conn.Locked, meta, rev, createdAt, updatedAt, epoch, optionalGraphTime(conn.ExpiresAt)))
	return saved, err
}

func deleteGraphConnectionsTx(ctx context.Context, exec dbExec, filter nodegraphwire.ConnFilter) error {
	var srcStr, dstStr string
	if filter.Src != nil {
		srcStr = filter.Src.String()
	}
	if filter.Dst != nil {
		dstStr = filter.Dst.String()
	}
	_, err := exec.Exec(ctx, `DELETE FROM connections
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR src_node_id = $2)
		  AND ($3 = '' OR dst_node_id = $3)
		  AND ($4::bigint <= 0 OR epoch >= $4)`,
		string(filter.Kind), srcStr, dstStr, filter.MinEpoch)
	return err
}

// GetGraphNode reads one node by its canonical NodeID from the nodes index.
func (s *NodeGraphStore) GetGraphNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	if id.IsZero() {
		return nil, nil
	}
	n, ok, err := scanGraphNodeRow(s.pool.QueryRow(ctx, `SELECT `+graphNodeColumns+` FROM nodes WHERE node_id = $1`, id.String()))
	if err != nil || !ok {
		return nil, err
	}
	return &n, nil
}

// ListGraphNodes queries nodes matching filter from the nodes index.
func (s *NodeGraphStore) ListGraphNodes(ctx context.Context, filter nodegraphwire.NodeFilter) ([]nodegraphwire.Node, error) {
	var labelsFilter []byte
	if len(filter.Labels) > 0 {
		var err error
		labelsFilter, err = json.Marshal(filter.Labels)
		if err != nil {
			return nil, err
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+graphNodeColumns+`
		FROM nodes
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR scope = $2)
		  AND ($3::jsonb IS NULL OR labels @> $3::jsonb)
		ORDER BY node_id`,
		string(filter.Kind), string(filter.Scope), labelsFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nodegraphwire.Node
	for rows.Next() {
		n, ok, err := scanGraphNodeRow(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// ListGraphConnections queries connections matching filter from the connections index.
func (s *NodeGraphStore) ListGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	var srcStr, dstStr string
	if filter.Src != nil {
		srcStr = filter.Src.String()
	}
	if filter.Dst != nil {
		dstStr = filter.Dst.String()
	}
	rows, err := s.pool.Query(ctx, `SELECT `+graphEdgeColumns+`
		FROM connections
		WHERE ($1 = '' OR kind = $1)
		  AND ($2 = '' OR src_node_id = $2)
		  AND ($3 = '' OR dst_node_id = $3)
		  AND ($4::boolean OR expires_at IS NULL OR expires_at > now())
		  AND ($5::bigint <= 0 OR epoch >= $5)
		ORDER BY id`,
		string(filter.Kind), srcStr, dstStr, filter.IncludeExpired, filter.MinEpoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nodegraphwire.Connection
	for rows.Next() {
		c, ok, err := scanGraphConnRow(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// UpsertGraphNode inserts or updates a node in the nodes index.
func (s *NodeGraphStore) UpsertGraphNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	return upsertGraphNodeTx(ctx, s.pool, node)
}

// PutGraphConnection atomically upserts endpoint nodes and the connection in one SQL transaction.
func (s *NodeGraphStore) PutGraphConnection(ctx context.Context, conn nodegraphwire.Connection) (nodegraphwire.Connection, error) {
	var saved nodegraphwire.Connection
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		saved, err = putGraphConnectionTx(ctx, tx, conn)
		return err
	})
	return saved, err
}

// RemoveGraphConnection deletes one connection by ID.
func (s *NodeGraphStore) RemoveGraphConnection(ctx context.Context, id nodegraphwire.ConnectionID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM connections WHERE id = $1`, string(id))
	return err
}

// RemoveGraphConnections deletes all connections matching filter.
func (s *NodeGraphStore) RemoveGraphConnections(ctx context.Context, filter nodegraphwire.ConnFilter) error {
	return deleteGraphConnectionsTx(ctx, s.pool, filter)
}

// GraphGrantEdges reads the connections of one authority chain from a single snapshot.
func (s *NodeGraphStore) GraphGrantEdges(ctx context.Context, ids []nodegraphwire.ConnectionID) ([]nodegraphwire.Connection, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+graphEdgeColumns+` FROM connections WHERE id = ANY($1::text[])`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (nodegraphwire.Connection, error) {
		edge, _, err := scanGraphConnRow(row)
		return edge, err
	})
}
