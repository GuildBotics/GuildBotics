package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"guildbotics/go/internal/base"
	"guildbotics/go/internal/loopbackauth"
)

// The screens the server hands to a browser: the Vite build of desktop/.
// The pages hold no data: what they show, they read from the API with the
// session the entry link gave the browser.

// mainPaths are the application's screens, which all answer its one page.
var mainPaths = []string{
	"/{$}",
	"/workspaces",
	"/workspaces/{page...}",
	"/settings/repositories",
	"/settings/repositories/{section}",
	"/setup",
	"/members",
	"/commands",
	"/service",
	"/diagnostics",
	"/enter",
	"/authorize",
}

const assetPath = "/assets/{path...}"

func uiRoutes(dir string) []loopbackauth.Route {
	routes := make([]loopbackauth.Route, 0, len(mainPaths)+1)
	for _, path := range mainPaths {
		routes = append(routes, loopbackauth.Route{Method: "GET", Path: path, Auth: loopbackauth.Public,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { page(w, dir) })})
	}
	return append(routes, loopbackauth.Route{Method: "GET", Path: assetPath, Auth: loopbackauth.Public,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if dir == "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			asset(w, filepath.Join(dir, "assets"), r.PathValue("path"))
		})})
}

// page is the page itself, read every time and never cached: a new build
// replaces the pages' asset names, while an asset never changes under one
// name.
func page(w http.ResponseWriter, dir string) {
	// A build without its source root names the page as the repository
	// does.
	path := "desktop/dist/index.html"
	var text []byte
	err := os.ErrNotExist
	if dir != "" {
		path = filepath.Join(dir, "index.html")
		text, err = os.ReadFile(path)
	}
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(base.T("en", "app_api.ui.not_built", "path", path)))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(text)
}

// asset is a file of the build's assets, never one a path or a link leads
// out to, and nothing but a regular file: what is read is the file the path
// resolves to, inside the assets.
func asset(w http.ResponseWriter, assets, path string) {
	// Nothing is looked up for any other path: an absolute one reaches any
	// file, and on Windows any share.
	if !namesBelow(path) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	root, err := base.Canonicalize(assets)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	file, err := base.Canonicalize(filepath.Join(assets, path))
	if err != nil || !strings.HasPrefix(file, root+string(filepath.Separator)) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	text, err := os.ReadFile(file)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType(file))
	_, _ = w.Write(text)
}

// namesBelow is whether path is only names, each below the one before.
func namesBelow(path string) bool {
	if filepath.IsAbs(path) || filepath.VolumeName(path) != "" || strings.HasPrefix(path, "/") {
		return false
	}
	for i, name := range strings.Split(filepath.ToSlash(path), "/") {
		if name == ".." || name == "." && i == 0 {
			return false
		}
	}
	return true
}

// contentTypes is a fixed table, as the OS's would make the answer differ
// from machine to machine. Text is named UTF-8, as Starlette names it.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".gif":   "image/gif",
	".html":  "text/html; charset=utf-8",
	".ico":   "image/x-icon",
	".jpeg":  "image/jpeg",
	".jpg":   "image/jpeg",
	".js":    "text/javascript; charset=utf-8",
	".json":  "application/json",
	".mjs":   "text/javascript; charset=utf-8",
	".otf":   "font/otf",
	".png":   "image/png",
	".svg":   "image/svg+xml",
	".ttf":   "font/ttf",
	".txt":   "text/plain; charset=utf-8",
	".wasm":  "application/wasm",
	".webp":  "image/webp",
	".woff":  "font/woff",
	".woff2": "font/woff2",
}

func contentType(file string) string {
	if kind, ok := contentTypes[strings.ToLower(filepath.Ext(file))]; ok {
		return kind
	}
	return "application/octet-stream"
}
