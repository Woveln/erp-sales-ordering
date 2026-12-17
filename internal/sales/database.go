package sales

import (
	"bytes"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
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
	db, err := sql.Open("sqlite3", file.String()+"?_busy_timeout=5000&_foreign_keys=on&_txlock=immediate&_synchronous=FULL")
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

const legacyNativeDetail0026ChecksumHex = "1f6dfd1a2d4c4fb9ad1cbe9d1cd96f0f2b9ed4c9469219545285cef2da8171b52ad7f3d6c2659d1b5dd406a420d0f67d"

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
		if version == 26 && hex.EncodeToString(digest) == legacyNativeDetail0026ChecksumHex {
			return fmt.Errorf("检测到旧分支 0026_contract_native_detail 冲突迁移来源，禁止直接叠加，请执行显式分支迁移")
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

// MigrateLegacyNativeDetailDB explicitly converts a database created on the
// conflicting legacy remove-4637 branch (0026_contract_native_detail) onto the
// canonical PR #89 sequential migration lineage (0026..0029). Already-linked
// orders are preserved untouched; any unlinked in-flight legacy records are
// frozen as sticky read-only claims so manual review is mandatory.
func MigrateLegacyNativeDetailDB(path string) error {
	location, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(location)}
	if !strings.HasPrefix(file.Path, "/") {
		file.Path = "/" + file.Path
	}
	db, err := sql.Open("sqlite3", file.String()+"?_busy_timeout=5000&_foreign_keys=on&_txlock=immediate&_synchronous=FULL")
	if err != nil {
		return err
	}
	defer db.Close()

	entries, err := assets.Files.ReadDir("migrations")
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var maxVersion int
	if err = tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM _sqlx_migrations`).Scan(&maxVersion); err != nil {
		return fmt.Errorf("无法读取迁移历史：%w", err)
	}
	if maxVersion != 26 {
		return fmt.Errorf("仅支持从冲突的旧 0026_contract_native_detail 基线显式转换，当前最高迁移版本为 %d", maxVersion)
	}
	var checksum []byte
	var success bool
	if err = tx.QueryRow(`SELECT success, checksum FROM _sqlx_migrations WHERE version=26`).Scan(&success, &checksum); err != nil {
		return fmt.Errorf("缺少版本 26 迁移记录：%w", err)
	}
	if !success || hex.EncodeToString(checksum) != legacyNativeDetail0026ChecksumHex {
		return fmt.Errorf("版本 26 校验和与旧分支 0026_contract_native_detail 不符，拒绝显式转换")
	}
	var hasNativeCol bool
	colRows, err := tx.Query(`PRAGMA table_info(contract_exports)`)
	if err != nil {
		return err
	}
	for colRows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err = colRows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			colRows.Close()
			return err
		}
		if name == "native_detail" {
			hasNativeCol = true
		}
	}
	if err = colRows.Err(); err != nil {
		colRows.Close()
		return err
	}
	colRows.Close()
	if !hasNativeCol {
		return fmt.Errorf("未检测到 contract_exports.native_detail 列，来源库结构不匹配")
	}

	if _, err = tx.Exec(`DELETE FROM _sqlx_migrations WHERE version=26`); err != nil {
		return err
	}
	for index := 25; index < len(entries); index++ {
		entry := entries[index]
		name := entry.Name()
		prefix, title, _ := strings.Cut(strings.TrimSuffix(name, ".sql"), "_")
		version, convErr := strconv.Atoi(prefix)
		if convErr != nil || version != index+1 {
			return fmt.Errorf("迁移序号无效 %s", name)
		}
		data, readErr := assets.Files.ReadFile("migrations/" + name)
		if readErr != nil {
			return readErr
		}
		digest := sha512.Sum384(data)
		started := time.Now()
		if _, execErr := tx.Exec(string(data)); execErr != nil {
			return fmt.Errorf("显式迁移应用 %s 失败 %w", name, execErr)
		}
		if _, insErr := tx.Exec(`INSERT INTO _sqlx_migrations(version,description,success,checksum,execution_time) VALUES(?,?,1,?,?)`,
			version, strings.ReplaceAll(title, "_", " "), digest[:], time.Since(started).Nanoseconds()); insErr != nil {
			return insErr
		}
	}

	nowText := Timestamp()
	inFlightRows, err := tx.Query(`
		SELECT o.id, o.return_revision, o.number, o.customer_id, COALESCE(e.submitted_payload, ''), COALESCE(e.native_detail, '')
		FROM orders o
		JOIN contract_exports e ON e.order_id = o.id
		WHERE e.zhibang_id IS NULL
		  AND (e.submitted_payload IS NOT NULL OR e.native_detail IS NOT NULL OR e.zhibang_number IS NOT NULL)
	`)
	if err != nil {
		return err
	}
	type legacyInFlight struct {
		orderID, number, payload, nativeDetail string
		returnRev, customerID                  int64
	}
	var pending []legacyInFlight
	for inFlightRows.Next() {
		var item legacyInFlight
		if err = inFlightRows.Scan(&item.orderID, &item.returnRev, &item.number, &item.customerID, &item.payload, &item.nativeDetail); err != nil {
			inFlightRows.Close()
			return err
		}
		pending = append(pending, item)
	}
	if err = inFlightRows.Err(); err != nil {
		inFlightRows.Close()
		return err
	}
	inFlightRows.Close()

	frozenCount := int64(0)
	for _, item := range pending {
		payloadDigest := contractSHA256Hex([]byte(item.payload))
		if _, err = tx.Exec(`INSERT OR IGNORE INTO contract_claims(
			order_id,return_revision,instance,contract_number,customer_id,zhibang_customer_id,
			payload_digest,mapping_version,stage,send_attempt,detail_attempt,detail_plan_revision,detail_status,
			protocol_version,add_evidence,observation,conflict_reason,conflict_detail,sticky,operator,revision,created_at,updated_at)
			VALUES(?,?,'legacy-native-0026',?,?,'',?,'legacy-0026','conflict',1,0,0,'blocked',0,'unknown','legacy','legacy_native_detail_unproven','来自旧分支 0026_contract_native_detail 的未关联在途记录，无法证明 unread，已冻结为只读人工核对',1,'migration',1,?,?)`,
			item.orderID, item.returnRev, item.number, item.customerID, payloadDigest, nowText, nowText); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO contract_claim_history(order_id,revision,stage,reason,observed_ord,actor,created_at) VALUES(?,1,'conflict','legacy_native_detail_unproven','','migration',?)`,
			item.orderID, nowText); err != nil {
			return err
		}
		frozenCount++
	}

	if _, err = tx.Exec(`INSERT INTO migration_provenance_log(source_branch,source_version,source_checksum_hex,target_version,frozen_orders,migrated_at) VALUES(?,?,?,?,?,?)`,
		"remove-4637-legacy-0026", 26, legacyNativeDetail0026ChecksumHex, len(entries), frozenCount, nowText); err != nil {
		return err
	}
	return tx.Commit()
}
