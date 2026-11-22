// Package leader implements a MySQL-backed cluster leader lease table using
// database UTC_TIMESTAMP() (immune to host clock skew) and a monotonic fencing
// epoch, enabling safe active-standby failover across hosts with separate Redis.
package leader

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const ensureTableSQL = `CREATE TABLE IF NOT EXISTS sfp_cluster_leader (
  lock_name   VARCHAR(64)  NOT NULL PRIMARY KEY,
  holder_id   VARCHAR(128) NOT NULL,
  epoch       BIGINT       NOT NULL DEFAULT 1,
  lease_until DATETIME     NOT NULL,
  updated_at  DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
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
}

func New(db *sql.DB, lockName, holderID string, ttl time.Duration) *Locker {
	sec := int(ttl.Seconds())
	if sec < 5 {
		sec = 15
	}
	return &Locker{
		db:       db,
		lockName: lockName,
		holderID: holderID,
		ttlSec:   sec,
	}
}

func (l *Locker) EnsureTable(ctx context.Context) error {
	if l == nil || l.db == nil {
		return nil
	}
	_, err := l.db.ExecContext(ctx, ensureTableSQL)
	return err
}

// TryAcquire atomically acquires or renews the lease if it is absent, expired
// (lease_until <= UTC_TIMESTAMP()), or already held by this holderID.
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
	// 2. 若已由本实例持有则直接续租；拆分两条单表主键 UPDATE 避免 ON DUPLICATE KEY UPDATE
	//    中 lease_until 先被覆盖为未来时间导致后续 holder_id 判定永远失效的求值顺序缺陷。
	res, err := l.db.ExecContext(ctx, `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND),
    updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id = ?`,
		l.ttlSec, l.lockName, l.holderID,
	)
	if err != nil {
		return Lease{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 3. 否则仅当旧租约已过期时原子接管并递增 epoch
		if _, err := l.db.ExecContext(ctx, `
UPDATE sfp_cluster_leader
SET epoch = epoch + 1,
    holder_id = ?,
    lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND),
    updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id <> ? AND lease_until <= UTC_TIMESTAMP()`,
			l.holderID, l.ttlSec, l.lockName, l.holderID,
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
	res, err := l.db.ExecContext(ctx, `
UPDATE sfp_cluster_leader
SET lease_until = DATE_ADD(UTC_TIMESTAMP(), INTERVAL ? SECOND), updated_at = UTC_TIMESTAMP()
WHERE lock_name = ? AND holder_id = ? AND lease_until > UTC_TIMESTAMP()`,
		l.ttlSec, l.lockName, l.holderID,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Release voluntarily gives up the lease on graceful shutdown.
func (l *Locker) Release(ctx context.Context) error {
	if l == nil || l.db == nil {
		return nil
	}
	_, err := l.db.ExecContext(ctx, `
DELETE FROM sfp_cluster_leader WHERE lock_name = ? AND holder_id = ?`,
		l.lockName, l.holderID,
	)
	return err
}

// Inspect checks who currently owns the lock and whether it is still valid.
func (l *Locker) Inspect(ctx context.Context) (Lease, error) {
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
