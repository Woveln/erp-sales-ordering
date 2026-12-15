package sales

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type Register func(*App, Routes) error

func (app *App) Handler(modules ...Register) (http.Handler, error) {
	mux := http.NewServeMux()
	for _, register := range modules {
		routes := Routes{}
		if err := register(app, routes); err != nil {
			return nil, err
		}
		for pattern, handler := range routes {
			mux.HandleFunc(pattern, app.protect(pattern, handler))
		}
	}
	if _, err := app.DB.Exec("DELETE FROM system_settings WHERE key='zhibang_invoice_terms'"); err != nil {
		return nil, err
	}
	return app.Static(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if _, pattern := mux.Handler(req); pattern != "" {
			mux.ServeHTTP(writer, req)
			return
		}
		probe := req.Clone(req.Context())
		var methods []string
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "DELETE"} {
			probe.Method = method
			if _, pattern := mux.Handler(probe); pattern != "" {
				methods = append(methods, method)
			}
		}
		if len(methods) > 0 {
			writer.Header().Set("Cache-Control", "no-store")
			writer.Header().Set("Allow", strings.Join(methods, ","))
			writer.WriteHeader(http.StatusMethodNotAllowed)
		} else if req.Method != "GET" && req.Method != "HEAD" {
			writer.Header().Set("Allow", "GET,HEAD")
			writer.WriteHeader(http.StatusMethodNotAllowed)
		} else {
			writer.WriteHeader(http.StatusNotFound)
		}
	})), nil
}

func (app *App) Router() (http.Handler, error) {
	return app.Handler(RegisterCatalog, RegisterContract, RegisterPolicy, RegisterImport, RegisterReport, RegisterCore)
}

func Run(args []string) error {
	if len(args) > 0 && args[0] == "hash-admin-password" {
		password, err := firstLine(os.Stdin, "password required on stdin")
		if err != nil {
			return err
		}
		hash, err := hashPassword(password)
		if err != nil {
			return err
		}
		fmt.Println(hash)
		return nil
	}
	options, err := parse(args)
	if err != nil {
		return err
	}
	if options == nil {
		fmt.Println(help)
		return nil
	}
	port, err := strconv.ParseUint(options.value("--port", "SALES_PORT", "3000"), 10, 16)
	if err != nil {
		return errors.New("端口格式无效")
	}
	bind := net.ParseIP(options.value("--bind", "SALES_BIND", "127.0.0.1"))
	if bind == nil {
		return errors.New("监听地址须为 IP，例如 127.0.0.1 或 0.0.0.0")
	}
	app, err := options.open()
	if err != nil {
		return err
	}
	defer app.DB.Close()
	handler, err := app.Router()
	if err != nil {
		return err
	}
	if !bind.IsLoopback() && app.Auth.secure {
		fmt.Fprintf(os.Stderr, "警告：已监听 %s，但会话 Cookie 仍要求 HTTPS；HTTP 登录将无法保持状态。请改用 HTTPS，或加 --insecure-http / 设置 SALES_COOKIE_SECURE=0。\n", bind)
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: bind, Port: int(port)})
	if err != nil {
		return err
	}
	defer listener.Close()
	fmt.Printf("Sales ordering: http://%s\n", listener.Addr())
	if filename := os.Getenv("SALES_HEALTH_PORT_FILE"); filename != "" {
		if err = os.WriteFile(filename, []byte(strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)), 0600); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartShipment(ctx, app)
	server := http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second}
	return server.Serve(listener)
}
