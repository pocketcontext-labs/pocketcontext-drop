package client

import (
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Releases: `drop release list`.
func runRelease(c *Client, sub string, a *args) (any, error) {
	if sub == "list" {
		if err := a.need(2, "release list APP [--limit N]"); err != nil {
			return nil, err
		}
		limit, err := a.intFlag("limit", 0)
		if err != nil {
			return nil, err
		}
		return c.Op("release.list", dropapi.ReleaseListInput{App: a.pos[1], Limit: limit}, "")
	}
	return nil, fail(2, "usage: drop release list APP [--limit N]")
}
