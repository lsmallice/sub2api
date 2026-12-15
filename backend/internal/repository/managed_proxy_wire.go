package repository

import (
	"context"
	"database/sql"
	"fmt"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func ProvideManagedProxyRepository(client *dbent.Client, db *sql.DB, encryptor service.SecretEncryptor, settings service.SettingRepository) service.ProxyRepository {
	raw := newProxyRepositoryWithSQL(client, db)
	base := service.WrapEncryptedManagedProxyRepository(raw, encryptor)
	cfg := nativeipv6.ConfigFromEnv()
	var manager *nativeipv6.Manager
	var err error
	if cfg.Prefix != "" || cfg.Interface != "" || cfg.StateDir != "" {
		manager, err = nativeipv6.Open(cfg, nil)
	}
	return service.WrapNativeIPv6Repository(base, raw, manager, err, settings)
}

func (r *proxyRepository) FindNativeIPv6Proxy(ctx context.Context, address string) (*service.Proxy, error) {
	proxies, err := queryProxyRows(ctx, clientFromContext(ctx, r.client),
		`SELECT `+proxyColumns+` FROM proxies WHERE deleted_at IS NULL AND subsite_id IS NULL AND protocol = $1 AND host = $2 LIMIT 2`,
		nativeipv6.Scheme, address)
	if err != nil {
		return nil, err
	}
	switch len(proxies) {
	case 0:
		return nil, service.ErrProxyNotFound
	case 1:
		return &proxies[0], nil
	default:
		return nil, fmt.Errorf("multiple live proxies for native IPv6 address")
	}
}

func ProvideManagedAccountRepository(client *dbent.Client, db *sql.DB, cache service.SchedulerCache, encryptor service.SecretEncryptor) service.AccountRepository {
	return EnableManagedAccountProxyEncryption(NewAccountRepository(client, db, cache), encryptor)
}
