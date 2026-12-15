package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Snapshot is one reading of the license pool: Desk = InUse − Ours (may be negative
// transiently; consumers clamp).
type Snapshot struct {
	At                       time.Time
	Total, InUse, Ours, Desk int
}

// ActiveLeases counts licenses the farm holds right now, per its own records.
func (s *Store) ActiveLeases(ctx context.Context) (n int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM license_leases WHERE released_at IS NULL`).Scan(&n)
	return
}

func (s *Store) AddSnapshot(ctx context.Context, sn Snapshot) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO license_snapshots(at,total,in_use,ours,desk_estimate) VALUES (clock_timestamp(),$1,$2,$3,$4)
		ON CONFLICT (at) DO NOTHING`, sn.Total, sn.InUse, sn.Ours, sn.Desk)
	return err
}

// RecentSnapshots returns the newest n snapshots, newest first.
func (s *Store) RecentSnapshots(ctx context.Context, n int) ([]Snapshot, error) {
	rows, err := s.pool.Query(ctx, `SELECT at,total,in_use,ours,desk_estimate FROM license_snapshots ORDER BY at DESC LIMIT $1`, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Snapshot, error) {
		var sn Snapshot
		return sn, r.Scan(&sn.At, &sn.Total, &sn.InUse, &sn.Ours, &sn.Desk)
	})
}

// TeamShares returns each team's nominal license share (the fair-share ratios).
func (s *Store) TeamShares(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT team, nominal_licenses FROM team_shares`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, rows.Err()
}
