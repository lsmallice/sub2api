package repository

import (
	"context"
	"database/sql"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/proxy"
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
	p, err := r.client.Proxy.Query().Where(proxy.ProtocolEQ(nativeipv6.Scheme), proxy.HostEQ(address)).Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, service.ErrProxyNotFound
	}
	if err != nil {
		return nil, err
	}
	return proxyEntityToService(p)
}

func ProvideManagedAccountRepository(client *dbent.Client, db *sql.DB, cache service.SchedulerCache, encryptor service.SecretEncryptor) service.AccountRepository {
	return EnableManagedAccountProxyEncryption(NewAccountRepository(client, db, cache), encryptor)
}
