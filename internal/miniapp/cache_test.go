package miniapp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestVersionedAssetsRevalidateHTMLAndCacheExactBytes(t *testing.T) {
	handler, err := Handler("/app/")
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(path, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	index := fetch("/app/", "")
	digest := regexp.MustCompile(`src="app\.js\?v=([a-f0-9]{64})"`).FindStringSubmatch(index.Body.String())
	if index.Code != http.StatusOK || index.Header().Get("Cache-Control") != "no-cache" || len(digest) != 2 {
		t.Fatalf("index status = %d, cache policy = %q, app digest = %v", index.Code, index.Header().Get("Cache-Control"), digest)
	}
	if got := fetch("/app/", index.Header().Get("ETag")); got.Code != http.StatusNotModified {
		t.Fatalf("index revalidation status = %d", got.Code)
	}
	head, _, _ := strings.Cut(index.Body.String(), "</head>")
	for _, src := range []string{"https://telegram.org/js/telegram-web-app.js?", "translations.js?v=", "i18n.js?v=", "network.js?v=", "app.js?v="} {
		tag := `<script defer src="` + src
		_, rest, found := strings.Cut(head, tag)
		if !found {
			t.Fatalf("script missing, blocking HTML parsing, or out of dependency order: %s", src)
		}
		head = rest
	}
	path := "/app/app.js?v=" + digest[1]
	asset := fetch(path, "")
	if asset.Code != http.StatusOK || !strings.Contains(asset.Header().Get("Cache-Control"), "immutable") ||
		asset.Header().Get("ETag") != fmt.Sprintf("%q", digest[1]) {
		t.Fatalf("asset status = %d, headers = %v", asset.Code, asset.Header())
	}
	if got := fetch(path, asset.Header().Get("ETag")); got.Code != http.StatusNotModified {
		t.Fatalf("asset revalidation status = %d", got.Code)
	}
	if got := fetch("/app/app.js?v=old-release", ""); got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("old URL status = %d, cache policy = %q", got.Code, got.Header().Get("Cache-Control"))
	}
}
