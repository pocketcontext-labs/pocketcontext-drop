// Package droppolicy holds what makes this server Drop rather than another
// application of pocketcontext-core: its identity, public route allowlist,
// maintenance reads, budgets and copy. It carries no runtime state.
// tests/identity_check.py checks that no identity field carries the
// template's value.
package droppolicy

import (
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-core/appidentity"
	"github.com/pocketcontext-labs/pocketcontext-core/appserver"
	"github.com/pocketcontext-labs/pocketcontext-core/maintenance"
	"github.com/pocketcontext-labs/pocketcontext-core/mcpobserve"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Identity names this application everywhere. Its values are persisted (cache
// folders, profile registry, database and configuration files): never change one
// after the first release.
var Identity = appidentity.Identity{
	AppID:             "drop",
	DisplayName:       "Drop",
	Command:           "drop",
	SkillName:         "drop",
	Marker:            ".drop",
	RouterMarker:      ".drop-router",
	RegistryNamespace: "pocketcontext-drop",
	CacheRoot:         "pocketcontext-drop",
	SocketHost:        "drop.internal",
	SocketDirPrefix:   "drop",
	DefaultPort:       8100,
	DatabaseFile:      "drop.db",
	ConfigFile:        "drop.json",
	EnvPrefix:         "DROP",
	LocalKeyHeader:    "X-Drop-Local-Key",
	LocalAccountEmail: "account@drop.invalid", // persisted; nobody chooses or sees it, and .invalid never receives mail
	ReaderStorageKey:  "drop.reader.auth",
}

// Text is the copy shown to people. Hosted accounts are all named AccountName
// by core, so the reader shows email addresses, never account names.
var Text = appserver.Text{
	AccountName:        "Drop",
	LegacyRecreateHint: "Use the release that created it, or start a new project with `drop init --db NEW_PATH`",
	OAuthResourceName:  "Drop",
	OAuthConsent: appserver.OAuthConsentText{
		ConnectionsHTML: `<p>These apps can use Drop's tools with your account. Revoke access to disconnect an app.</p>`,
		RequestHTML:     `<p><strong>{{.Name}}</strong> is asking to use Drop's tools with your account.</p><p>It gets only what your account may do. It does not get server administration, shell or file access.</p>`,
		// Unused while Page.SignInPath and Page.ConnectionsPath replace both
		// places core would show it; kept so the plain pages still explain sign-in.
		SignInHTML: `If you are not signed in, <a href="/" target="_blank" rel="noopener">open {{.Product}}</a> in another tab of this browser, sign in with your email, then return here.`,
		Page: appserver.OAuthPage{
			CSS:             oauthPageCSS,
			BrandHTML:       oauthBrandHTML,
			SignInPath:      "/#/signin",
			ConnectionsPath: "/#/connect",
		},
	},
	BudgetExhausted: "Drop request budget exhausted. Retry after the indicated delay.",
	OTPSubject:      "Log in to Drop",
	OTPSenderName:   "Drop",
	OTPLoginPath:    "/#/login", // the reader route of the link in sign-in emails
	OTPCodeEmail:    signInCodeEmail,
}

const oauthBrandHTML = `<div class="product-brand drop-brand"><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32" width="32" height="32" aria-hidden="true"><rect x="2" y="2" width="28" height="28" rx="8" fill="#275d45"/><path d="M16 5.8C16 5.8 10.4 12.1 10.4 16a5.6 5.6 0 0 0 11.2 0c0-3.9-5.6-10.2-5.6-10.2Z" fill="#ffffff"/><rect x="8.5" y="23.6" width="10.5" height="2.4" rx="1.2" fill="#ffffff" opacity="0.78"/><circle cx="22" cy="24.8" r="1.45" fill="#ffffff"/></svg><div class="product-wordmark"><span class="product-family">PocketContext</span> <span class="product-app">Drop</span></div></div>`

const oauthPageCSS = `:root{color-scheme:light dark;--pc-bg:#f8f9fa;--pc-surface:#ffffff;--pc-surface-subtle:#f1f3f5;--pc-border:#e2e6ea;--pc-border-strong:#cbd2d9;--pc-text:#182026;--pc-text-muted:#5c6b77;--pc-accent:#275d45;--pc-accent-hover:#1f4c38;--pc-accent-text:#ffffff;--pc-danger:#b42318;--pc-danger-soft:#fef3f2}
*{box-sizing:border-box}
[hidden]{display:none!important}
html{min-height:100dvh;display:flex;flex-direction:column;align-items:center;padding:24px 16px;background:var(--pc-bg);-webkit-font-smoothing:antialiased}
body{width:100%;max-width:448px;margin:auto 0;padding:28px 24px 24px;background:var(--pc-surface);border:1px solid var(--pc-border);border-radius:14px;box-shadow:0 1px 2px rgba(16,24,40,.05),0 12px 28px -12px rgba(16,24,40,.14);color:var(--pc-text-muted);font:16px/1.6 Inter,ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;overflow-wrap:anywhere}
.product-brand{display:flex;align-items:center;gap:12px;padding-bottom:18px;margin-bottom:20px;border-bottom:1px solid var(--pc-border)}
.product-brand svg{display:block;flex-shrink:0}
.product-wordmark{display:flex;flex-direction:column;gap:2px;line-height:1.15}
.product-family{color:var(--pc-text);font-size:16px;font-weight:600;letter-spacing:-.01em}
.product-app{color:var(--pc-accent);font-size:16px;font-weight:600;letter-spacing:.12em;text-transform:uppercase}
h1{margin:0 0 14px;color:var(--pc-text);font:600 24px/1.25 Inter,ui-sans-serif,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;letter-spacing:-.02em}
p{margin:0 0 12px}
p strong{color:var(--pc-text);font-weight:600}
small{display:block;margin:16px 0 22px;padding:12px 14px;background:var(--pc-surface-subtle);border:1px solid var(--pc-border);border-radius:8px;color:var(--pc-text);font:16px/1.45 ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;overflow-wrap:anywhere}
code{font:16px ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;color:var(--pc-text)}
button,a{font:inherit;-webkit-tap-highlight-color:transparent;touch-action:manipulation}
button{cursor:pointer;transition:background-color .15s,border-color .15s}
button:disabled{opacity:.6;cursor:wait}
a{color:var(--pc-accent);font-weight:500;text-underline-offset:3px}
a:hover{color:var(--pc-accent-hover)}
#approve,#signin{display:block;width:100%;padding:12px 18px;border:0;border-radius:8px;background:var(--pc-accent);color:var(--pc-accent-text);font-weight:600;text-align:center;text-decoration:none;box-shadow:0 1px 2px rgba(16,24,40,.08)}
#approve:hover,#signin:hover{background:var(--pc-accent-hover);color:var(--pc-accent-text)}
#deny{display:block;width:100%;margin:10px 0 0;padding:11px 18px;border:1px solid var(--pc-border-strong);border-radius:8px;background:var(--pc-surface);color:var(--pc-text);font-weight:500;text-align:center;text-decoration:none}
#deny:hover{background:var(--pc-surface-subtle)}
#message{margin:16px 0 0;padding:10px 12px;border-radius:8px;background:var(--pc-danger-soft);color:var(--pc-danger);white-space:pre-wrap}
#message:empty{display:none}
#signin+p,#message+p{margin:20px 0 0;padding-top:16px;border-top:1px solid var(--pc-border);text-align:center}
#connections{margin:0 0 20px;padding:0;list-style:none;border-top:1px solid var(--pc-border)}
#connections li{padding:14px 0;border-bottom:1px solid var(--pc-border);color:var(--pc-text)}
#connections li button,#reload{margin-top:8px;padding:9px 14px;border:1px solid var(--pc-border-strong);border-radius:8px;background:var(--pc-surface);color:var(--pc-text);font-weight:500}
#connections li button:hover,#reload:hover{background:var(--pc-surface-subtle)}
button:focus-visible,a:focus-visible{outline:2px solid var(--pc-accent);outline-offset:3px}
@media (max-width:480px){html{padding:16px 12px}body{padding:22px 18px 20px}}
@media (prefers-color-scheme:dark){:root{--pc-bg:#111518;--pc-surface:#181d21;--pc-surface-subtle:#20272d;--pc-border:#2c353d;--pc-border-strong:#3d4954;--pc-text:#eef2f5;--pc-text-muted:#98a6b3;--pc-accent:#4c9a76;--pc-accent-hover:#5db089;--pc-accent-text:#0c1712;--pc-danger:#f97066;--pc-danger-soft:#2e1717}body{box-shadow:0 1px 2px rgba(0,0,0,.3),0 16px 36px -12px rgba(0,0,0,.55)}}`

// OAuthScope is the one scope of the MCP endpoint. Connected clients store it,
// so it must never change after the first release.
const OAuthScope = "drop"

// HostedBudget is one hosted account's request budget. Clients may match the
// label in 429 responses, so it must never change after the first release.
var HostedBudget = appserver.HostedBudget{Label: "drop_requests", Burst: 600, PerSecond: 50}

// ReleaseMaxBytes caps one release upload (90 MiB, dropapi.MaxReleaseBytes):
// Cloudflare limits request bodies to 100 MB, and the public body limit sits
// just above it.
const ReleaseMaxBytes = dropapi.MaxReleaseBytes

// Observe lists the diagnostic labels of the MCP tools and the API route they
// call; anything else is reported as unknown. Diagnostics carry these fixed
// labels, statuses and counts only: never an argument, an operation's input
// or result, or an error message (a secret.set value never reaches them).
var Observe = mcpobserve.Policy{
	Tools:     []string{"drop_read", "drop_write"},
	APIRoutes: []string{"/api/drop/op"},
}

// Policy returns the accounts mode, public routes, maintenance reads, budgets
// and observability lists.
func Policy() appserver.Policy {
	return appserver.Policy{
		// Several accounts beside the owner; hosted mode only. Local serving
		// keeps exactly one account and is meant for developing the reader.
		Accounts:         appserver.AccountsMulti,
		AllowPublicUIDev: true,
		PublicRoute:      func(core.App) func(method, path string) bool { return PublicRoute },
		Maintenance: maintenance.Policy{
			ReadPosts: map[string]bool{},
			ReadGets:  map[string]bool{},
		},
		Observe:         Observe,
		OAuthScope:      OAuthScope,
		PublicBodyLimit: ReleaseMaxBytes + 2<<20,
		// Drop has no earlier schemas. A database whose migrations this
		// release does not ship is refused regardless.
		Legacy: appserver.LegacySchema{Migrations: []string{}, Tables: []string{}},
		Hosted: HostedBudget,
		// Hosted sign-ins last 30 days; the reader renews the token while in use.
		HostedSession: 30 * 24 * time.Hour,
	}
}
