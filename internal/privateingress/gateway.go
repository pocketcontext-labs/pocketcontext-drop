// Package privateingress proxies app hostnames to the node runner and strips
// credentials reserved by the former Drop session gateway.
package privateingress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/render"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/wakebroker"
)

// WakeLookup resolves an incoming app hostname to its (appID, wakeSecret) so
// privateingress can authenticate and serve /.well-known/drop/wake directly on
// the node without waking the sleeping microVM behind NibRunner.
type WakeLookup func(host string) (appID string, secret []byte, ok bool)

const sessionPath = "/.well-known/drop/app-session"
const sessionCookie = "__Host-drop-runtime"

var hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

func loopbackAddress(address string) bool {
	ap, err := netip.ParseAddrPort(address)
	return err == nil && ap.Port() != 0 && ap.Addr().IsLoopback()
}

// Run accepts plain HTTP exclusively on loopback behind TLS termination.
func Run(listen, upstream, domain, controlOrigin string) error {
	return RunWithWake(listen, upstream, domain, controlOrigin, "", "")
}

// RunWithWake runs privateingress and, when both wakeSocket and wakeHosts are
// provided, enables the node-local SSE wake broker on /.well-known/drop/wake.
func RunWithWake(listen, upstream, domain, controlOrigin, wakeSocket, wakeHosts string) error {
	if !loopbackAddress(listen) || !loopbackAddress(upstream) || listen == upstream {
		return errors.New("provide distinct loopback IP:port values for listen and upstream")
	}
	if (wakeSocket == "") != (wakeHosts == "") {
		return errors.New("provide both --wake-socket and --wake-hosts to enable the node wake broker")
	}
	var (
		broker     *wakebroker.Broker
		wakeLookup WakeLookup
	)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if wakeSocket != "" {
		if !filepath.IsAbs(wakeSocket) || !filepath.IsAbs(wakeHosts) {
			return errors.New("--wake-socket and --wake-hosts must be absolute paths")
		}
		broker = wakebroker.New()
		reg := &wakebroker.HostsRegistry{
			HostsPath: wakeHosts,
			OnReload:  broker.PruneApps,
		}
		wakeLookup = reg.Lookup
		l, err := wakebroker.ListenRingSocket(wakeSocket)
		if err != nil {
			return err
		}
		defer l.Close()
		go func() {
			if err := broker.ServeRingListener(ctx, l); err != nil && ctx.Err() == nil {
				log.Printf("private-ingress wake socket: %v", err)
			}
		}()
	}
	handler, err := NewWithWake(upstream, domain, controlOrigin, broker, wakeLookup)
	if err != nil {
		return err
	}
	server := http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 17}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutCtx)
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func New(upstream, domain, controlOrigin string) (http.Handler, error) {
	return NewWithWake(upstream, domain, controlOrigin, nil, nil)
}

func NewWithWake(upstream, domain, controlOrigin string, broker *wakebroker.Broker, wakeLookup WakeLookup) (http.Handler, error) {
	origin, err := url.Parse(controlOrigin)
	if err != nil || origin.Scheme != "https" || !hostnamePattern.MatchString(origin.Host) || controlOrigin != "https://"+origin.Host || !hostnamePattern.MatchString(domain) || !loopbackAddress(upstream) {
		return nil, errors.New("require a canonical HTTPS Drop origin, app domain and fixed loopback upstream")
	}
	if origin.Host == domain || strings.HasSuffix(origin.Host, "."+domain) {
		return nil, errors.New("the Drop login origin must be outside the apps' domain")
	}
	target := &url.URL{Scheme: "http", Host: upstream}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	proxy := &httputil.ReverseProxy{Transport: transport, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host
		// Preserve upstream X-Forwarded-* from TLS termination rather than
		// clobbering X-Forwarded-Proto to http on this plain-HTTP loopback hop.
		if xff := pr.In.Header.Get("X-Forwarded-For"); xff != "" {
			pr.Out.Header.Set("X-Forwarded-For", xff)
		}
		if xfp := pr.In.Header.Get("X-Forwarded-Proto"); xfp != "" {
			pr.Out.Header.Set("X-Forwarded-Proto", xfp)
		} else {
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
		}
		if xfh := pr.In.Header.Get("X-Forwarded-Host"); xfh != "" {
			pr.Out.Header.Set("X-Forwarded-Host", xfh)
		} else {
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
		}
		pr.Out.Header.Del(render.PrivateAccessHeader)
		// A browser's gateway cookie must never reach the guest executable.
		pr.Out.Header.Del("Cookie")
		for _, cookie := range pr.In.Cookies() {
			if !strings.EqualFold(cookie.Name, sessionCookie) {
				pr.Out.AddCookie(cookie)
			}
		}
	}, ModifyResponse: func(resp *http.Response) error {
		// A guest may manage its own cookies, never the gateway's cookie.
		lines := resp.Header.Values("Set-Cookie")
		resp.Header.Del("Set-Cookie")
		for _, line := range lines {
			c, err := http.ParseSetCookie(line)
			if err == nil && !strings.EqualFold(c.Name, sessionCookie) {
				resp.Header.Add("Set-Cookie", line)
			}
		}
		// Replace NibRunner's plain-text unknown-hostname 404 with Drop's interactive
		// landing/404 page for browser navigations, leaving real app 404s untouched.
		if resp.StatusCode == http.StatusNotFound &&
			wantsHTML(resp.Request) &&
			strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/plain") {
			limit := int64(len(runnerNotFoundBody) + 1)
			peeked, err := io.ReadAll(io.LimitReader(resp.Body, limit))
			if err == nil {
				if string(peeked) == runnerNotFoundBody {
					_ = resp.Body.Close()
					html := renderNotFoundHTML(resp.Request.Host, domain, controlOrigin)
					if resp.Request.Method == http.MethodHead {
						resp.Body = io.NopCloser(bytes.NewReader(nil))
					} else {
						resp.Body = io.NopCloser(bytes.NewReader(html))
					}
					resp.ContentLength = int64(len(html))
					resp.Header.Set("Content-Length", strconv.Itoa(len(html)))
					resp.Header.Set("Content-Type", "text/html; charset=utf-8")
					resp.Header.Set("Cache-Control", "no-store")
					resp.Header.Set("X-Content-Type-Options", "nosniff")
					resp.Header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
				} else {
					resp.Body = struct {
						io.Reader
						io.Closer
					}{
						Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body),
						Closer: resp.Body,
					}
				}
			}
		}
		return nil
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(strings.TrimSuffix(r.Host, ":443"))
		if !hostnamePattern.MatchString(host) || host == domain || host == origin.Host {
			writeNotFoundPage(w, r, domain, controlOrigin)
			return
		}
		if prefix, ok := strings.CutSuffix(host, "."+domain); ok && strings.Contains(prefix, ".") {
			writeNotFoundPage(w, r, domain, controlOrigin)
			return
		}
		if r.URL.Path == sessionPath {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, "/", http.StatusSeeOther)
			} else {
				http.Error(w, "Session handoff retired.", http.StatusGone)
			}
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == wakebroker.PublicWakePath && broker != nil && wakeLookup != nil {
			appID, secret, ok := wakeLookup(host)
			if !ok {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "wake stream unavailable for this host", http.StatusNotFound)
				return
			}
			broker.ServeSSE(w, r, appID, secret)
			return
		}
		proxy.ServeHTTP(w, r)
	}), nil
}
