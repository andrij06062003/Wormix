package db

import (
	"context"
	"database/sql"
)

// migrateHeroic161 is 2026_11_28_190000_add_wormix_heroic_161: the player's progress in the 1.61.7 client's
// superbosses (heroic missions, app/heroic161.go) today, as JSON {"day", "won", "progress"}.
func migrateHeroic161(ctx context.Context, tx *sql.Tx) error {
	var has int
	if err := tx.QueryRowContext(ctx, `select count(*) from pragma_table_xinfo('wormix_users_battle_info') where name = 'heroic'`).Scan(&has); err != nil {
		return err
	}
	if has > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `alter table "wormix_users_battle_info" add column "heroic" text not null default '{}'`)
	return err
}
