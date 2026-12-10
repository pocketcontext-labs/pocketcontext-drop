package privateingress

import (
	"bytes"
	"html/template"
	"net/http"
	"strings"
)

const runnerNotFoundBody = "No app on this host answers for that hostname.\n"

type notFoundData struct {
	Host          string
	Domain        string
	ControlOrigin string
	SuggestedSlug string
}

var notFoundTemplate = template.Must(template.New("notfound").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>No app here yet · PocketContext Drop</title>
<style>
  :root {
    color-scheme: light dark;
    --bg: #f6f8f7;
    --panel: #ffffff;
    --ink: #11181c;
    --text: #2c3631;
    --muted: #5c6862;
    --border: #e3e8e5;
    --accent: #275d45;
    --accent-hover: #1f4c38;
    --accent-text: #ffffff;
    --lime: #e6f1eb;
    --lime-ink: #275d45;
    --console-bg: #11181c;
    --console-panel: #182125;
    --console-border: #263337;
    --console-text: #edf2f0;
    --console-muted: #93a39b;
    --shadow: 0 24px 60px -24px rgba(17, 24, 28, 0.16);
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --bg: #0f1412;
      --panel: #161d1a;
      --ink: #edf2f0;
      --text: #d7e1dc;
      --muted: #95a49d;
      --border: #26322d;
      --accent: #43a67b;
      --accent-hover: #52b88b;
      --accent-text: #0a1410;
      --lime: rgba(67, 166, 123, 0.18);
      --lime-ink: #64c49a;
      --console-bg: #0b0f0d;
      --console-panel: #121815;
      --console-border: #232e29;
      --shadow: 0 28px 70px -24px rgba(0, 0, 0, 0.65);
    }
  }
  * { box-sizing: border-box; }
  html, body { margin: 0; padding: 0; }
  body {
    min-height: 100vh;
    background:
      radial-gradient(900px 460px at 85% -5%, rgba(39, 93, 69, 0.08), transparent 62%),
      radial-gradient(700px 420px at 10% 105%, rgba(46, 73, 62, 0.12), transparent 60%),
      var(--bg);
    color: var(--text);
    font-family: ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
    line-height: 1.5;
    -webkit-font-smoothing: antialiased;
  }
  code, pre, .mono {
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  }
  a { color: inherit; }
  .shell {
    max-width: 1060px;
    margin: 0 auto;
    padding: 24px 20px 56px;
  }
  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    margin-bottom: 36px;
  }
  .brand {
    display: inline-flex;
    align-items: center;
    gap: 10px;
    text-decoration: none;
    color: var(--ink);
    font-weight: 700;
    font-size: 18px;
    letter-spacing: -0.02em;
  }
  .beta {
    font-size: 11px;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.08em;
    background: var(--lime);
    color: var(--lime-ink);
    padding: 3px 8px;
    border-radius: 999px;
  }
  .top-link {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 8px 14px;
    border-radius: 9px;
    border: 1px solid var(--border);
    background: var(--panel);
    text-decoration: none;
    font-size: 14px;
    font-weight: 600;
    color: var(--ink);
    transition: transform 0.15s ease, border-color 0.15s ease;
  }
  .top-link:hover { border-color: var(--accent); transform: translateY(-1px); }

  .hero {
    display: grid;
    grid-template-columns: minmax(0, 1.05fr) minmax(0, 1fr);
    gap: 28px;
    align-items: start;
  }
  @media (max-width: 860px) {
    .hero { grid-template-columns: 1fr; }
  }
  .status-pill {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 5px 12px;
    border-radius: 999px;
    background: var(--panel);
    border: 1px solid var(--border);
    font-size: 12.5px;
    font-weight: 600;
    color: var(--muted);
    margin-bottom: 16px;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #d97706;
    box-shadow: 0 0 0 0 rgba(217, 119, 6, 0.5);
    animation: pulse 2.2s ease-out infinite;
  }
  .dot.live { background: #43a67b; box-shadow: 0 0 0 0 rgba(67, 166, 123, 0.55); }
  .dot.sleep { background: #64748b; animation: none; }
  @keyframes pulse {
    0% { box-shadow: 0 0 0 0 rgba(217, 119, 6, 0.45); }
    70% { box-shadow: 0 0 0 8px rgba(217, 119, 6, 0); }
    100% { box-shadow: 0 0 0 0 rgba(217, 119, 6, 0); }
  }
  h1 {
    margin: 0 0 14px;
    font-size: clamp(28px, 4.2vw, 42px);
    line-height: 1.1;
    letter-spacing: -0.03em;
    color: var(--ink);
  }
  .host-chip {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    max-width: 100%;
    padding: 8px 12px;
    margin: 2px 0 16px;
    border-radius: 10px;
    background: var(--panel);
    border: 1px solid var(--border);
    font-size: 13.5px;
    color: var(--ink);
    word-break: break-all;
  }
  .host-chip span.code-tag {
    font-size: 11px;
    font-weight: 700;
    padding: 2px 6px;
    border-radius: 5px;
    background: rgba(217, 119, 6, 0.14);
    color: #b45309;
    flex-shrink: 0;
  }
  @media (prefers-color-scheme: dark) {
    .host-chip span.code-tag { color: #fbbf24; }
  }
  .lead {
    margin: 0 0 24px;
    font-size: 16px;
    color: var(--muted);
    max-width: 48ch;
  }
  .cta-row {
    display: flex;
    flex-wrap: wrap;
    gap: 12px;
    margin-bottom: 28px;
  }
  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
    padding: 12px 18px;
    border-radius: 10px;
    font-size: 15px;
    font-weight: 600;
    text-decoration: none;
    cursor: pointer;
    border: 1px solid transparent;
    transition: transform 0.15s ease, background-color 0.15s ease, border-color 0.15s ease;
  }
  .btn:active { transform: translateY(0); }
  .btn-primary {
    background: var(--accent);
    color: var(--accent-text);
  }
  .btn-primary:hover { background: var(--accent-hover); transform: translateY(-1px); }
  .btn-secondary {
    background: var(--panel);
    border-color: var(--border);
    color: var(--ink);
  }
  .btn-secondary:hover { border-color: var(--accent); transform: translateY(-1px); }

  .pillars {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
  }
  @media (max-width: 520px) {
    .pillars { grid-template-columns: 1fr; }
  }
  .pillar {
    text-align: left;
    padding: 12px 14px;
    border-radius: 12px;
    border: 1px solid var(--border);
    background: var(--panel);
    cursor: pointer;
    transition: border-color 0.15s ease, transform 0.15s ease, background-color 0.15s ease;
    color: inherit;
    font: inherit;
  }
  .pillar:hover { border-color: var(--accent); transform: translateY(-1px); }
  .pillar[aria-pressed="true"] {
    border-color: var(--accent);
    box-shadow: inset 0 0 0 1px var(--accent);
  }
  .pillar strong {
    display: block;
    font-size: 13.5px;
    color: var(--ink);
    margin-bottom: 3px;
  }
  .pillar span {
    display: block;
    font-size: 12.5px;
    color: var(--muted);
    line-height: 1.4;
  }

  /* Interactive MicroVM Sandbox */
  .sandbox {
    position: relative;
    border-radius: 18px;
    background: var(--console-bg);
    border: 1px solid var(--console-border);
    color: var(--console-text);
    padding: 20px;
    box-shadow: var(--shadow);
    overflow: hidden;
  }
  .sandbox::before {
    content: "";
    position: absolute;
    inset: 0;
    pointer-events: none;
    background: radial-gradient(360px circle at var(--mx, 75%) var(--my, 20%), rgba(67, 166, 123, 0.14), transparent 65%);
    opacity: 0.9;
  }
  .sandbox > * { position: relative; z-index: 1; }
  .sandbox-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding-bottom: 14px;
    border-bottom: 1px solid var(--console-border);
    margin-bottom: 16px;
  }
  .sandbox-title {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
    font-weight: 700;
    letter-spacing: 0.02em;
    color: var(--console-text);
  }
  .badge-state {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 4px 10px;
    border-radius: 999px;
    background: var(--console-panel);
    border: 1px solid var(--console-border);
    font-size: 12px;
    font-weight: 600;
    color: var(--console-muted);
  }
  .app-choices {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 8px;
    margin-bottom: 14px;
  }
  .app-choice {
    padding: 10px 8px;
    border-radius: 10px;
    border: 1px solid var(--console-border);
    background: var(--console-panel);
    color: var(--console-text);
    cursor: pointer;
    text-align: left;
    font: inherit;
    transition: border-color 0.15s ease, background-color 0.15s ease;
  }
  .app-choice:hover { border-color: rgba(67, 166, 123, 0.55); }
  .app-choice[aria-pressed="true"] {
    border-color: var(--lime);
    background: rgba(67, 166, 123, 0.14);
  }
  .app-choice strong { display: block; font-size: 13px; color: #fff; }
  .app-choice small { display: block; font-size: 11px; color: var(--console-muted); margin-top: 2px; }

  .url-builder {
    display: flex;
    align-items: center;
    gap: 0;
    border-radius: 10px;
    border: 1px solid var(--console-border);
    background: #080f0b;
    padding: 4px 4px 4px 12px;
    margin-bottom: 14px;
  }
  .url-prefix {
    font-size: 12.5px;
    color: var(--console-muted);
    user-select: none;
  }
  .slug-input {
    flex: 1;
    min-width: 70px;
    border: 0;
    background: transparent;
    color: var(--lime);
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 13.5px;
    font-weight: 600;
    outline: none;
    padding: 6px 2px;
  }
  .url-suffix {
    font-size: 12.5px;
    color: var(--console-muted);
    padding-right: 8px;
    user-select: none;
  }
  .sim-btn {
    border: 0;
    border-radius: 8px;
    background: var(--lime);
    color: var(--lime-ink);
    font: inherit;
    font-size: 13px;
    font-weight: 700;
    padding: 8px 13px;
    cursor: pointer;
    white-space: nowrap;
    transition: filter 0.15s ease, transform 0.1s ease;
  }
  .sim-btn:hover { filter: brightness(1.06); }
  .sim-btn:disabled { opacity: 0.55; cursor: default; }

  .terminal {
    background: #070d0a;
    border: 1px solid var(--console-border);
    border-radius: 12px;
    padding: 13px 14px;
    min-height: 158px;
    font-size: 12.5px;
    line-height: 1.65;
    color: var(--console-muted);
    margin-bottom: 14px;
    overflow-x: auto;
  }
  .log-line { display: flex; gap: 8px; }
  .log-line .t { color: #5f7a6a; user-select: none; flex-shrink: 0; }
  .log-line .ok { color: var(--lime); font-weight: 600; }
  .log-line .warn { color: #fbbf24; }
  .log-line .hi { color: #ffffff; }

  .meter-bar {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 8px;
    margin-bottom: 14px;
  }
  .meter {
    background: var(--console-panel);
    border: 1px solid var(--console-border);
    border-radius: 10px;
    padding: 9px 10px;
  }
  .meter small {
    display: block;
    font-size: 11px;
    color: var(--console-muted);
  }
  .meter strong {
    display: block;
    font-size: 14px;
    color: #ffffff;
    margin-top: 2px;
  }
  .meter strong.zero { color: var(--lime); }

  .sim-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }
  .sim-chip {
    border: 1px solid var(--console-border);
    background: var(--console-panel);
    color: var(--console-text);
    border-radius: 8px;
    padding: 7px 11px;
    font: inherit;
    font-size: 12.5px;
    font-weight: 600;
    cursor: pointer;
    transition: border-color 0.15s ease, background-color 0.15s ease;
  }
  .sim-chip:hover:not(:disabled) { border-color: var(--lime); }
  .sim-chip:disabled { opacity: 0.4; cursor: not-allowed; }
  .sim-launch {
    margin-left: auto;
    color: var(--lime);
    font-size: 12.5px;
    font-weight: 700;
    text-decoration: none;
  }
  .sim-launch:hover { text-decoration: underline; }

  .detail-note {
    margin-top: 14px;
    padding: 12px 14px;
    border-radius: 12px;
    background: var(--panel);
    border: 1px solid var(--border);
    font-size: 13.5px;
    color: var(--text);
  }
  .detail-note strong { color: var(--ink); }

  .footer {
    margin-top: 40px;
    padding-top: 18px;
    border-top: 1px solid var(--border);
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    gap: 12px;
    font-size: 13px;
    color: var(--muted);
  }
  .footer a { text-decoration: none; font-weight: 600; }
  .footer a:hover { text-decoration: underline; }

  @media (prefers-reduced-motion: reduce) {
    .dot { animation: none; }
    .btn, .pillar, .top-link { transition: none; }
  }
</style>
</head>
<body data-host="{{.Host}}" data-domain="{{.Domain}}" data-control="{{.ControlOrigin}}">
<div class="shell">
  <header class="topbar">
    <a class="brand" href="{{.ControlOrigin}}">
      <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32" width="30" height="30" aria-hidden="true">
        <rect x="2" y="2" width="28" height="28" rx="8" fill="#275d45"/>
        <path d="M16 6.2C16 6.2 10.6 12.7 10.6 16.6a5.4 5.4 0 0 0 10.8 0C21.4 12.7 16 6.2 16 6.2Z" fill="#ffffff"/>
        <rect x="8.8" y="23.4" width="10.4" height="2.4" rx="1.2" fill="#ffffff" opacity="0.8"/>
        <circle cx="22.1" cy="24.6" r="1.5" fill="#ffffff"/>
      </svg>
      <span>PocketContext Drop</span>
      <span class="beta">Beta</span>
    </a>
    <a class="top-link" href="{{.ControlOrigin}}">Open Drop &rarr;</a>
  </header>

  <main class="hero">
    <section>
      <div class="status-pill">
        <span class="dot" aria-hidden="true"></span>
        <span>404 · Route unassigned</span>
      </div>
      <h1>No app is live at this address — yet.</h1>
      <div class="host-chip mono">
        <span class="code-tag">404</span>
        <span>https://{{.Host}}</span>
      </div>
      <p class="lead">
        This domain is powered by <strong>PocketContext Drop</strong> — an instant hosting platform that runs isolated single-binary apps and AI-native workspaces in Firecracker microVMs. Apps wake in milliseconds, sleep at zero compute cost, and stay backed up automatically.
      </p>
      <div class="cta-row">
        <a class="btn btn-primary" href="{{.ControlOrigin}}">Try PocketContext Drop &rarr;</a>
        <a class="btn btn-secondary" href="https://www.pocketcontext.com" rel="noopener">What is PocketContext?</a>
      </div>

      <div class="pillars" role="group" aria-label="Platform highlights">
        <button type="button" class="pillar" data-pillar="vm" aria-pressed="true">
          <strong>Firecracker microVMs</strong>
          <span>Dedicated kernel, memory &amp; volume per app.</span>
        </button>
        <button type="button" class="pillar" data-pillar="sleep" aria-pressed="false">
          <strong>Sleep-to-zero billing</strong>
          <span>Sleeping apps consume 0 compute credits.</span>
        </button>
        <button type="button" class="pillar" data-pillar="mcp" aria-pressed="false">
          <strong>Built for AI &amp; MCP</strong>
          <span>Connect assistants over OAuth MCP in one click.</span>
        </button>
        <button type="button" class="pillar" data-pillar="backup" aria-pressed="false">
          <strong>Portable backups</strong>
          <span>Scheduled snapshots &amp; ZIP restore anywhere.</span>
        </button>
      </div>
      <div id="pillar-detail" class="detail-note" aria-live="polite">
        <strong>Firecracker microVMs:</strong> Every app runs inside its own hardware-virtualized Linux microVM with a private disk volume and automatic HTTPS — no noisy neighbors or shared containers.
      </div>
    </section>

    <section class="sandbox" id="sandbox" aria-label="Interactive Drop simulator">
      <div class="sandbox-head">
        <div class="sandbox-title">Interactive microVM preview</div>
        <div class="badge-state" id="vm-badge">
          <span class="dot" id="vm-dot" aria-hidden="true"></span>
          <span id="vm-state">Empty slot</span>
        </div>
      </div>

      <div class="app-choices" role="group" aria-label="Choose an app template">
        <button type="button" class="app-choice" data-app="crew" aria-pressed="true">
          <strong>Crew</strong>
          <small>AI team workspace</small>
        </button>
        <button type="button" class="app-choice" data-app="atlas" aria-pressed="false">
          <strong>Atlas</strong>
          <small>Knowledge base</small>
        </button>
        <button type="button" class="app-choice" data-app="binary" aria-pressed="false">
          <strong>Custom</strong>
          <small>Static Linux ELF</small>
        </button>
      </div>

      <form class="url-builder" id="sim-form">
        <span class="url-prefix mono">https://</span>
        <input class="slug-input" id="slug-input" type="text" value="{{.SuggestedSlug}}" maxlength="32" aria-label="Simulated app subdomain" spellcheck="false" autocomplete="off">
        <span class="url-suffix mono">.{{.Domain}}</span>
        <button class="sim-btn" id="deploy-btn" type="submit">Simulate deploy</button>
      </form>

      <div class="terminal mono" id="terminal" aria-live="polite"></div>

      <div class="meter-bar">
        <div class="meter">
          <small>Compute rate</small>
          <strong id="m-rate" class="zero">0 credits/h</strong>
        </div>
        <div class="meter">
          <small>Wake latency</small>
          <strong id="m-wake">&mdash;</strong>
        </div>
        <div class="meter">
          <small>Backups</small>
          <strong id="m-backup">Ready</strong>
        </div>
      </div>

      <div class="sim-actions">
        <button type="button" class="sim-chip" id="btn-ping" disabled>Send HTTP request</button>
        <button type="button" class="sim-chip" id="btn-sleep" disabled>Put to sleep</button>
        <button type="button" class="sim-chip" id="btn-backup" disabled>Capture backup</button>
        <a class="sim-launch" href="{{.ControlOrigin}}">Launch for real &rarr;</a>
      </div>
    </section>
  </main>

  <footer class="footer">
    <span>PocketContext Drop &middot; Isolated microVM hosting for single-binary apps</span>
    <span>
      <a href="{{.ControlOrigin}}">Sign in to Drop</a> &middot;
      <a href="https://www.pocketcontext.com" rel="noopener">pocketcontext.com</a>
    </span>
  </footer>
</div>

<script>
(function () {
  var body = document.body;
  var host = body.getAttribute("data-host") || "";
  var domain = body.getAttribute("data-domain") || "";

  var sandbox = document.getElementById("sandbox");
  if (sandbox) {
    sandbox.addEventListener("pointermove", function (e) {
      var r = sandbox.getBoundingClientRect();
      sandbox.style.setProperty("--mx", ((e.clientX - r.left) / r.width * 100).toFixed(1) + "%");
      sandbox.style.setProperty("--my", ((e.clientY - r.top) / r.height * 100).toFixed(1) + "%");
    });
  }

  var pillarCopy = {
    vm: ["Firecracker microVMs:", "Every app runs inside its own hardware-virtualized Linux microVM with a private disk volume and automatic HTTPS \u2014 no noisy neighbors or shared containers."],
    sleep: ["Sleep-to-zero billing:", "When traffic stops, Drop snapshots RAM to disk and pauses the microVM. Sleeping apps use zero compute credits, and the next HTTP request wakes them automatically."],
    mcp: ["Built for AI & MCP:", "Every workspace and the Drop control plane speak OAuth MCP, letting coding agents and assistants inspect status, run backups, or deploy releases safely."],
    backup: ["Portable backups:", "Enable automatic daily backups or trigger one-click ZIP exports you can restore into a new app or move to self-hosted hardware anytime."]
  };
  var detailEl = document.getElementById("pillar-detail");
  document.querySelectorAll(".pillar").forEach(function (btn) {
    btn.addEventListener("click", function () {
      document.querySelectorAll(".pillar").forEach(function (b) { b.setAttribute("aria-pressed", "false"); });
      btn.setAttribute("aria-pressed", "true");
      var entry = pillarCopy[btn.getAttribute("data-pillar")];
      if (entry && detailEl) {
        detailEl.textContent = "";
        var strong = document.createElement("strong");
        strong.textContent = entry[0] + " ";
        detailEl.appendChild(strong);
        detailEl.appendChild(document.createTextNode(entry[1]));
      }
    });
  });

  var apps = {
    crew: { label: "Crew", mem: "512 MiB", rate: "2 credits/h", port: 8080 },
    atlas: { label: "Atlas", mem: "256 MiB", rate: "1 credit/h", port: 8080 },
    binary: { label: "Custom ELF", mem: "256 MiB", rate: "1 credit/h", port: 8080 }
  };
  var selectedApp = "crew";
  var deployed = false;
  var awake = false;
  var busy = false;
  var backupsCount = 0;

  var terminal = document.getElementById("terminal");
  var slugInput = document.getElementById("slug-input");
  var deployBtn = document.getElementById("deploy-btn");
  var vmState = document.getElementById("vm-state");
  var vmDot = document.getElementById("vm-dot");
  var mRate = document.getElementById("m-rate");
  var mWake = document.getElementById("m-wake");
  var mBackup = document.getElementById("m-backup");
  var btnPing = document.getElementById("btn-ping");
  var btnSleep = document.getElementById("btn-sleep");
  var btnBackup = document.getElementById("btn-backup");

  function cleanSlug(raw) {
    var s = (raw || "").toLowerCase().replace(/[^a-z0-9-]+/g, "-").replace(/^-+|-+$/g, "");
    return s || "my-app";
  }

  function nowStamp() {
    var d = new Date();
    return d.toTimeString().slice(0, 8);
  }

  function logLine(text, tone) {
    var row = document.createElement("div");
    row.className = "log-line";
    var t = document.createElement("span");
    t.className = "t";
    t.textContent = nowStamp();
    var msg = document.createElement("span");
    if (tone) msg.className = tone;
    msg.textContent = text;
    row.appendChild(t);
    row.appendChild(msg);
    terminal.appendChild(row);
    while (terminal.children.length > 7) terminal.removeChild(terminal.firstChild);
  }

  function setStatus(label, mode) {
    vmState.textContent = label;
    vmDot.className = "dot" + (mode ? " " + mode : "");
  }

  function syncControls() {
    deployBtn.disabled = busy;
    btnPing.disabled = busy || !deployed;
    btnSleep.disabled = busy || !deployed || !awake;
    btnBackup.disabled = busy || !deployed;
  }

  logLine("GET https://" + host + " -> 404 (no microVM bound to this route)", "warn");
  logLine("Pick a template above and click \"Simulate deploy\" to see Drop in action.", "");

  document.querySelectorAll(".app-choice").forEach(function (btn) {
    btn.addEventListener("click", function () {
      document.querySelectorAll(".app-choice").forEach(function (b) { b.setAttribute("aria-pressed", "false"); });
      btn.setAttribute("aria-pressed", "true");
      selectedApp = btn.getAttribute("data-app") || "crew";
      if (!deployed) {
        logLine("Selected template: " + apps[selectedApp].label + " (" + apps[selectedApp].mem + ", sleep-to-zero).", "hi");
      }
    });
  });

  document.getElementById("sim-form").addEventListener("submit", function (e) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    deployed = false;
    awake = false;
    syncControls();
    var slug = cleanSlug(slugInput.value);
    slugInput.value = slug;
    var spec = apps[selectedApp];
    var fqdn = domain ? (slug + "." + domain) : slug;
    terminal.textContent = "";
    setStatus("Provisioning\u2026", "");
    mRate.textContent = "0 credits/h";
    mRate.className = "zero";
    mWake.textContent = "\u2026";

    var steps = [
      [0, "Booting Firecracker microVM (" + spec.label + " \u00b7 " + spec.mem + " RAM)\u2026", "hi"],
      [380, "Attaching encrypted volume & Litestream replica\u2026", ""],
      [760, "Binding HTTPS ingress -> https://" + fqdn, ""],
      [1140, "Healthy on :" + spec.port + " \u2014 200 OK ready in 310 ms!", "ok"]
    ];
    steps.forEach(function (step, idx) {
      setTimeout(function () {
        logLine(step[1], step[2]);
        if (idx === steps.length - 1) {
          busy = false;
          deployed = true;
          awake = true;
          setStatus("Running", "live");
          mRate.textContent = spec.rate;
          mRate.className = "";
          mWake.textContent = "310 ms";
          deployBtn.textContent = "Redeploy";
          syncControls();
        }
      }, step[0]);
    });
  });

  btnPing.addEventListener("click", function () {
    if (busy || !deployed) return;
    var slug = cleanSlug(slugInput.value);
    var fqdn = domain ? (slug + "." + domain) : slug;
    var spec = apps[selectedApp];
    if (!awake) {
      busy = true;
      syncControls();
      setStatus("Waking\u2026", "");
      logLine("GET https://" + fqdn + "/ -> restoring snapshot\u2026", "warn");
      setTimeout(function () {
        busy = false;
        awake = true;
        setStatus("Running", "live");
        mRate.textContent = spec.rate;
        mRate.className = "";
        mWake.textContent = "284 ms";
        logLine("200 OK in 284 ms (microVM resumed seamlessly)", "ok");
        syncControls();
      }, 320);
    } else {
      mWake.textContent = "14 ms";
      logLine("GET https://" + fqdn + "/ -> 200 OK in 14 ms (warm)", "ok");
    }
  });

  btnSleep.addEventListener("click", function () {
    if (busy || !deployed || !awake) return;
    awake = false;
    setStatus("Sleeping", "sleep");
    mRate.textContent = "0 credits/h";
    mRate.className = "zero";
    mWake.textContent = "On request";
    logLine("Idle timeout reached -> memory snapshotted, compute paused (0 credits/h).", "hi");
    syncControls();
  });

  btnBackup.addEventListener("click", function () {
    if (busy || !deployed) return;
    backupsCount += 1;
    mBackup.textContent = backupsCount + (backupsCount === 1 ? " archive" : " archives");
    logLine("Captured portable drop-backup/v1 archive #" + backupsCount + " (SHA-256 verified).", "ok");
  });
})();
</script>
</body>
</html>
`))

func wantsHTML(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	path := r.URL.Path
	if path == "/api" || strings.HasPrefix(path, "/api/") ||
		path == "/mcp" || strings.HasPrefix(path, "/mcp/") ||
		path == "/up" || path == "/healthz" {
		return false
	}
	for _, header := range r.Header.Values("Accept") {
		if strings.Contains(strings.ToLower(header), "text/html") {
			return true
		}
	}
	return false
}

func suggestedSlugFor(host, domain string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	if prefix, ok := strings.CutSuffix(h, "."+domain); ok && prefix != "" && !strings.Contains(prefix, ".") {
		return prefix
	}
	return "my-workspace"
}

func renderNotFoundHTML(host, domain, controlOrigin string) []byte {
	displayHost := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(displayHost, ':'); i >= 0 {
		displayHost = displayHost[:i]
	}
	if displayHost == "" {
		displayHost = domain
	}
	var buf bytes.Buffer
	_ = notFoundTemplate.Execute(&buf, notFoundData{
		Host:          displayHost,
		Domain:        domain,
		ControlOrigin: controlOrigin,
		SuggestedSlug: suggestedSlugFor(displayHost, domain),
	})
	return buf.Bytes()
}

func writeNotFoundPage(w http.ResponseWriter, r *http.Request, domain, controlOrigin string) {
	if !wantsHTML(r) {
		http.NotFound(w, r)
		return
	}
	body := renderNotFoundHTML(r.Host, domain, controlOrigin)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusNotFound)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
