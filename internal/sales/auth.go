package sales

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

func hashPassword(password string) (string, error) {
	if utf8.RuneCountInString(password) < 8 || len(password) > 512 {
		return "", Bad("密码须至少 8 个字符且不超过 512 字节")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	digest := argon2.IDKey([]byte(password), salt, 2, 19456, 1, 32)
	return "$argon2id$v=19$m=19456,t=2,p=1$" + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(digest), nil
}

func checkPassword(hash string, password *string) error {
	invalid := Bad("本地管理员密码哈希格式无效")
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" {
		return invalid
	}
	if parts[1] != "argon2id" {
		return Bad("本地管理员密码哈希须为 Argon2id")
	}
	var memory, iterations uint32
	var parallel uint8
	count, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallel)
	if parts[2] != "v=19" || err != nil || count != 3 || parallel == 0 || memory < 8*uint32(parallel) || iterations == 0 {
		return invalid
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return invalid
	}
	digest, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(digest) < 10 || len(digest) > 64 {
		return invalid
	}
	if password != nil && subtle.ConstantTimeCompare(digest, argon2.IDKey([]byte(*password), salt, iterations, memory, parallel, uint32(len(digest)))) != 1 {
		return Fail(401, "账号或密码错误")
	}
	return nil
}

func (app *App) Public(user Identity) Object {
	staff := user.Staff()
	local := user.Admin && user.Token == ""
	live := app.Mode == "zhibang"
	demo := app.Mode == "demo"
	role, provider := "staff", "zhibang"
	switch {
	case user.Admin:
		role = "admin"
	case user.ReviewFinance:
		role = "review_finance"
	case !staff:
		role = "customer"
	}
	var customer any
	if !staff {
		customer = user.CustomerID
		provider = "customer"
	} else if local {
		provider = "local"
	}
	configured := live && app.Settings["ZHIBANG_CONTRACT_WRITE"] != ""
	if service, ok := app.Contract.(interface{ Enabled() bool }); ok {
		configured = live && service.Enabled()
	}
	result := Object{"username": user.Username, "role": role, "provider": provider, "customer_id": customer, "can_view_rebates": user.Finance(), "staff": staff, "can_open_order": demo || !local, "can_manage_rules": user.Admin, "can_manage_personnel": user.Admin, "can_manage_settings": user.Admin && live, "contract_submission_required": !demo, "contract_write_configured": configured, "can_use_manual_terms": staff, "can_lookup_contract": staff && user.Token != "" && live && app.Settings["ZHIBANG_CONTRACT_LIST_FIELDS"] != "", "can_submit_contract": staff && user.Token != "" && configured}
	if staff {
		normal, gift := "正常", "赠送"
		if app.Contract != nil {
			n, g := app.Contract.BusinessTypes()
			if strings.TrimSpace(n) != "" {
				normal = strings.TrimSpace(n)
			}
			if strings.TrimSpace(g) != "" {
				gift = strings.TrimSpace(g)
			}
		}
		result["normal_business_type"] = normal
		result["gift_business_type"] = gift
	}
	return result
}

var uuidPattern = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func sessionID(req *http.Request) string {
	for _, cookie := range req.Cookies() {
		if cookie.Name == "sales_session" && uuidPattern.MatchString(cookie.Value) {
			return strings.ToLower(cookie.Value)
		}
	}
	return ""
}
func (auth *Auth) revoke(username string) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	for id, entry := range auth.sessions {
		if strings.EqualFold(username, entry.user.Username) {
			delete(auth.sessions, id)
		}
	}
}
func (auth *Auth) change(writer http.ResponseWriter, req *http.Request, user *Identity) {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	delete(auth.sessions, sessionID(req))
	value, age := "", 0
	if user != nil {
		for id, entry := range auth.sessions {
			if time.Now().After(entry.expires) {
				delete(auth.sessions, id)
			}
		}
		value, age = UUID(), 28800
		auth.sessions[value] = session{user: *user, expires: time.Now().Add(8 * time.Hour)}
	}
	cookie := fmt.Sprintf("sales_session=%s; Path=/; HttpOnly; SameSite=Strict; Max-Age=%d", value, age)
	if auth.secure {
		cookie += "; Secure"
	}
	writer.Header().Set("Set-Cookie", cookie)
}
func (app *App) roles(user Identity) (Identity, error) {
	if user.Token != "" && user.Staff() {
		account, err := app.findAccount(user.Username)
		if err != nil {
			return user, err
		}
		user.Admin = account.Role == "admin"
		user.ReviewFinance = account.Role == "review_finance"
	}
	return user, nil
}
func (app *App) authenticate(req *http.Request) (Identity, error) {
	id := sessionID(req)
	if id == "" {
		return Identity{}, Fail(401, "请登录")
	}
	app.Auth.mu.Lock()
	entry := app.Auth.sessions[id]
	app.Auth.mu.Unlock()
	if !entry.expires.After(time.Now()) {
		return Identity{}, Fail(401, "登录已过期，请重新登录")
	}
	return app.roles(entry.user)
}
func (auth *Auth) limit() error {
	auth.mu.Lock()
	defer auth.mu.Unlock()
	now := time.Now()
	for len(auth.attempts) > 0 && now.Sub(auth.attempts[0]) >= time.Minute {
		auth.attempts = auth.attempts[1:]
	}
	if len(auth.attempts) >= 30 {
		return Fail(429, "登录请求过多，请稍后再试")
	}
	auth.attempts = append(auth.attempts, now)
	return nil
}
func (app *App) login(writer http.ResponseWriter, req *http.Request, _ Identity) error {
	var input struct{ Username, Password string }
	if err := Body(req, &input); err != nil {
		return err
	}
	name := strings.TrimSpace(input.Username)
	if name == "" || len(name) > 200 || input.Password == "" || len(input.Password) > 512 {
		return Bad("请输入有效的账号和密码")
	}
	if err := app.Auth.limit(); err != nil {
		return err
	}
	user := Identity{Username: name}
	hash := app.Auth.hash
	if strings.EqualFold(name, "admin") {
		user.Username = "admin"
		user.Admin = true
	} else {
		account, err := app.findAccount(name)
		if err != nil {
			return err
		}
		if account.Role == "customer" {
			if account.Hash == nil {
				return Bad("该账号尚未设置登录密码")
			}
			hash = *account.Hash
			user.Username = account.Username
			user.CustomerID = *account.CustomerID
		} else {
			if app.Mode != "zhibang" {
				return Fail(503, "请配置智邦档案接口或启动演示模式")
			}
			user.Token, err = app.Catalog.Login(req.Context(), name, input.Password)
			if err != nil {
				return err
			}
			user, err = app.roles(user)
			if err != nil {
				return err
			}
		}
	}
	if user.Token == "" && checkPassword(hash, &input.Password) != nil {
		return Fail(401, "账号或密码错误")
	}
	app.Auth.change(writer, req, &user)
	return JSON(writer, 200, app.Public(user))
}

