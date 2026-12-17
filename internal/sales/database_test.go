package sales

import (
	"context"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpgradeAndReopen(test *testing.T) {
	path := filepath.Join(test.TempDir(), "旧库 #1.sqlite")
	old, err := sql.Open("sqlite3", path)
	if err != nil {
		test.Fatal(err)
	}
	defer old.Close()
	if err = migrate(old, 16); err != nil {
		test.Fatal(err)
	}
	if _, err = old.Exec(`INSERT INTO admin_members(username) VALUES('reviewer')`); err != nil {
		test.Fatal(err)
	}
	old.Close()
	for range 2 {
		db, err := OpenDB(path)
		if err != nil {
			test.Fatal(err)
		}
		var count int
		if err = db.QueryRow(`SELECT count(*) FROM _sqlx_migrations WHERE success=1 AND length(checksum)=48`).Scan(&count); err != nil || count != 32 {
			test.Fatal(count, err)
		}
		if err = db.QueryRow(`SELECT count(*) FROM accounts WHERE username='reviewer' AND role='admin'`).Scan(&count); err != nil || count != 1 {
			test.Fatal(count, err)
		}
		db.Close()
	}
	for _, statement := range []string{`UPDATE _sqlx_migrations SET success=0 WHERE version=2`, `UPDATE _sqlx_migrations SET success=1,checksum=x'00' WHERE version=2`, `UPDATE _sqlx_migrations SET version=33 WHERE version=2`} {
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			test.Fatal(err)
		}
		if _, err = db.Exec(statement); err != nil {
			test.Fatal(err)
		}
		db.Close()
		if bad, err := OpenDB(path); err == nil {
			bad.Close()
			test.Fatal("错误历史未拒绝")
		}
	}

	legacyPath := filepath.Join(test.TempDir(), "legacy-native-0026.sqlite")
	legacyDB, err := sql.Open("sqlite3", legacyPath)
	if err != nil {
		test.Fatal(err)
	}
	if err = migrate(legacyDB, 25); err != nil {
		legacyDB.Close()
		test.Fatal(err)
	}
	legacyChecksum, err := hex.DecodeString(legacyNativeDetail0026ChecksumHex)
	if err != nil {
		legacyDB.Close()
		test.Fatal(err)
	}
	if _, err = legacyDB.Exec(`ALTER TABLE contract_exports ADD COLUMN native_detail TEXT`); err != nil {
		legacyDB.Close()
		test.Fatal(err)
	}
	if _, err = legacyDB.Exec(`INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(26,'contract native detail',1,?,1)`, legacyChecksum); err != nil {
		legacyDB.Close()
		test.Fatal(err)
	}
	legacyDB.Close()
	if bad, err := OpenDB(legacyPath); err == nil {
		bad.Close()
		test.Fatal("旧分支 0026_contract_native_detail 未被来源识别拒绝")
	} else if !strings.Contains(err.Error(), "0026_contract_native_detail") {
		test.Fatalf("期望冲突来源报错，实际：%v", err)
	}
}

func TestBundledSQLiteRuntimeContract(test *testing.T) {
	db, err := OpenDB(filepath.Join(test.TempDir(), "runtime.sqlite"))
	if err != nil {
		test.Fatal(err)
	}
	defer db.Close()
	if db.Stats().MaxOpenConnections != 10 {
		test.Fatalf("最大连接数=%d，期望 10", db.Stats().MaxOpenConnections)
	}
	var version string
	if err = db.QueryRow("SELECT sqlite_version()").Scan(&version); err != nil || version != "3.55.0" {
		test.Fatalf("内置 SQLite 版本=%q err=%v，期望 3.55.0", version, err)
	}
	var threadSafe int
	if err = db.QueryRow("SELECT sqlite_compileoption_used('THREADSAFE=1')").Scan(&threadSafe); err != nil || threadSafe != 1 {
		test.Fatalf("SQLite 编译选项 THREADSAFE=1=%d err=%v", threadSafe, err)
	}
	var jsonValid, extracted int
	if err = db.QueryRow(`SELECT json_valid('{"a":1}'), json_extract('{"a":1}','$.a')`).Scan(&jsonValid, &extracted); err != nil || jsonValid != 1 || extracted != 1 {
		test.Fatalf("SQLite JSON=%d/%d err=%v", jsonValid, extracted, err)
	}
	var foreignKeys, busyTimeout int
	if err = db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		test.Fatalf("foreign_keys=%d err=%v", foreignKeys, err)
	}
	if err = db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil || busyTimeout != 5000 {
		test.Fatalf("busy_timeout=%d err=%v", busyTimeout, err)
	}
	if _, err = db.Exec(`INSERT INTO order_events(order_id,actor,action,created_at) VALUES('missing','test','approved','2026-01-01T00:00:00+08:00')`); err == nil {
		test.Fatal("外键未拒绝孤立订单事件")
	}

	rollback, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		test.Fatal(err)
	}
	if _, err = rollback.Exec(`INSERT INTO system_settings(key,value,updated_at) VALUES('rollback','1','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}
	if err = rollback.Rollback(); err != nil {
		test.Fatal(err)
	}
	var remaining int
	if err = db.QueryRow("SELECT count(*) FROM system_settings WHERE key='rollback'").Scan(&remaining); err != nil || remaining != 0 {
		test.Fatalf("回滚后留下 %d 条记录，err=%v", remaining, err)
	}

	first, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		test.Fatal(err)
	}
	if _, err = first.Exec(`INSERT INTO system_settings(key,value,updated_at) VALUES('lock-first','1','2026-01-01T00:00:00+08:00')`); err != nil {
		test.Fatal(err)
	}
	secondDone := make(chan error, 1)
	go func() {
		second, beginErr := db.BeginTx(context.Background(), nil)
		if beginErr == nil {
			_, beginErr = second.Exec(`INSERT INTO system_settings(key,value,updated_at) VALUES('lock-second','1','2026-01-01T00:00:00+08:00')`)
			if beginErr == nil {
				beginErr = second.Commit()
			} else {
				_ = second.Rollback()
			}
		}
		secondDone <- beginErr
	}()
	select {
	case err := <-secondDone:
		test.Fatalf("并发写事务未等待立即事务锁：%v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err = first.Commit(); err != nil {
		test.Fatal(err)
	}
	select {
	case err := <-secondDone:
		if err != nil {
			test.Fatalf("释放锁后并发写事务失败：%v", err)
		}
	case <-time.After(6 * time.Second):
		test.Fatal("释放锁后并发写事务未在 busy_timeout 内完成")
	}
	var lockedRows int
	if err = db.QueryRow("SELECT count(*) FROM system_settings WHERE key IN ('lock-first','lock-second')").Scan(&lockedRows); err != nil || lockedRows != 2 {
		test.Fatalf("锁竞争后记录数=%d err=%v", lockedRows, err)
	}
}
