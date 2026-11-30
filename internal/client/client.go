// Package client is the Drop command-line client and MCP adapter.
// It talks to a running hosted Drop server on this machine through its private
// socket with a token obtained through the local key.
package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/buildinfo"
)

// Fail is a command failure with the documented exit code:
// 1 HTTP or transport error, 2 usage or configuration, 4 HTTP 409.
type Fail struct {
	Code    int
	Message string
}

func (f *Fail) Error() string { return f.Message }

func fail(code int, format string, args ...any) error {
	return &Fail{code, fmt.Sprintf(format, args...)}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Client is one authenticated session against a Drop server.
type Client struct {
	Base  string // server URL without a trailing slash
	DB    string // project database path
	token string
	http  *http.Client
}

func message(data any) string {
	if m, ok := data.(map[string]any); ok {
		if s, ok := m["message"].(string); ok {
			return s
		}
	}
	return ""
}

func (c *Client) send(method, path string, body any, headers map[string]string, contentType string, raw []byte) (int, any, error) {
	var reader io.Reader
	if raw != nil {
		reader = bytes.NewReader(raw)
	} else if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
		contentType = "application/json"
	}
	req, err := http.NewRequest(method, c.Base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("User-Agent", "Drop/"+buildinfo.Version)
	if c.token != "" {
		req.Header.Set("Authorization", c.token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fail(1, "cannot reach the Drop server at %s: %v", c.Base, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return 0, nil, fail(1, "reading the response: %v", err)
	}
	var parsed any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		parsed = string(data)
	}
	return resp.StatusCode, parsed, nil
}

func dig(value any, keys ...string) any {
	for _, k := range keys {
		m, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = m[k]
	}
	return value
}

// Print writes JSON to stdout, compact or indented.
func Print(data any, pretty bool) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if pretty {
		encoder.SetIndent("", "  ")
	}
	_ = encoder.Encode(data)
	os.Stdout.Write(buf.Bytes())
}
