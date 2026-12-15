package sales

import (
	"database/sql"
	"path/filepath"
	"testing"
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
		if err = db.QueryRow(`SELECT count(*) FROM _sqlx_migrations WHERE success=1 AND length(checksum)=48`).Scan(&count); err != nil || count != 24 {
			test.Fatal(count, err)
		}
		if err = db.QueryRow(`SELECT count(*) FROM accounts WHERE username='reviewer' AND role='admin'`).Scan(&count); err != nil || count != 1 {
			test.Fatal(count, err)
		}
		db.Close()
	}
	for _, statement := range []string{`UPDATE _sqlx_migrations SET success=0 WHERE version=2`, `UPDATE _sqlx_migrations SET success=1,checksum=x'00' WHERE version=2`, `UPDATE _sqlx_migrations SET version=25 WHERE version=2`} {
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
}
