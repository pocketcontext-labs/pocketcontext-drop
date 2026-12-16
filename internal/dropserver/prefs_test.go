package dropserver_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/droptest"
)

func TestUserHelpPrefsPersistenceAndIsolation(t *testing.T) {
	h := droptest.NewHosted(t, droptest.Options{})
	_, aliceTok := h.User("alice@example.test", "user")
	_, bobTok := h.User("bob@example.test", "user")

	// Initially empty.
	initial := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(aliceTok, "prefs.get", map[string]any{}))
	if len(initial.HiddenHelp) != 0 {
		t.Fatalf("expected empty hidden_help, got %+v", initial.HiddenHelp)
	}

	// Invalid IDs are rejected.
	if r := h.Op(aliceTok, "prefs.set", map[string]any{"hidden_help": []string{"../bad"}}); r.Status != http.StatusBadRequest {
		t.Fatalf("invalid help id: status=%d, want 400 (%s)", r.Status, r.Raw)
	}

	// Alice saves dismissed tips; duplicates are deduplicated.
	saved := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(aliceTok, "prefs.set", map[string]any{
		"hidden_help": []string{"apps.get_started", "page.credits", "apps.get_started"},
	}))
	want := []string{"apps.get_started", "page.credits"}
	if !slices.Equal(saved.HiddenHelp, want) {
		t.Fatalf("saved hidden_help=%v, want %v", saved.HiddenHelp, want)
	}

	// me returns Alice's hidden_help, and Bob's prefs remain isolated/empty.
	aliceMe := decodeMap[dropapi.Me](t, h.MustOp(aliceTok, "me", map[string]any{}))
	if !slices.Equal(aliceMe.HiddenHelp, want) {
		t.Fatalf("alice me.hidden_help=%v, want %v", aliceMe.HiddenHelp, want)
	}
	bobPrefs := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(bobTok, "prefs.get", map[string]any{}))
	if len(bobPrefs.HiddenHelp) != 0 {
		t.Fatalf("bob hidden_help=%v, want empty", bobPrefs.HiddenHelp)
	}

	// Clearing all dismissed tips works.
	cleared := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(aliceTok, "prefs.set", map[string]any{
		"hidden_help": []string{},
	}))
	if len(cleared.HiddenHelp) != 0 {
		t.Fatalf("expected empty hidden_help after clear, got %v", cleared.HiddenHelp)
	}

	// Admins can also save and read their own dismissed help tips.
	adminTok := h.Token(h.Owner())
	adminSaved := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(adminTok, "prefs.set", map[string]any{
		"hidden_help": []string{"page.guide"},
	}))
	if !slices.Equal(adminSaved.HiddenHelp, []string{"page.guide"}) {
		t.Fatalf("admin prefs.set=%v, want [page.guide]", adminSaved.HiddenHelp)
	}
	adminRead := decodeMap[dropapi.UserPrefsResult](t, h.MustOp(adminTok, "prefs.get", map[string]any{}))
	if !slices.Equal(adminRead.HiddenHelp, []string{"page.guide"}) {
		t.Fatalf("admin prefs.get=%v, want [page.guide]", adminRead.HiddenHelp)
	}
}
