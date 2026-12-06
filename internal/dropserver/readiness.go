package dropserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

var readinessClient = &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func crewURLReady(ctx context.Context, domain, slug, hostname string, client *http.Client) bool {
	if !ValidAppDomain(domain) || !slugPattern.MatchString(slug) || hostname != slug+"."+domain {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+hostname+"/api/bundle/auth-mode", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	const limit = 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var mode struct {
		Mode string `json:"mode"`
	}
	return err == nil && len(body) <= limit && json.Unmarshal(body, &mode) == nil && mode.Mode == "email"
}

// manifestURLReady checks the assigned public origin using the manifest's
// declared readiness_path (GET expecting 200) or HEAD / when unspecified.
func manifestURLReady(ctx context.Context, domain, slug, hostname, readinessPath string, client *http.Client) bool {
	if !ValidAppDomain(domain) || !slugPattern.MatchString(slug) || hostname != slug+"."+domain {
		return false
	}
	method, target := http.MethodHead, "https://"+hostname+"/"
	if readinessPath != "" {
		method, target = http.MethodGet, "https://"+hostname+readinessPath
	}
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if readinessPath != "" {
		return resp.StatusCode == http.StatusOK
	}
	return resp.StatusCode >= 200 && resp.StatusCode < 500
}

// betaURLReady checks the assigned public origin with a HEAD probe.
func betaURLReady(ctx context.Context, domain, slug, hostname string, client *http.Client) bool {
	return manifestURLReady(ctx, domain, slug, hostname, "", client)
}