func (app *App) protect(pattern string, handler Handler) http.HandlerFunc {
	return func(writer http.ResponseWriter, req *http.Request) {
		manualShippingRequest := pattern == "GET /api/orders/{id}/shipping-address" || pattern == "PUT /api/orders/{id}/shipping-address"
		started := time.Now()
		responseStatus := http.StatusOK
		result := "ok"
		errorCode := ""
		if manualShippingRequest {
			defer func() {
				data := Object{
					"order_id":   req.PathValue("id"),
					"method":     req.Method,
					"status":     responseStatus,
					"result":     result,
					"elapsed_ms": time.Since(started).Milliseconds(),
				}
				if errorCode != "" {
					data["error_code"] = errorCode
				}
				Audit("shipping.manual_request", data)
			}()
		}
		writer.Header().Set("Cache-Control", "no-store")
		var user Identity
		var err error
		site := req.Header.Get("Sec-Fetch-Site")
		if req.Method != "HEAD" && req.Method != "GET" && site != "" && site != "same-origin" && site != "none" {
			err = Fail(403, "拒绝跨站请求")
		}
		if err == nil && pattern != "GET /api/health" && pattern != "POST /api/auth/login" && pattern != "POST /api/auth/logout" {
			user, err = app.authenticate(req)
			if err != nil && strings.HasPrefix(pattern, "GET /manual") {
				writer.WriteHeader(403)
				return
			}
		}
		if err == nil {
			err = extractQuery(req)
		}
		if err == nil {
			err = handler(writer, req, user)
		}
		if err == nil {
			return
		}
		result = "rejected"
		var rejected *extractionError
		if errors.As(err, &rejected) {
			responseStatus, errorCode = rejected.Status, "invalid_request"
			writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
			writer.WriteHeader(rejected.Status)
			writer.Write([]byte(rejected.Message))
			return
		}
		var failure *APIError
		if !errors.As(err, &failure) {
			failure = Fail(500, "数据库操作失败")
			errorCode = "internal_error"
		} else if failure.Code != "" {
			errorCode = failure.Code
		} else {
			switch failure.Status {
			case http.StatusUnauthorized:
				errorCode = "unauthenticated"
			case http.StatusForbidden:
				errorCode = "permission_denied"
			case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
				errorCode = "invalid_request"
			case http.StatusNotFound:
				errorCode = "order_not_found"
			case http.StatusConflict:
				errorCode = "state_conflict"
			case http.StatusBadGateway:
				errorCode = "bridge_error"
			case http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				errorCode = "bridge_unavailable"
			default:
				errorCode = fmt.Sprintf("http_%d", failure.Status)
			}
		}
		responseStatus = failure.Status
		if failure.Status == 401 && pattern != "POST /api/auth/login" {
			app.Auth.mu.Lock()
			delete(app.Auth.sessions, sessionID(req))
			app.Auth.mu.Unlock()
		}
		JSON(writer, failure.Status, failure)
	}
}

func registerAuth(app *App, routes Routes) {
	routes["GET /api/health"] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		return JSON(writer, 200, Object{"status": "ok"})
	}
	routes["POST /api/auth/login"] = app.login
	routes["GET /api/auth/session"] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		return JSON(writer, 200, app.Public(user))
	}
	routes["POST /api/auth/logout"] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		app.Auth.change(writer, req, nil)
		return NoContent(writer)
	}
	for _, pattern := range []string{"GET /api/personnel/accounts", "POST /api/personnel/accounts", "DELETE /api/personnel/accounts/{username}", "POST /api/personnel/accounts/{username}/password", "GET /api/admin/members", "POST /api/admin/members", "DELETE /api/admin/members"} {
		routes[pattern] = app.personnel
	}
}
