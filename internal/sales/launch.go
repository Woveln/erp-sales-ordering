package sales

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	assets "github.com/Woveln/erp-sales-ordering"
	"golang.org/x/term"
)

const help = `原点销售开单

用法：sales-go [启动参数]

  --mode demo|zhibang          档案模式
  --port 端口                  本机端口，默认 3000
  --bind 地址                  监听地址，默认 127.0.0.1。内网 HTTP 直连可用 0.0.0.0
  --data-root 目录             应用数据目录，包含 data/sales.sqlite
  --db-path 路径               指定 SQLite 文件，与 --data-root 二选一
  --web-dist 目录              前端文件目录，默认 web/dist
  --catalog-fields 路径        智邦字段映射 JSON，默认使用包内的原点映射
  --zhibang-url 地址           智邦默认地址，管理员网页保存后优先使用网页设置
  --admin-password-file 路径   从文件首行读取管理员密码，- 表示标准输入
  --insecure-http              HTTP 访问时关闭 Cookie 的 Secure 要求
  --version                    显示构建版本
  -h, --help                   显示帮助

智邦模式在交互终端隐藏输入管理员密码。无人值守可使用密码文件或既有的密码哈希配置。`

type launch map[string]string

func parse(args []string) (launch, error) {
	options := launch{}
	for len(args) > 0 {
		flag := args[0]
		args = args[1:]
		switch flag {
		case "--help", "-h":
			return nil, nil
		case "--insecure-http":
			options[flag] = "1"
			continue
		case "--mode", "--bind", "--port", "--data-root", "--db-path", "--web-dist", "--catalog-fields", "--zhibang-url", "--admin-password-file":
		default:
			return nil, fmt.Errorf("未知参数：%s。请运行 sales-go --help", flag)
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("参数 %s 缺少值", flag)
		}
		value := args[0]
		args = args[1:]
		switch flag {
		case "--mode":
			if value != "demo" && value != "zhibang" {
				return nil, errors.New("--mode 只接受 demo 或 zhibang")
			}
		case "--port":
			if _, err := strconv.ParseUint(value, 10, 16); err != nil {
				return nil, errors.New("端口格式无效")
			}
		case "--bind":
			if net.ParseIP(value) == nil {
				return nil, errors.New("监听地址须为 IP，例如 127.0.0.1 或 0.0.0.0")
			}
		}
		options[flag] = value
	}
	if _, ok := options["--data-root"]; ok {
		if _, ok := options["--db-path"]; ok {
			return nil, errors.New("--data-root 和 --db-path 只能指定一个")
		}
		options["--db-path"] = filepath.Join(options["--data-root"], "data", "sales.sqlite")
	}
	return options, nil
}

func (options launch) value(flag, name, fallback string) string {
	if value, ok := options[flag]; ok {
		return value
	}
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

func firstLine(reader io.Reader, missing string) (string, error) {
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err == io.EOF && line == "" {
		return "", errors.New(missing)
	}
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), nil
}

func (options launch) password(mode string) (string, error) {
	path, provided := options["--admin-password-file"]
	terminal := term.IsTerminal(int(os.Stdin.Fd()))
	if !provided {
		if hash, ok := os.LookupEnv("SALES_ADMIN_PASSWORD_HASH"); ok {
			return hash, nil
		}
		if mode == "demo" {
			return hashPassword("demo-sales-admin")
		}
		if mode != "zhibang" || !terminal {
			return "", errors.New("请使用 --admin-password-file 或配置 SALES_ADMIN_PASSWORD_HASH")
		}
		path = "-"
	}
	if path == "-" && terminal {
		fmt.Fprint(os.Stderr, "请输入本地管理员密码（至少 8 个字符）：")
		password, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return hashPassword(string(password))
	}
	input := os.Stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer file.Close()
		input = file
	}
	password, err := firstLine(input, "未读取到管理员密码")
	if err != nil {
		return "", err
	}
	return hashPassword(password)
}

