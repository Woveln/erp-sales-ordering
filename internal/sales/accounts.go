package sales

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type account struct {
	Username     string  `json:"username"`
	Role         string  `json:"role"`
	CustomerID   *int64  `json:"customer_id"`
	CustomerName *string `json:"customer_name"`
	CreatedBy    *string `json:"created_by"`
	CreatedAt    *string `json:"created_at"`
	Builtin      bool    `json:"builtin"`
	Hash         *string `json:"-"`
}

const accountSQL = `SELECT username, role, customer_id, customer_name, created_by, created_at, password_hash FROM accounts`

type scanner interface{ Scan(...any) error }

func scanAccount(row scanner) (account, error) {
	var record account
	err := row.Scan(&record.Username, &record.Role, &record.CustomerID, &record.CustomerName, &record.CreatedBy, &record.CreatedAt, &record.Hash)
	return record, err
}
func (app *App) findAccount(name string) (account, error) {
	record, err := scanAccount(app.DB.QueryRow(accountSQL+` WHERE username=?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return account{}, nil
	}
	return record, err
}
func (app *App) listAccounts(writer http.ResponseWriter, legacy bool) error {
	rows, err := app.DB.Query(accountSQL + ` ORDER BY CASE role WHEN 'admin' THEN 0 WHEN 'review_finance' THEN 1 ELSE 2 END,username`)
	if err != nil {
		return err
	}
	defer rows.Close()
	accounts := []account{{Username: "admin", Role: "admin", Builtin: true}}
	members := []string{}
	for rows.Next() {
		record, err := scanAccount(rows)
		if err != nil {
			return err
		}
		if record.Role == "admin" {
			members = append(members, record.Username)
		}
		if !strings.EqualFold(record.Username, "admin") {
			accounts = append(accounts, record)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if legacy {
		return JSON(writer, 200, members)
	}
	return JSON(writer, 200, Object{"accounts": accounts})
}
func validText(text string, limit int) bool {
	return utf8.RuneCountInString(text) <= limit && strings.IndexFunc(text, unicode.IsControl) < 0
}
func customerHash(password string) (string, error) {
	if size := utf8.RuneCountInString(password); size < 8 || size > 128 {
		return "", Bad("客户登录密码须为 8 到 128 个字符")
	}
	return hashPassword(password)
}
func (app *App) personnel(writer http.ResponseWriter, req *http.Request, user Identity) error {
	legacy := req.URL.Path == "/api/admin/members"
	var input struct {
		Username, Role string
		CustomerID     int64   `json:"customer_id"`
		CustomerName   *string `json:"customer_name"`
		Password       *string
	}
	if legacy && req.Method == "DELETE" || req.Method == "POST" {
		if err := Body(req, &input); err != nil {
			return err
		}
	}
	if err := Permitted(user.Admin); err != nil {
		return err
	}
	if req.Method == "GET" || req.Method == "HEAD" {
		return app.listAccounts(writer, legacy)
	}
	name := strings.TrimSpace(input.Username)
	if req.PathValue("username") != "" {
		name = strings.TrimSpace(req.PathValue("username"))
	}
	old, err := app.findAccount(name)
	if err != nil {
		return err
	}
	if req.Method == "DELETE" {
		if legacy && old.Role != "admin" {
			return NoContent(writer)
		}
		if !legacy && strings.EqualFold(name, "admin") {
			return Bad("内置管理员 admin 不能删除")
		}
		if !legacy && strings.EqualFold(name, user.Username) {
			return Bad("不能删除当前登录账号")
		}
		result, err := app.DB.Exec(`DELETE FROM accounts WHERE username=?`, name)
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count == 0 && !legacy {
			return Missing("账号不存在")
		}
		app.Auth.revoke(name)
		return NoContent(writer)
	}
	if req.PathValue("username") != "" {
		if old.Username == "" {
			return Missing("账号不存在")
		}
		if old.Role != "customer" {
			return Bad("只能重置客户账号的登录密码")
		}
		if input.Password == nil {
			return Bad("请设置客户登录密码")
		}
		hash, err := customerHash(*input.Password)
		if err != nil {
			return err
		}
		if _, err = app.DB.Exec(`UPDATE accounts SET password_hash=? WHERE username=? AND role='customer'`, hash, name); err != nil {
			return err
		}
		app.Auth.revoke(name)
		return NoContent(writer)
	}
	if legacy {
		if old.Role == "admin" {
			return NoContent(writer)
		}
		if old.Username != "" {
			return Conflict("该登录名已存在，请先在人员管理中调整角色")
		}
		input.Role = "admin"
	}
	if name == "" || !validText(name, 200) {
		return Bad("请输入有效的登录名：1 至 200 个字符")
	}
	if strings.EqualFold(name, "admin") {
		return Bad("内置管理员 admin 已存在，无需重复添加")
	}
	if old.Username != "" {
		return Conflict("该登录名已存在")
	}
	var customerID, customerName, hash any
	switch input.Role {
	case "customer":
		if !ValidID(input.CustomerID) {
			return Bad("请选择要绑定登录账号的客户")
		}
		customerID = input.CustomerID
		if input.CustomerName == nil {
			return Bad("请填写客户名称")
		}
		text := strings.TrimSpace(*input.CustomerName)
		if text == "" || !validText(text, 200) {
			return Bad("请输入有效的客户名称：1 至 200 个字符")
		}
		customerName = text
		if input.Password == nil {
			return Bad("请设置客户登录密码")
		}
		hash, err = customerHash(*input.Password)
		if err != nil {
			return err
		}
	case "admin", "review_finance":
	default:
		return Bad("人员角色无效")
	}
	result, err := app.DB.Exec(`INSERT OR IGNORE INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by) VALUES(?,?,?,?,?,?,?)`, name, input.Role, customerID, customerName, hash, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), user.Username)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		if existing, err := app.findAccount(name); err != nil {
			return err
		} else if existing.Username != "" {
			return Conflict("该登录名已存在")
		}
		return Conflict("该客户已绑定其他登录账号")
	}
	if legacy {
		return NoContent(writer)
	}
	created, err := app.findAccount(name)
	if err != nil {
		return err
	}
	return JSON(writer, 201, Object{"account": created})
}
