package public

import (
	"io/fs"
	"net/http"
	"strings"
)

// assetsPrefix is where the screen build (Vite) puts its files. Their names
// carry a hash of the content, so a changed file always has a new name.
const assetsPrefix = "assets/"

// StaticHandler serves the embedded screen files. Unknown paths fall back to
// index.html so the single-page app handles them.
//
// Browsers keep the files under /assets/ (scripts, styles, the campus map
// image) for a year and do not ask again. Everything else, index.html above
// all, is checked every time, so a new build is seen at the next visit. A
// missing /assets/ file is a 404: after a new build an old page may ask for
// one, and index.html must not be kept under its name.
func StaticHandler(files fs.FS) http.Handler {
	fileServer := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		cache := "no-cache"
		if strings.HasPrefix(name, assetsPrefix) {
			cache = "public, max-age=31536000, immutable"
		}
		if info, err := fs.Stat(files, name); err != nil || info.IsDir() {
			if strings.HasPrefix(name, assetsPrefix) {
				http.NotFound(w, r)
				return
			}
			if _, err := fs.Stat(files, "index.html"); err != nil {
				http.Error(w, "화면 파일이 없습니다. make web 으로 화면을 빌드하세요.", http.StatusNotFound)
				return
			}
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		w.Header().Set("Cache-Control", cache)
		fileServer.ServeHTTP(w, r)
	})
}
