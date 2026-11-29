//go:build unit

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestNativeIPv6DatabaseOwnership(t *testing.T) {
	db := nativeIPv6TestDB(t)
	_, err := db.Exec(`CREATE TABLE proxies(id BIGINT PRIMARY KEY,protocol TEXT,host TEXT,port INT DEFAULT 0,
username TEXT,password TEXT,status TEXT DEFAULT 'active',expires_at TIMESTAMPTZ,backup_proxy_id BIGINT,
fallback_mode TEXT DEFAULT 'none',deleted_at TIMESTAMPTZ);
CREATE TABLE accounts(id BIGINT PRIMARY KEY,proxy_id BIGINT,platform TEXT DEFAULT 'openai',type TEXT DEFAULT 'oauth',parent_account_id BIGINT,deleted_at TIMESTAMPTZ);
INSERT INTO proxies(id,protocol,host) VALUES (1,'ipv6','2001:db8::1'),(2,'ipv6','2001:db8::2'),(3,'http','127.0.0.1'),(4,'ipv6','2001:db8::4');`)
	require.NoError(t, err)
	migration, err := os.ReadFile(filepath.Join("..", "..", "migrations", "369_native_ipv6_ownership.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id) VALUES(1,1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id) VALUES(2,1)`)
	require.ErrorContains(t, err, "another account")
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id,parent_account_id) VALUES(3,1,1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id,type) VALUES(4,2,'apikey')`)
	require.ErrorContains(t, err, "OpenAI OAuth")
	migration, err = os.ReadFile(filepath.Join("..", "..", "migrations", "370_native_ipv6_all_accounts.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	for i, platform := range []string{"openai", "anthropic", "gemini", "antigravity", "grok"} {
		id := 100 + i
		_, err = db.Exec(`INSERT INTO proxies(id,protocol,host) VALUES($1,'ipv6',$2)`, id, fmt.Sprintf("2001:db8::%x", id))
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO accounts(id,proxy_id,platform,type) VALUES($1,$1,$2,'apikey')`, id, platform)
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE accounts SET type='oauth' WHERE id=$1`, id)
		require.NoError(t, err)
	}
	_, err = db.Exec(`UPDATE proxies SET host='2001:db8::5' WHERE id=1`)
	require.ErrorContains(t, err, "immutable")
	_, err = db.Exec(`UPDATE proxies SET deleted_at=NOW() WHERE id=1`)
	require.ErrorContains(t, err, "in use")
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id) VALUES(5,3),(6,3)`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE proxies SET deleted_at=NOW() WHERE id=4`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts(id,proxy_id) VALUES(7,4)`)
	require.ErrorContains(t, err, "unavailable")
	_, err = db.Exec(`INSERT INTO proxies(id,protocol,host) VALUES(8,'ipv6','2001:db8::4')`)
	require.Error(t, err)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO accounts(id,proxy_id) VALUES(9,2)`)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := db.ExecContext(ctx, `INSERT INTO accounts(id,proxy_id) VALUES(10,2)`)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("concurrent bind bypassed uncommitted owner: %v", err)
	case <-time.After(80 * time.Millisecond):
	}
	require.NoError(t, tx.Commit())
	require.ErrorContains(t, <-done, "another account")
}

func nativeIPv6TestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("SCOPED_ADMIN_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL fixture not configured")
	}
	base, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf("native_ipv6_test_%d", time.Now().UnixNano())
	_, err = base.Exec("CREATE SCHEMA " + schema)
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn+" search_path="+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = base.Exec("DROP SCHEMA " + schema + " CASCADE")
		_ = base.Close()
	})
	return db
}
