package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type accountSupplierRepository struct{ db *sql.DB }

func NewAccountSupplierRepository(db *sql.DB) service.AccountSupplierRepository {
	return &accountSupplierRepository{db: db}
}

const accountSupplierSelect = `SELECT s.id,s.revision,s.config,s.key_cipher,s.proxy_cipher,s.wallet_key,s.enabled,s.max_concurrency,w.budget_limit FROM account_suppliers s JOIN account_procurement_wallets w ON w.wallet_key=s.wallet_key`

func scanAccountSupplier(row interface{ Scan(...any) error }) (*service.AccountSupplier, error) {
	var out service.AccountSupplier
	var raw []byte
	var id, revision int64
	var enabled bool
	var concurrency int
	if err := row.Scan(&id, &revision, &raw, &out.KeyCipher, &out.ProxyCipher, &out.WalletKey, &enabled, &concurrency, &out.BudgetLimit); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, service.ErrProcurementNotFound
		}
		return nil, err
	}
	limit := out.BudgetLimit
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out.ID, out.Revision, out.Enabled, out.MaxConcurrency, out.BudgetLimit = id, revision, enabled, concurrency, limit
	out.HasKey, out.HasProxy = out.KeyCipher != "", out.ProxyCipher != ""
	return &out, nil
}

func (r *accountSupplierRepository) List(ctx context.Context) ([]service.AccountSupplier, error) {
	rows, err := r.db.QueryContext(ctx, accountSupplierSelect+` ORDER BY s.id LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]service.AccountSupplier, 0)
	for rows.Next() {
		item, err := scanAccountSupplier(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

func (r *accountSupplierRepository) Get(ctx context.Context, id int64) (*service.AccountSupplier, error) {
	return scanAccountSupplier(r.db.QueryRowContext(ctx, accountSupplierSelect+` WHERE s.id=$1`, id))
}

func (r *accountSupplierRepository) Save(ctx context.Context, channel *service.AccountSupplier) error {
	raw, err := json.Marshal(channel)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Wallet precedes channel; all aliases use one budget ceiling.
	_, err = tx.ExecContext(ctx, `INSERT INTO account_procurement_wallets(wallet_key,budget_limit) VALUES($1,$2) ON CONFLICT(wallet_key) DO UPDATE SET budget_limit=EXCLUDED.budget_limit`, channel.WalletKey, channel.BudgetLimit.String())
	if err != nil {
		return err
	}
	if channel.ID == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO account_suppliers(config,key_cipher,proxy_cipher,wallet_key,enabled,max_concurrency) VALUES($1,$2,$3,$4,$5,$6) RETURNING id,revision`, raw, channel.KeyCipher, channel.ProxyCipher, channel.WalletKey, channel.Enabled, channel.MaxConcurrency).Scan(&channel.ID, &channel.Revision)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE account_suppliers SET config=$1,key_cipher=$2,proxy_cipher=$3,wallet_key=$4,enabled=$5,max_concurrency=$6,revision=revision+1,updated_at=NOW() WHERE id=$7 AND revision=$8 RETURNING revision`, raw, channel.KeyCipher, channel.ProxyCipher, channel.WalletKey, channel.Enabled, channel.MaxConcurrency, channel.ID, channel.Revision).Scan(&channel.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return service.ErrProcurementConflict
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
