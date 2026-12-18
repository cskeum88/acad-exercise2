package public

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticHandler(t *testing.T) {
	const (
		kept    = "public, max-age=31536000, immutable"
		checked = "no-cache"
	)
	h := StaticHandler(fstest.MapFS{
		"index.html":                     {Data: []byte("<html>app</html>")},
		"favicon.ico":                    {Data: []byte("icon")},
		"assets/index-73IRKt7S.js":       {Data: []byte("console.log(1)")},
		"assets/campus-map-BxSfVy38.svg": {Data: []byte("<svg>map</svg>")},
	})
	for _, c := range []struct {
		name, method, path string
		status             int
		body, cache        string
	}{
		{"screen", "GET", "/", 200, "app", checked},
		{"screen by name goes to /", "GET", "/index.html", 301, "", checked},
		{"single-page app fallback", "GET", "/some/screen", 200, "app", checked},
		{"file without a content hash", "GET", "/favicon.ico", 200, "icon", checked},
		{"script", "GET", "/assets/index-73IRKt7S.js", 200, "console.log", kept},
		{"campus map image", "GET", "/assets/campus-map-BxSfVy38.svg", 200, "map", kept},
		{"campus map image, HEAD", "HEAD", "/assets/campus-map-BxSfVy38.svg", 200, "", kept},
		// Never the index page under the name of a missing file.
		{"missing asset", "GET", "/assets/index-OLDhash0.js", 404, "404 page not found", ""},
		{"the assets folder is not listed", "GET", "/assets/", 404, "404 page not found", ""},
		{"the assets folder without a slash", "GET", "/assets", 200, "app", checked},
		{"writing to the screen", "POST", "/", 405, "method not allowed", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.body) {
				t.Errorf("%d %q, want %d with %q", rec.Code, rec.Body.String(), c.status, c.body)
			}
			if got := rec.Header().Get("Cache-Control"); got != c.cache {
				t.Errorf("Cache-Control %q, want %q", got, c.cache)
			}
		})
	}
}

func TestStaticHandlerWithoutABuiltScreen(t *testing.T) {
	rec := httptest.NewRecorder()
	StaticHandler(fstest.MapFS{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "" {
		t.Fatalf("missing screen: %d %v", rec.Code, rec.Header())
	}
}
