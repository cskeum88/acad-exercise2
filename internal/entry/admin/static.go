package admin

import (
	"io/fs"
	"net/http"
	"strings"
)

// StaticHandler serves the embedded admin screen. Unknown paths fall back to
// index.html so the single-page app handles them. It is the same small logic
// as the public listener's without its cache headers (a few operators, no map
// traffic to save), kept here so the two listeners share no code path
// (architecture.md 5.3 R3: the admin side stays separable).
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
		if _, err := fs.Stat(files, name); err != nil {
			if _, err := fs.Stat(files, "index.html"); err != nil {
				http.Error(w, "관리자 화면 파일이 없습니다. make web 으로 화면을 빌드하세요.", http.StatusNotFound)
				return
			}
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		fileServer.ServeHTTP(w, r)
	})
}
