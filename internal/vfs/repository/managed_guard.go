package repository

import (
	"context"
	"fmt"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
)

// CheckLegacyAccess rejects direct managed access and, for subtree operations,
// ancestors that could contain managed data. The DB trigger is the authoritative
// second check after races; this guard prevents conversion/blob side effects.
func (r *postgresRepo) CheckLegacyAccess(ctx context.Context, recursive bool, paths ...string) error {
	for _, p := range paths {
		if p == "" {
			continue
		}
		normalized, err := path.Validate(p)
		if err != nil {
			return err
		}
		var denied bool
		err = r.q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_scopes WHERE root_path=$1 OR starts_with($1,root_path||'/') OR ($2 AND ($1='/' OR starts_with(root_path,$1||'/'))))`, normalized, recursive).Scan(&denied)
		if err != nil {
			return err
		}
		if denied {
			return fmt.Errorf("managed namespace requires structured access")
		}
	}
	return nil
}
func (t *postgresTx) CheckLegacyAccess(ctx context.Context, recursive bool, paths ...string) error {
	return (&postgresRepo{q: t.q}).CheckLegacyAccess(ctx, recursive, paths...)
}
