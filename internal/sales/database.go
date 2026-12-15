package sales

import (
	"bytes"
	"crypto/sha512"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	assets "github.com/Woveln/erp-sales-ordering"
	_ "github.com/mattn/go-sqlite3"
)

func OpenDB(path string) (*sql.DB, error) {
	location, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(location), 0755); err != nil {
		return nil, err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(location)}
	if !strings.HasPrefix(file.Path, "/") {
		file.Path = "/" + file.Path
	}
	db, err := sql.Open("sqlite3", file.String()+"?_busy_timeout=5000&_foreign_keys=on&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	entries, err := assets.Files.ReadDir("migrations")
	if err == nil {
		err = migrate(db, len(entries))
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrate(db *sql.DB, limit int) error {
	entries, err := assets.Files.ReadDir("migrations")
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS _sqlx_migrations (
    version BIGINT PRIMARY KEY,
    description TEXT NOT NULL,
    installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    success BOOLEAN NOT NULL,
    checksum BLOB NOT NULL,
    execution_time BIGINT NOT NULL
)`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT version,success,checksum FROM _sqlx_migrations ORDER BY version`)
	if err != nil {
		return err
	}
	defer rows.Close()
	history := map[int][]byte{}
	for rows.Next() {
		var version int
		var success bool
		var digest []byte
		if err = rows.Scan(&version, &success, &digest); err != nil {
			return err
		}
		if !success || version < 1 || version > limit {
			return fmt.Errorf("迁移历史无效，版本 %d", version)
		}
		history[version] = digest
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for index, entry := range entries[:limit] {
		name := entry.Name()
		prefix, title, _ := strings.Cut(strings.TrimSuffix(name, ".sql"), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil || version != index+1 {
			return fmt.Errorf("迁移序号无效 %s", name)
		}
		data, err := assets.Files.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		digest := sha512.Sum384(data)
		if prior, ok := history[version]; ok {
			if !bytes.Equal(prior, digest[:]) {
				return fmt.Errorf("迁移校验和不匹配 %s", name)
			}
			continue
		}
		started := time.Now()
		if _, err = tx.Exec(string(data)); err != nil {
			return fmt.Errorf("迁移 %s 失败 %w", name, err)
		}
		if _, err = tx.Exec(`INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(?,?,1,?,?)`, version, strings.ReplaceAll(title, "_", " "), digest[:], time.Since(started).Nanoseconds()); err != nil {
			return err
		}
	}
	return tx.Commit()
}
