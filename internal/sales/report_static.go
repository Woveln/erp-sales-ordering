package sales

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var reportStaticChars = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)
var reportHashed = regexp.MustCompile(`\.[a-fA-F0-9]{8,}\.(js|css)$`)

type reportPrivateWriter struct{ http.ResponseWriter }

func (writer reportPrivateWriter) WriteHeader(status int) {
	header := writer.Header()
	header.Set("Cache-Control", "private, no-store")
	header.Set("Vary", "Cookie")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Del("ETag")
	header.Del("Last-Modified")
	writer.ResponseWriter.WriteHeader(status)
}

type reportCacheWriter struct {
	http.ResponseWriter
	hashed bool
}

func (writer reportCacheWriter) WriteHeader(status int) {
	cache := "no-cache, must-revalidate"
	if writer.hashed && status >= 200 && status < 300 {
		cache = "public, max-age=31536000, immutable"
	}
	writer.Header().Set("Cache-Control", cache)
	writer.ResponseWriter.WriteHeader(status)
}
func (app *App) Static(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		path, _, _ := strings.Cut(req.RequestURI, "?")
		if !strings.HasPrefix(path, "/") {
			path = req.URL.EscapedPath()
		}
		if path == "/api/manual" {
			next.ServeHTTP(reportPrivateWriter{writer}, req)
			return
		}
		if strings.HasPrefix(path, "/api/") {
			next.ServeHTTP(writer, req)
			return
		}
		first, _, _ := strings.Cut(strings.TrimLeft(path, "/"), "/")
		reserved := strings.EqualFold(first, "manual")
		if !reportStaticChars.MatchString(path) || strings.HasSuffix(path, ".") || strings.Contains(path, "./") || reserved && (first != "manual" || strings.Contains(path, "//")) {
			reportPrivateWriter{writer}.WriteHeader(403)
			return
		}
		if reserved {
			next.ServeHTTP(reportPrivateWriter{writer}, req)
			return
		}
		fallback := reportCacheWriter{writer, reportHashed.MatchString(path)}
		if req.Method != "GET" && req.Method != "HEAD" {
			fallback.Header().Set("Allow", "GET,HEAD")
			fallback.WriteHeader(405)
			return
		}
		name := filepath.Clean(strings.TrimLeft(path, "/"))
		if strings.HasSuffix(path, "/") {
			name = filepath.Join(name, "index.html")
		}
		file, err := os.OpenInRoot(app.Web, name)
		if err != nil {
			fallback.WriteHeader(404)
			return
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil {
			fallback.WriteHeader(404)
			return
		}
		if stat.IsDir() {
			fallback.Header().Set("Location", path+"/")
			fallback.WriteHeader(307)
			return
		}
		if !stat.Mode().IsRegular() {
			fallback.WriteHeader(404)
			return
		}
		switch filepath.Ext(name) {
		case ".js":
			fallback.Header().Set("Content-Type", "text/javascript")
		case ".css":
			fallback.Header().Set("Content-Type", "text/css")
		case ".html":
			fallback.Header().Set("Content-Type", "text/html")
		}
		http.ServeContent(fallback, req, name, stat.ModTime(), file)
	})
}
