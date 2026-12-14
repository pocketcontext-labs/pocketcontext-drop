package dropserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

const maxHiddenHelpEntries = 64

var helpIDRe = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

func init() {
	register("prefs.get", prefsGet)
	register("prefs.set", prefsSet)
}

func loadHiddenHelp(app core.App, owner string) ([]string, error) {
	var raw string
	err := app.DB().NewQuery("SELECT hidden_help_json FROM drop_user_prefs WHERE owner={:o}").
		Bind(dbx.Params{"o": owner}).Row(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return []string{}, nil
	}
	return normalizeHiddenHelp(ids), nil
}

func normalizeHiddenHelp(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, id := range in {
		if !helpIDRe.MatchString(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		if len(out) >= maxHiddenHelpEntries {
			break
		}
	}
	return out
}

func prefsGet(c *Ctx, _ *dropapi.MeInput) (any, error) {
	ids, err := loadHiddenHelp(c.App, c.Auth.Id)
	if err != nil {
		return nil, err
	}
	return dropapi.UserPrefsResult{HiddenHelp: ids}, nil
}

func prefsSet(c *Ctx, in *dropapi.UserPrefsSetInput) (any, error) {
	if len(in.HiddenHelp) > maxHiddenHelpEntries {
		return nil, Invalid("hidden_help", "Too many dismissed help entries.")
	}
	for _, id := range in.HiddenHelp {
		if !helpIDRe.MatchString(id) {
			return nil, Invalid("hidden_help", "Invalid help identifier.")
		}
	}
	clean := normalizeHiddenHelp(in.HiddenHelp)
	raw, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if _, err := c.App.DB().NewQuery(`
		INSERT INTO drop_user_prefs (owner, hidden_help_json, updated)
		VALUES ({:o}, {:j}, {:u})
		ON CONFLICT(owner) DO UPDATE SET hidden_help_json=excluded.hidden_help_json, updated=excluded.updated
	`).Bind(dbx.Params{"o": c.Auth.Id, "j": string(raw), "u": now}).Execute(); err != nil {
		return nil, err
	}
	c.Event(Event{
		Action:      "prefs.set",
		SubjectUser: c.Auth.Id,
		Detail:      map[string]any{"hidden_help_count": len(clean)},
	})
	return dropapi.UserPrefsResult{HiddenHelp: clean}, nil
}