func (options launch) settings(db *sql.DB) (map[string]string, error) {
	settings := map[string]string{}
	for _, name := range []string{"ZHIBANG_URL", "ZHIBANG_BRIDGE_TOKEN", "ZHIBANG_SHIPPING_LIST_TOKEN", "ZHIBANG_CATALOG_FIELDS", "ZHIBANG_CONTRACT_LIST_FIELDS", "ZHIBANG_CONTRACT_POLICY_FIELDS", "ZHIBANG_CONTRACT_WRITE", "ZHIBANG_SHIPMENT_FIELDS", "ZHIBANG_SHIPMENT_SYNC_SECONDS", "SALES_ORDER_NUMBER_PREFIX", "SALES_CATALOG_REBUILD_TIMEOUT_SECS", "SALES_CATALOG_REFRESH_BACKOFF_SECS", "SALES_CONTRACT_EXCLUSIVE_WINDOW", "SALES_CONTRACT_UPSTREAM_UNIQUE_HTID"} {
		if value, ok := os.LookupEnv(name); ok {
			settings[name] = value
		}
	}
	if path, ok := options["--catalog-fields"]; ok {
		fields, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		settings["launch_catalog_fields"] = string(fields)
		settings["ZHIBANG_CATALOG_FIELDS"] = string(fields)
	} else if _, ok := settings["ZHIBANG_CATALOG_FIELDS"]; !ok {
		fields, err := assets.Files.ReadFile("catalog-fields.json")
		if err != nil {
			return nil, err
		}
		settings["ZHIBANG_CATALOG_FIELDS"] = string(fields)
	}
	if address, ok := options["--zhibang-url"]; ok {
		settings["ZHIBANG_URL"] = address
	}
	var overrides map[string]*string
	for _, key := range []string{"zhibang_url", "zhibang_advanced"} {
		var raw string
		err := db.QueryRow("SELECT value FROM system_settings WHERE key=?", key).Scan(&raw)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		if key == "zhibang_url" {
			settings["ZHIBANG_URL"] = raw
		} else if err = Decode([]byte(raw), &overrides); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(settings["ZHIBANG_URL"]) != "" {
		if _, ok := settings["ZHIBANG_CONTRACT_LIST_FIELDS"]; !ok {
			settings["ZHIBANG_CONTRACT_LIST_FIELDS"] = `{"number":"htid","customer":"khmc","id":"ord"}`
		}
		if _, ok := settings["ZHIBANG_CONTRACT_WRITE"]; !ok {
			defaults, err := assets.Files.ReadFile("zhibang-contract-defaults.json")
			if err != nil {
				return nil, err
			}
			settings["ZHIBANG_CONTRACT_WRITE"] = string(defaults)
		}
	}
	for name, value := range overrides {
		if name == "ZHIBANG_URL" || name == "launch_catalog_fields" {
			continue
		}
		if value == nil {
			delete(settings, name)
		} else {
			settings[name] = *value
		}
	}
	return settings, nil
}

var validPrefix = regexp.MustCompile(`^[\p{L}\p{N}]{1,8}-$`)

func (options launch) open() (*App, error) {
	mode := options.value("--mode", "SALES_CATALOG", "unconfigured")
	var filename string
	switch mode {
	case "demo":
		filename = "data/demo.sqlite"
	case "unconfigured", "zhibang":
		filename = "data/sales.sqlite"
	default:
		return nil, errors.New("SALES_CATALOG 值无效")
	}
	db, err := OpenDB(options.value("--db-path", "SALES_DB_PATH", filename))
	if err != nil {
		return nil, err
	}
	settings, err := options.settings(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	if mode == "zhibang" && strings.TrimRight(settings["ZHIBANG_URL"], "/") == "" {
		db.Close()
		return nil, Bad("智邦地址未配置：请把 ZHIBANG_URL 设为 zhibang-bridge 的服务地址")
	}
	hash, err := options.password(mode)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = checkPassword(hash, nil); err != nil {
		db.Close()
		return nil, err
	}
	secure := mode != "demo"
	if options["--insecure-http"] != "" {
		secure = false
	} else if value, ok := os.LookupEnv("SALES_COOKIE_SECURE"); ok {
		if value != "1" && value != "0" {
			db.Close()
			return nil, errors.New("SALES_COOKIE_SECURE 须为 0 或 1")
		}
		secure = value == "1"
	}
	prefix, ok := settings["SALES_ORDER_NUMBER_PREFIX"]
	if !ok {
		prefix = "SO-"
	}
	if !validPrefix.MatchString(prefix) {
		db.Close()
		return nil, errors.New("订单号前缀须为 1 至 8 个字母、汉字或数字，末尾加短横线")
	}
	if mode == "demo" {
		seed, err := assets.Files.ReadFile("demo/seed.sql")
		if err == nil {
			_, err = db.Exec(string(seed))
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	return &App{Mode: mode, Web: options.value("--web-dist", "SALES_WEB_DIST", "web/dist"), Prefix: prefix, Settings: settings, DB: db, Auth: Auth{sessions: map[string]session{}, hash: hash, secure: secure}}, nil
}
