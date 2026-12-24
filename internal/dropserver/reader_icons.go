package dropserver

import (
	"bytes"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"

	assets "github.com/pocketcontext-labs/pocketcontext-drop"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droppolicy"
)

// registerReaderIcons serves the home-screen, manifest and favicon files that
// ui/scripts/icons.mjs generates into ui/public (copied to the root of
// ui/dist). Core's reader routes serve only index.html and /assets/ scripts,
// styles, fonts and SVGs, so Drop serves these fixed names from the embedded
// build. They are public like the reader's assets: iOS fetches the
// apple-touch-icon without cookies.
func registerReaderIcons(e *core.ServeEvent) error {
	dist, err := fs.Sub(assets.Assets, "ui/dist")
	if err != nil {
		return err
	}
	for name, contentType := range droppolicy.ReaderIcons {
		iconName := name
		iconType := contentType
		e.Router.GET("/"+iconName, func(re *core.RequestEvent) error {
			data, err := fs.ReadFile(dist, iconName)
			if err != nil {
				return re.NotFoundError("Not found.", nil)
			}
			h := re.Response.Header()
			h.Set("Content-Type", iconType)
			if re.Request.URL.Query().Has("v") {
				h.Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				h.Set("Cache-Control", "public, max-age=3600")
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			http.ServeContent(re.Response, re.Request, iconName, time.Time{}, bytes.NewReader(data))
			return nil
		})
	}
	// Serve the root PWA Service Worker (/sw.js) with no-cache so browser and
	// iOS Home Screen Web App updates pick up new handler revisions promptly.
	e.Router.GET(droppolicy.ServiceWorkerRoute, func(re *core.RequestEvent) error {
		data, err := fs.ReadFile(dist, "sw.js")
		if err != nil {
			return re.NotFoundError("Not found.", nil)
		}
		h := re.Response.Header()
		h.Set("Content-Type", "application/javascript; charset=utf-8")
		h.Set("Cache-Control", "no-cache, no-store, must-revalidate")
		h.Set("CDN-Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Service-Worker-Allowed", "/")
		http.ServeContent(re.Response, re.Request, "sw.js", time.Time{}, bytes.NewReader(data))
		return nil
	})
	// The reader page's CSP (from core) starts with default-src 'none' and has
	// no manifest-src or worker-src, which would block the web app manifest and
	// /sw.js service worker registration; allow both from the same origin only.
	e.Router.Bind(&hook.Handler[*core.RequestEvent]{
		Id:       "dropReaderManifestSrc",
		Priority: -1000,
		Func: func(re *core.RequestEvent) error {
			if r := re.Request; (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
				re.Response = &manifestCSPWriter{ResponseWriter: re.Response}
			}
			return re.Next()
		},
	})
	return nil
}

// manifestCSPWriter adds manifest-src 'self' and worker-src 'self' to a reader
// page's CSP when the response headers are written.
type manifestCSPWriter struct {
	http.ResponseWriter
	done bool
}

func (w *manifestCSPWriter) patch() {
	if w.done {
		return
	}
	w.done = true
	h := w.ResponseWriter.Header()
	if csp := h.Get("Content-Security-Policy"); csp != "" {
		if !strings.Contains(csp, "manifest-src") {
			csp += "; manifest-src 'self'"
		}
		if !strings.Contains(csp, "worker-src") {
			csp += "; worker-src 'self'"
		}
		h.Set("Content-Security-Policy", csp)
	}
}

func (w *manifestCSPWriter) WriteHeader(status int) {
	w.patch()
	w.ResponseWriter.WriteHeader(status)
}

func (w *manifestCSPWriter) Write(b []byte) (int, error) {
	w.patch()
	return w.ResponseWriter.Write(b)
}

// Unwrap lets PocketBase and http.ResponseController reach the real writer.
func (w *manifestCSPWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
