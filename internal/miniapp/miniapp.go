// Package miniapp serves files embedded in the bot binary. The page ships and rolls
// back with the same verified image, without a separate copy or proxy mount.
package miniapp

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

//go:embed static
var files embed.FS

// Handler serves the Mini App under prefix (e.g. "/app/").
//
// The HTML revalidates on every launch and names the exact versions of its assets.
func Handler(prefix string) (http.Handler, error) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		return nil, err
	}
	index, fingerprints, err := versionedIndex(static)
	if err != nil {
		return nil, err
	}
	server := http.FileServer(http.FS(static))
	return http.StripPrefix(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		name := strings.TrimPrefix(r.URL.Path, "/")
		if digest := fingerprints[name]; digest != "" && name != "index.html" {
			w.Header().Set("ETag", `"`+digest+`"`)
			if r.URL.Query().Get("v") == digest {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
		}
		// A Mini App runs inside Telegram's WebView and is never framed by
		// anyone else; saying so costs one header and closes the
		// clickjacking question outright.
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		// Images may only come from this origin. The crests are mirrored
		// here precisely so no viewer's browser talks to HLTV's or
		// PandaScore's CDN, and a policy is how that stays true: a stray
		// third-party URL slipping back into the page later fails to load
		// instead of quietly resuming the traffic this was built to stop.
		//
		// Telegram's own WebApp bridge is the one script allowed from
		// elsewhere; everything else the page needs it already carries.
		w.Header().Set("Content-Security-Policy", strings.Join([]string{
			"default-src 'self'",
			"img-src 'self' data:",
			"style-src 'self' 'unsafe-inline'",
			"script-src 'self' https://telegram.org",
			"connect-src 'self'",
			"frame-ancestors https://web.telegram.org https://telegram.org",
			"base-uri 'none'",
			"form-action 'none'",
		}, "; "))
		if name == "" {
			w.Header().Set("ETag", `"`+fingerprints["index.html"]+`"`)
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
			return
		}
		server.ServeHTTP(w, r)
	})), nil
}

func versionedIndex(static fs.FS) ([]byte, map[string]string, error) {
	raw, err := fs.ReadFile(static, "index.html")
	if err != nil {
		return nil, nil, err
	}
	entries, err := fs.ReadDir(static, ".")
	if err != nil {
		return nil, nil, err
	}
	fingerprints := make(map[string]string, len(entries))
	var replacements []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == "index.html" {
			continue
		}
		data, err := fs.ReadFile(static, name)
		if err != nil {
			return nil, nil, err
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		fingerprints[name] = digest
		for _, attribute := range []string{"src", "href"} {
			prefix := attribute + `="` + name
			replacements = append(replacements, prefix+`"`, prefix+"?v="+digest+`"`)
		}
	}
	index := []byte(strings.NewReplacer(replacements...).Replace(string(raw)))
	fingerprints["index.html"] = fmt.Sprintf("%x", sha256.Sum256(index))
	return index, fingerprints, nil
}
