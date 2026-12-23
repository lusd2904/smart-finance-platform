// Package leader implements a MySQL-backed cluster leader lease table using
// database UTC_TIMESTAMP() (immune to host clock skew) and a monotonic fencing
// epoch, enabling safe active-standby failover across hosts with separate Redis.
package leader

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

const ensureTableSQL = `CREATE TABLE IF NOT EXISTS sfp_cluster_leader (
  lock_name     VARCHAR(64)  NOT NULL PRIMARY KEY,
  holder_id     VARCHAR(128) NOT NULL,
  epoch         BIGINT       NOT NULL DEFAULT 1,
  heartbeat_seq BIGINT       NOT NULL DEFAULT 0,
  lease_until   DATETIME     NOT NULL,
  updated_at    DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci COMMENT='单主多备集群主节点租约锁'`

type Lease struct {
	HolderID string
	Epoch    int64
	Held     bool
}

type Locker struct {
	db       *sql.DB
	lockName string
	holderID string
	ttlSec   int
	hasSeq   atomic.Bool
}

func New(db *sql.DB, lockName, holderID string, ttl time.Duration) *Locker {
	sec := int(ttl.Seconds())
	if sec < 5 {
		sec = 5
	}
	return &Locker{
		db:       db,
		lockName: lockName,
		holderID: holderID,
		ttlSec:   sec,
	}
}

// TTL returns the effective clamped lease duration.
func (l *Locker) TTL() time.Duration {
	if l == nil {
		return 0
	}
	return time.Duration(l.ttlSec) * time.Second
}

func (l *Locker) EnsureTable(ctx context.Context) error {
	if l == nil || l.db == nil {
		return nil
	}
	if _, err := l.db.ExecContext(ctx, ensureTableSQL); err != nil {
		return err
	}
	if _, err := l.db.ExecContext(ctx, `ALTER TABLE sfp_cluster_leader ADD COLUMN heartbeat_seq BIGINT NOT NULL DEFAULT 0`); err == nil {
		l.hasSeq.Store(true)
	} else {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "1060") || strings.Contains(msg, "duplicate column") {
			l.hasSeq.Store(true)
		} else {
			var cnt int
			if qerr := l.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = 'sfp_cluster_leader' AND column_name = 'heartbeat_seq'`).Scan(&cnt); qerr == nil && cnt > 0 {
				l.hasSeq.Store(true)
			}
		}
	}
	return nil
}

// TryAcquire atomically acquires or renews the lease if it is absent, expired
// (lease_until <= UTC_TIMESTAMP()), or already actively held by this holderID.
func (l *Locker) TryAcquire(ctx context.Context) (Lease, error) {
	if l == nil || l.db == nil {
		return Lease{}, fmt.Errorf("leader db is nil")
	}
	// 1. 首次建行（已存在时 no-op）
	if _, err := l.db.ExecContext(ctx, `
INSERT IGNORE INTO sfp_cluster_leader (lock_name, holder_id, epoch, lease_until, updated_at)
VALUES (?, ?, 1, DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND), UTC_TIMESTAMP())`,
		l.lockName, l.holderID, l.ttlSec,
	); err != nil {
		return Lease{}, err
	}
	// 2. 仅当仍由本实例持有且未过期时直接续租（防止已过期租约不递增 epoch 自复活）；
	//    拆分单表主键 UPDATE 避免 ON DUPLICATE KEY UPDATE 求值顺序缺陷。
	renewSQL := `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND),
    updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id = ? AND lease_until > UTC_TIMESTAMP()`
	if l.hasSeq.Load() {
		renewSQL = `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND),
    updated_at = UTC_TIMESTAMP(),
    heartbeat_seq = heartbeat_seq + 1
WHERE lock_name = ? AND holder_id = ? AND lease_until > UTC_TIMESTAMP()`
	}
	res, err := l.db.ExecContext(ctx, renewSQL, l.ttlSec, l.lockName, l.holderID)
	if err != nil {
		return Lease{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 3. 否则当旧租约已过期时原子接管（包括自己过期后重抢）并递增 epoch
		if _, err := l.db.ExecContext(ctx, `
UPDATE sfp_cluster_leader
SET epoch = epoch + 1,
    holder_id = ?,
    lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND),
    updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND lease_until <= UTC_TIMESTAMP()`,
			l.holderID, l.ttlSec, l.lockName,
		); err != nil {
			return Lease{}, err
		}
	}
	return l.Inspect(ctx)
}

// Renew extends the lease only if currently owned by this holderID and not expired.
func (l *Locker) Renew(ctx context.Context) (bool, error) {
	if l == nil || l.db == nil {
		return false, fmt.Errorf("leader db is nil")
	}
	query := `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND), updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id = ? AND lease_until > UTC_TIMESTAMP()`
	if l.hasSeq.Load() {
		query = `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND), updated_at = UTC_TIMESTAMP(), heartbeat_seq = heartbeat_seq + 1
WHERE lock_name = ? AND holder_id = ? AND lease_until > UTC_TIMESTAMP()`
	}
	res, err := l.db.ExecContext(ctx, query, l.ttlSec, l.lockName, l.holderID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Release voluntarily expires the lease on graceful shutdown while keeping the
// lock row intact so the fencing epoch remains strictly monotonic across handovers.
func (l *Locker) Release(ctx context.Context) error {
	if l == nil || l.db == nil {
		return nil
	}
	_, err := l.db.ExecContext(ctx, `
UPDATE sfp_cluster_leader
SET lease_until = DATE_SUB(UTC_TIMESTAMP(), INTERVAL 1 SECOND),
    updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id = ?`,
		l.lockName, l.holderID,
	)
	return err
}

// Inspect checks who currently owns the lock and whether it is still valid.
func (l *Locker) Inspect(ctx context.Context) (Lease, error) {
	if l == nil || l.db == nil {
		return Lease{}, fmt.Errorf("leader db is nil")
	}
	var holder string
	var epoch int64
	var valid int
	err := l.db.QueryRowContext(ctx, `
SELECT holder_id, epoch, IF(lease_until > UTC_TIMESTAMP(), 1, 0)
FROM sfp_cluster_leader WHERE lock_name = ?`, l.lockName).Scan(&holder, &epoch, &valid)
	if err == sql.ErrNoRows {
		return Lease{}, nil
	}
	if err != nil {
		return Lease{}, err
	}
	return Lease{
		HolderID: holder,
		Epoch:    epoch,
		Held:     valid == 1 && holder == l.holderID,
	}, nil
}
