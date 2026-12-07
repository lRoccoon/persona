//go:build !persona_without_cache_monitor && !persona_core_only

package node

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func readLocalOpencode(ctx context.Context, g *localUsageGuard, path string, start, end time.Time) ([]tokenuse.Record, error) {
	if path == "" {
		return nil, nil
	}
	real, allowed := g.resolve(path)
	if !allowed {
		return nil, nil
	}
	f, ok := g.open(real)
	if !ok {
		return nil, nil
	}
	f.Close()
	// SQLite opens companion files by name, so reject links and non-regular files here too.
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if info, err := os.Lstat(real + suffix); err == nil {
			if !info.Mode().IsRegular() {
				return nil, nil
			}
		} else if !os.IsNotExist(err) {
			return nil, nil
		}
	}
	records, err := opencodeAllowedRecords(ctx, real, g, start, end)
	if err != nil {
		// A missing sqlite3 or unreadable schema leaves OpenCode unmetered. Keep SQLite errors local.
		return nil, ctx.Err()
	}
	return records, nil
}

func opencodeAllowedRecords(ctx context.Context, db string, g *localUsageGuard, start, end time.Time) ([]tokenuse.Record, error) {
	startMS, endMS := ceilUnixMilli(start), ceilUnixMilli(end)
	var sessions []struct {
		ID        string `json:"id"`
		Directory string `json:"directory"`
	}
	query := fmt.Sprintf(`SELECT id, coalesce(directory, '') AS directory FROM session
		WHERE id IN (SELECT session_id FROM session_message WHERE time_created >= %d AND time_created < %d
			AND type IN ('assistant', 'compaction')) ORDER BY id`, startMS, endMS)
	if err := querySQLite(ctx, db, query, &sessions); err != nil {
		return nil, err
	}
	var ids []string
	dirs := make(map[string]string)
	for _, s := range sessions {
		if opencodeSessionID(s.ID) && g.allowCwd(s.Directory) {
			ids = append(ids, s.ID)
			dirs[s.ID] = s.Directory
		}
	}
	var records []tokenuse.Record
	// Bound the command-line length. Read the current directory along with each step in case it changed since discovery.
	for batch := range slices.Chunk(ids, 64) {
		var rows []struct {
			opencodeRow
			Directory string `json:"directory"`
		}
		query := fmt.Sprintf(`SELECT steps.*, coalesce(session.directory, '') AS directory FROM (%s
			AND session_id IN ('%s') AND time_created < %d) AS steps
			JOIN session ON session.id = steps.session_id ORDER BY steps.time_created DESC, steps.rowid DESC`,
			opencodeColumns, strings.Join(batch, "', '"), endMS)
		if err := querySQLite(ctx, db, query, &rows); err != nil {
			return nil, err
		}
		for _, id := range batch {
			if !g.allowCwd(dirs[id]) {
				delete(dirs, id)
			}
		}
		for _, r := range rows {
			if dir, ok := dirs[r.Session]; !ok || r.Directory != dir {
				continue
			}
			if rec, ok := r.Record(); ok {
				records = append(records, rec)
				if r.Created < startMS {
					// The first metered row before the window is the only predecessor we need.
					delete(dirs, r.Session)
				}
			}
		}
	}
	slices.Reverse(records)
	return records, nil
}

func ceilUnixMilli(t time.Time) int64 {
	ms := t.UnixMilli()
	if t.Nanosecond()%int(time.Millisecond) != 0 {
		ms++
	}
	return ms
}
