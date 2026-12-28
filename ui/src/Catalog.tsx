import { AppLimitBanner, getAppLimitState } from "./AppLimitBanner";
import PrivateBuildSource, { type Build } from "./PrivateBuildSource";
import "./private-create.css";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import OpenArrow from "./OpenArrow";
import { useEffect, useState } from "react";
import { op, type App, type MeCredits } from "./dropApi";
import { message } from "./errors";
import { markDeploymentStarted, RuntimeSpinner } from "./RuntimeState";
import { appHash, viewHashes } from "./routes";
import { ENTERPRISE_BUILDER_ROLE_HASH, ENTERPRISE_TRIAL_URL } from "./FlowPage";
import { Workflow } from "lucide-react";

export { OfficialReleases } from "./AdminReleases";
export { OfficialWorkspace, WorkspaceDetail } from "./WorkspaceDetail";

export type Published = {
  prefix?: string;
  minimum_multiplier: number;
  commit_url?: string;
  built_by?: string;
  archived?: boolean;
  product: string;
  display_name?: string;
  summary?: string;
  version: string;
  sha256: string;
  size_bytes: number;
  published: number;
};

export type Catalog = { releases: Published[] };

export function productName(id: string) {
  return id.split("-").map((word) => word.charAt(0).toUpperCase() + word.slice(1)).join(" ");
}

type CatalogGuide = {
  displayName: string;
  category: string;
  tagline: string;
  description: string;
  highlights: string[];
  docsUrl: string;
  icon: "atlas" | "crew" | "echo" | "forms" | "links" | "mail" | "pulse" | "sites" | "wire";
};

const officialGuides: Record<string, CatalogGuide> = {
  atlas: {
    displayName: "PocketContext Atlas",
    category: "Knowledge base",
    tagline: "Your knowledge base, with receipts.",
    description:
      "Turn scattered notes and project files into cited pages you own. Your AI agents connect the dots across sources and show where every answer came from.",
    highlights: [
      "Cited pages linked back to your original notes and files",
      "Full-text search and read-only SQL via MCP, CLI, or skill",
      "Private and portable — read from desktop or mobile",
    ],
    docsUrl: "https://www.pocketcontext.com/atlas/",
    icon: "atlas",
  },
  crew: {
    displayName: "PocketContext Crew",
    category: "AI agent board",
    tagline: "One board for you and your AI agents.",
    description:
      "Write down what your agents should know, once. Put work on a shared board — agents pick it up, read your notes, and bring drafts back to you so nothing goes out without your approval.",
    highlights: [
      "Versioned notes in folders so every agent shares context",
      "Task board with columns, comments, files, and screenshots",
      "Human review queue where finished drafts wait for your say",
    ],
    docsUrl: "https://www.pocketcontext.com/crew/",
    icon: "crew",
  },
  forms: {
    displayName: "PocketContext Forms",
    category: "Conversational forms",
    tagline: "Conversational forms, owned by you.",
    description:
      "Build clean one-question-at-a-time forms, publish public links or embeds, and track completion and drop-off. Your AI agents can draft, publish, and query responses directly.",
    highlights: [
      "9 screen types, 9 themes, live preview, and iframe embeds",
      "Step-by-step response saving with drop-off analytics and CSV export",
      "Draft, publish, and query responses via MCP, CLI, or read-only SQL",
    ],
    docsUrl: "https://www.pocketcontext.com/forms/",
    icon: "forms",
  },
  links: {
    displayName: "PocketContext Links",
    category: "Short links & analytics",
    tagline: "Branded short links with real-time click analytics.",
    description:
      "Create short links on your custom domain with QR codes, UTM templates, password protection, expiration, geo/device targeting, custom OG cards, and privacy-first click analytics.",
    highlights: [
      "Dedicated custom short-link domain with configurable root, 404, and expiry redirects",
      "Real-time click analytics by country, device, OS, browser, referrer, UTM, and QR scans",
      "Manage short links and query click data via the Links app, CLI, MCP, or read-only SQL",
    ],
    docsUrl: "https://www.pocketcontext.com/links/",
    icon: "links",
  },
  sites: {
    displayName: "PocketContext Sites",
    category: "Static sites & analytics",
    tagline: "Static websites with first-party analytics and forms.",
    description:
      "Host static websites exclusively on your own custom domain (your Drop URL stays private for the Sites app & MCP) with immutable releases, 1-click rollbacks, cookie-free SQLite analytics, built-in contact form endpoints, and a drag-and-drop media library.",
    highlights: [
      "Custom domain required to serve publicly — preview locally with your agent; Drop URL is the private Sites app & MCP only",
      "First-party cookie-free analytics with live visitors, pages, country, and referrers",
      "Built-in contact form inbox and MCP OAuth 2.1 for AI-native publishing",
    ],
    docsUrl: "https://www.pocketcontext.com/sites/",
    icon: "sites",
  },
  echo: {
    displayName: "PocketContext Echo",
    category: "Mirror · WhatsApp",
    tagline: "Your WhatsApp Web conversations, searchable by AI.",
    description:
      "Passively mirror WhatsApp Web chats as you browse and backfill full chat histories from standard .txt exports. Everything is indexed in your private SQLite FTS5 archive and exposed over OAuth 2.1 MCP.",
    highlights: [
      "Passive Chrome extension capture — no phone bridges or risky automation",
      "Import standard WhatsApp .txt chat exports with duplicate protection",
      "Instant SQLite FTS5 search and read-only SQL via UI, API, or MCP",
    ],
    docsUrl: "https://www.pocketcontext.com/echo/",
    icon: "echo",
  },
  wire: {
    displayName: "PocketContext Wire",
    category: "Mirror · Telegram",
    tagline: "Your Telegram Web archive, indexed in SQLite FTS5.",
    description:
      "Passively mirror Telegram Web chats, channels, and threads as you read, and backfill years of history from Telegram Desktop result.json exports — searchable via SQLite FTS5 and OAuth 2.1 MCP.",
    highlights: [
      "Passive Chrome extension captures active chats, channels, and replies",
      "Deterministic Telegram Desktop result.json backfill with deduplication",
      "Instant SQLite FTS5 search and read-only SQL via UI, API, or MCP",
    ],
    docsUrl: "https://www.pocketcontext.com/wire/",
    icon: "wire",
  },
  pulse: {
    displayName: "PocketContext Pulse",
    category: "Mirror · LinkedIn",
    tagline: "Your LinkedIn memory archive, searchable by SQL & AI.",
    description:
      "Passively mirror LinkedIn posts, profiles, messages, and network updates as you browse, with opt-in rate-limited Autopilot and official CSV archive backfill — indexed in SQLite FTS5 for your AI agents.",
    highlights: [
      "Passive Chrome extension capture plus opt-in rate-limited Autopilot",
      "Import official LinkedIn CSV exports for connections, messages, and posts",
      "Full-text FTS5 search and read-only SQL via UI, API, or OAuth 2.1 MCP",
    ],
    docsUrl: "https://www.pocketcontext.com/pulse/",
    icon: "pulse",
  },
  mail: {
    displayName: "PocketContext Mail",
    category: "Mirror · Gmail",
    tagline: "Your Gmail Web archive with explicit ON/OFF control.",
    description:
      "Passively mirror Gmail Web threads into your own single-binary SQLite FTS5 archive with an explicit ON/OFF Autopilot toggle — no brittle IMAP credentials or third-party cloud inbox access.",
    highlights: [
      "Passive Gmail Web Chrome extension with an explicit ON/OFF Autopilot switch",
      "Structured thread, sender, and body indexing with SQLite FTS5 ranking",
      "Scoped AI agent access and read-only SQL via UI, API, or OAuth 2.1 MCP",
    ],
    docsUrl: "https://www.pocketcontext.com/mail/",
    icon: "mail",
  },
};

export type KnownCatalogProduct = {
  product: string;
  displayName: string;
  shortName: string;
  tagline: string;
  icon: CatalogGuide["icon"];
};

/**
 * Returns trusted metadata only for known official PocketContext apps.
 * Unknown URL slugs return null so unauthenticated pages never echo untrusted text.
 */
export function knownCatalogProduct(product: string): KnownCatalogProduct | null {
  const guide = officialGuides[product];
  if (!guide) return null;
  return {
    product,
    displayName: guide.displayName,
    shortName: productName(product),
    tagline: guide.tagline,
    icon: guide.icon,
  };
}

export function CatalogAppIcon({ kind }: { kind?: CatalogGuide["icon"] }) {
  return (
    <span className="catalog-icon" aria-hidden="true">
      {kind === "atlas" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="8" width="8" height="16" rx="2.2" fill="var(--pc-accent-text)" />
          <rect x="17" y="8" width="8" height="10" rx="2.2" fill="var(--pc-accent-text)" opacity="0.86" />
          <rect x="17" y="20" width="3.5" height="4" rx="1.4" fill="var(--pc-accent-text)" opacity="0.72" />
          <circle cx="23" cy="22" r="2.2" fill="var(--pc-accent-text)" />
        </svg>
      ) : kind === "crew" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="8" width="5" height="16" rx="2" fill="var(--pc-accent-text)" />
          <rect x="13.5" y="8" width="5" height="11" rx="2" fill="var(--pc-accent-text)" opacity="0.86" />
          <rect x="20" y="8" width="5" height="7" rx="2" fill="var(--pc-accent-text)" opacity="0.72" />
          <circle cx="22.5" cy="21" r="2.3" fill="var(--pc-accent-text)" />
        </svg>
      ) : kind === "forms" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="8" y="9" width="16" height="2.8" rx="1.4" fill="var(--pc-accent-text)" />
          <rect x="8" y="14.6" width="11" height="2.8" rx="1.4" fill="var(--pc-accent-text)" opacity="0.85" />
          <rect x="8" y="20.2" width="7" height="2.8" rx="1.4" fill="var(--pc-accent-text)" opacity="0.7" />
          <circle cx="22" cy="21.6" r="2.2" fill="var(--pc-accent-text)" />
        </svg>
      ) : kind === "links" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="7" width="8" height="8" rx="2.2" fill="var(--pc-accent-text)" />
          <rect x="17" y="7" width="8" height="12" rx="2.2" fill="var(--pc-accent-text)" opacity="0.88" />
          <rect x="7" y="17" width="8" height="8" rx="2.2" fill="var(--pc-accent-text)" opacity="0.72" />
          <rect x="17" y="21" width="8" height="4" rx="1.8" fill="var(--pc-accent-text)" opacity="0.95" />
        </svg>
      ) : kind === "sites" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="6" y="7" width="20" height="4.5" rx="1.5" fill="var(--pc-accent-text)" opacity="0.95" />
          <rect x="6" y="14" width="12" height="11" rx="2" fill="var(--pc-accent-text)" />
          <rect x="20" y="14" width="6" height="11" rx="2" fill="var(--pc-accent-text)" opacity="0.65" />
        </svg>
      ) : kind === "echo" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path
            d="M9.78 20.23A8.8 7.4 0 1 1 12.7 21.86L7.6 23.8Z"
            fill="var(--pc-accent-text)"
          />
          <circle cx="12.2" cy="15" r="1.4" fill="var(--pc-accent)" />
          <circle cx="16" cy="15" r="1.4" fill="var(--pc-accent)" />
          <circle cx="19.8" cy="15" r="1.4" fill="var(--pc-accent)" />
        </svg>
      ) : kind === "wire" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path d="M24.8 8.2 6.8 15.1l6.6 2.5Z" fill="var(--pc-accent-text)" />
          <path d="M24.8 8.2 13.4 17.6l3 6.6Z" fill="var(--pc-accent-text)" opacity="0.82" />
          <path d="M13.4 17.6 21.2 11.4" stroke="var(--pc-accent)" strokeWidth="1.4" strokeLinecap="round" />
        </svg>
      ) : kind === "pulse" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path
            d="M10 11h12M10 11l6 10.5M22 11l-6 10.5"
            stroke="var(--pc-accent-text)"
            strokeWidth="2.1"
            strokeLinecap="round"
            opacity="0.72"
          />
          <circle cx="10" cy="11" r="3.2" fill="var(--pc-accent-text)" />
          <circle cx="22" cy="11" r="3.2" fill="var(--pc-accent-text)" opacity="0.86" />
          <circle cx="16" cy="21.5" r="3.5" fill="var(--pc-accent-text)" />
        </svg>
      ) : kind === "mail" ? (
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="6.5" y="9.5" width="19" height="13" rx="2.6" fill="var(--pc-accent-text)" opacity="0.92" />
          <path
            d="M7.6 10.7 16 17.2l8.4-6.5"
            fill="none"
            stroke="var(--pc-accent)"
            strokeWidth="2.1"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      ) : (
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
          <path d="M12 3 4 7.5v9L12 21l8-4.5v-9L12 3Z" />
          <path d="M12 12 4 7.5M12 12l8-4.5M12 12v9" />
        </svg>
      )}
    </span>
  );
}

function catalogPresentation(r: Published) {
  const guide = officialGuides[r.product];
  const title = r.display_name || guide?.displayName || productName(r.product);
  const category = guide?.category ?? "Hosted app";
  const tagline = guide?.tagline ?? "";
  // Prefer the richer guide copy for known PocketContext apps when a release
  // ships only a terse manifest summary (or none); always show custom manifest
  // summaries for other catalog apps.
  const description = guide
    ? guide.description
    : r.summary || "Official hosted app ready to launch on PocketContext Drop.";
  const highlights = guide?.highlights ?? [];
  const docsUrl = guide?.docsUrl ?? "";
  const icon = guide?.icon;
  return { title, category, tagline, description, highlights, docsUrl, icon };
}

export function Size({
  value,
  recommended = 0,
  diskMiB,
  onChange,
}: {
  value: number;
  recommended?: number;
  diskMiB?: number;
  onChange: (n: number) => void;
}) {
  return (
    <div>
      <label className="size-label" htmlFor="workspace-size">Resources</label>{" "}
      <Help topic="compute-size" />
      <select id="workspace-size" aria-describedby="workspace-rate" value={value} onChange={(e) => onChange(Number(e.target.value))}>
        {Array.from({ length: 8 }, (_, i) => i + 1).map((n) => (
          <option value={n} key={n}>
            {n}× · {n * 256} MiB RAM · {(diskMiB ?? n * 2048) / 1024} GiB disk · {n}× CPU share ({Math.ceil(n / 4)} vCPU){n === recommended ? " · recommended" : ""}
          </option>
        ))}
      </select>
      <small id="workspace-rate" className="quiet">{value} {value === 1 ? "credit" : "credits"} per awake hour</small>
    </div>
  );
}

export function useCatalog(allVersions = false, product = "") {
  const [catalog, setCatalog] = useState<Catalog>();
  const [version, refresh] = useState(0),
    [error, setError] = useState("");
  useEffect(() => {
    let active = true;
    const input: Record<string, unknown> = {};
    if (allVersions) {
      input.all_versions = true;
      input.include_archived = true;
    }
    if (product) input.product = product;
    op<Catalog>("catalog.list", input)
      .then((v) => {
        if (active) {
          setCatalog(v);
          setError("");
        }
      })
      .catch((e) => {
        if (active) setError(message(e));
      });
    return () => {
      active = false;
    };
  }, [version, allVersions, product]);
  return { catalog, error, refresh: () => refresh((v) => v + 1) };
}

export function OfficialCatalog({
  releaseSelection = true,
  credits,
  enterprise = false,
  selectedProduct = "",
  onSelectProduct,
}: {
  releaseSelection?: boolean;
  credits?: MeCredits;
  enterprise?: boolean;
  selectedProduct?: string;
  onSelectProduct?: (product: string, replace?: boolean) => void;
}) {
  const { catalog, error: loadError } = useCatalog(releaseSelection);
  return (
    <CreateWorkspace
      catalog={catalog}
      loadError={loadError}
      releaseSelection={releaseSelection}
      credits={credits}
      enterprise={enterprise}
      selectedProduct={selectedProduct}
      onSelectProduct={onSelectProduct}
    />
  );
}

export function CreateWorkspace({
  catalog,
  loadError,
  releaseSelection = true,
  privateBuild = false,
  credits,
  enterprise = false,
  selectedProduct = "",
  onSelectProduct,
}: {
  catalog?: Catalog;
  loadError?: string;
  releaseSelection?: boolean;
  privateBuild?: boolean;
  credits?: MeCredits;
  enterprise?: boolean;
  selectedProduct?: string;
  onSelectProduct?: (product: string, replace?: boolean) => void;
}) {
  const limit = getAppLimitState(credits);
  const [build, setBuild] = useState<Build>();
  const [product, setProduct] = useState(() => (privateBuild ? "" : selectedProduct)),
    [initializedProduct, setInitializedProduct] = useState(""),
    [missingNotice, setMissingNotice] = useState(""),
    [name, setName] = useState(""),
    [size, setSize] = useState(4),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const [key, setKey] = useState(() => crypto.randomUUID());
  const [showArchived, setShowArchived] = useState(false);
  const [digest, setDigest] = useState("");
  const [catalogSearch, setCatalogSearch] = useState("");
  const [catalogPage, setCatalogPage] = useState(0);
  const published = (catalog?.releases ?? []).filter((r) => r.published > 0)
    .sort((a, b) => b.published - a.published);
  const versions = published.filter((r) => r.product === product);
  const choices = versions.filter((r) => showArchived || !r.archived);
  const release = choices.find((r) => r.sha256 === digest);
  const selected = privateBuild ? build : release;
  const products = Array.from(new Set(published.map((r) => r.product))).map((id) =>
    published.find((r) => r.product === id && !r.archived) ?? published.find((r) => r.product === id)
  ).filter((r): r is Published => !!r);
  const searchQuery = catalogSearch.trim().toLowerCase();
  const filteredProducts = searchQuery
    ? products.filter((r) => {
        const info = catalogPresentation(r);
        return (
          r.product.toLowerCase().includes(searchQuery) ||
          productName(r.product).toLowerCase().includes(searchQuery) ||
          info.title.toLowerCase().includes(searchQuery) ||
          info.category.toLowerCase().includes(searchQuery) ||
          info.tagline.toLowerCase().includes(searchQuery) ||
          info.description.toLowerCase().includes(searchQuery) ||
          (r.summary ?? "").toLowerCase().includes(searchQuery) ||
          (r.prefix ?? "").toLowerCase().includes(searchQuery)
        );
      })
    : products;
  const catalogPageSize = 24;
  const totalCatalogPages = Math.max(1, Math.ceil(filteredProducts.length / catalogPageSize));
  const safeCatalogPage = Math.min(catalogPage, totalCatalogPages - 1);
  const visibleProducts = filteredProducts.slice(
    safeCatalogPage * catalogPageSize,
    (safeCatalogPage + 1) * catalogPageSize,
  );
  function resetKey() {
    setKey(crypto.randomUUID());
  }
  useEffect(() => {
    if (privateBuild) return;
    setProduct(selectedProduct);
    if (!selectedProduct) {
      setInitializedProduct("");
    } else {
      setMissingNotice("");
    }
  }, [selectedProduct, privateBuild]);
  useEffect(() => {
    if (privateBuild || !product || !catalog) return;
    const available = catalog.releases
      .filter((r) => r.published > 0)
      .sort((a, b) => b.published - a.published);
    const match =
      available.find((r) => r.product === product && !r.archived) ??
      available.find((r) => r.product === product);
    if (!match) {
      setInitializedProduct("");
      setProduct("");
      setMissingNotice(
        "That app isn’t available in the catalog. Choose an available app below.",
      );
      if (selectedProduct === product) {
        onSelectProduct?.("", true);
      }
      return;
    }
    if (initializedProduct === product) return;
    setInitializedProduct(product);
    setMissingNotice("");
    setShowArchived(false);
    setDigest(match.archived ? "" : match.sha256);
    setName("My " + productName(match.product));
    setSize(match.minimum_multiplier || 1);
    setError("");
    resetKey();
  }, [privateBuild, product, catalog, initializedProduct, selectedProduct, onSelectProduct]);
  const matchedProduct =
    !privateBuild && product && catalog
      ? products.find((r) => r.product === product) ?? null
      : null;
  const showCreateForm =
    privateBuild || (!!matchedProduct && initializedProduct === product);
  const pendingDeepLink =
    !privateBuild && !!product && !showCreateForm && !loadError;
  const headingProduct = showCreateForm
    ? product
    : pendingDeepLink && knownCatalogProduct(product)
      ? product
      : "";
  return (
    <section className={privateBuild ? "wide official-page private-create" : showCreateForm ? "panel wide official-page" : "wide official-page catalog-page"}>
      {privateBuild && <a className="private-back" href="#/apps">← Your apps</a>}
      <div className="flex items-center gap-1.5">
        <h2>
          {privateBuild ? "Create custom app" : headingProduct ? (`Create ${/^[aeiou]/i.test(headingProduct) ? "an" : "a"} ${productName(headingProduct)} app`) : "Catalog"}
        </h2>
        <Help topic={privateBuild ? "custom-app" : "catalog"} />
      </div>
      {privateBuild && (
        <PageExplainer
          id={helpIds.page("custom-new")}
          topic="custom-app"
          title="How custom apps work"
        />
      )}
      {!privateBuild && !showCreateForm && !pendingDeepLink && (
        <PageExplainer id={helpIds.page("catalog")} topic="catalog" />
      )}
      {!privateBuild && !showCreateForm && !pendingDeepLink && products.length > 0 && (
        <p className="catalog-intro">
          Choose an app to launch for your account. Each app runs privately on Drop and sleeps automatically when idle.
        </p>
      )}
      {missingNotice && !showCreateForm && !pendingDeepLink && (
        <div className="credit-note credit-banner-warn" role="status">
          {missingNotice}
        </div>
      )}
      <AppLimitBanner credits={credits} context={showCreateForm ? "create" : "catalog"} />
      {!privateBuild && showCreateForm && matchedProduct && (() => {
        const info = catalogPresentation(matchedProduct);
        return (
          <p className="catalog-selected-summary">
            {info.tagline && <strong>{info.tagline} </strong>}
            {info.description}
          </p>
        );
      })()}
      {showCreateForm ? (
        <form
          className={privateBuild ? "private-create-card app-create-form" : "stack app-create-form"}
          onSubmit={async (e) => {
            e.preventDefault();
            if (busy || !selected || limit.reached) return;
            setBusy(true);
            setError("");
            try {
              const settings = { name: name.trim(), multiplier: size };
              const r = privateBuild
                ? await op<{ app: App }>("builder.build_create", { ...settings, sha256: selected.sha256 }, key)
                : await op<{ app: App }>("catalog.install", {
                    name: settings.name, product,
                    ...(releaseSelection && { multiplier: size, sha256: selected.sha256 }),
                    ...(releaseSelection && release?.archived && { allow_archived: true }),
                  }, key);
              window.dispatchEvent(new Event("drop-credits-changed"));
              markDeploymentStarted(r.app.id, {
                deploymentId: r.app.deployment_id,
                startedAt: Date.now(),
              });
              location.hash = appHash(r.app.id);
            } catch (err) {
              setError(message(err));
            } finally {
              setBusy(false);
            }
          }}
        >
          <div className="stack">
          {privateBuild && <h3>Build &amp; Identity</h3>}
          {privateBuild && <PrivateBuildSource disabled={busy} onChange={(result) => {
            setBuild(result);
            if (result) setSize(result.minimum_multiplier || 1);
            if (result) setName((current) => current.trim() ? current : "My " + productName(result.product));
            resetKey();
          }} />}
          <label>
            App name
            <input
              required
              maxLength={80}
              value={name}
              onChange={(e) => {
                setName(e.target.value);
                resetKey();
              }}
            />
          </label>
          {!privateBuild && product === "sites" && (
            <div className="credit-note credit-banner-warn" role="note">
              <strong>Custom domain required to publish publicly:</strong> For domain security and
              accountability, PocketContext Sites never serves public websites or previews on
              Drop&apos;s shared app domain—your Drop URL opens only your private PocketContext Sites
              app and MCP. Preview locally with your agent, publish via Sites MCP, then attach your
              custom domain here on Drop (requires positive Drop credits; overdraft cannot be used).
            </div>
          )}
          {privateBuild ? (build && <p role="status">{productName(build.product)} · {build.version}</p>) : releaseSelection && <label>
            Release
            <select required value={selected?.sha256 ?? ""} onChange={(e) => {
              setDigest(e.target.value);
              setSize(choices.find((r) => r.sha256 === e.target.value)?.minimum_multiplier || 1);
              resetKey();
            }}>
              {!selected && <option value="" disabled>Choose a release</option>}
              {choices.map((r) => <option key={r.sha256} value={r.sha256}>
                {r.version}{r.archived ? " (archived)" : ""}
              </option>)}
            </select>
          </label>}
          {releaseSelection && versions.some((r) => r.archived) && <label className="release-opt-in">
            <input type="checkbox" checked={showArchived} onChange={(e) => {
              setShowArchived(e.target.checked);
              if (!e.target.checked && release?.archived) {
                const current = versions.find((r) => !r.archived);
                setDigest(current?.sha256 ?? "");
                setSize(current?.minimum_multiplier || 1);
              }
              resetKey();
            }} />
            Include archived releases
          </label>}
          </div>
          {privateBuild ? <fieldset className="private-size">
            <legend>Compute Size{" "}<Help topic="compute-size" /></legend>
            <div className="tier-grid">
              {Array.from({ length: 8 }, (_, index) => index + 1).map((n) => (
                <label className="tier-option" key={n}>
                  <input type="radio" name="private-size" value={n} checked={size === n}
                    onChange={() => { setSize(n); resetKey(); }} />
                  <span><strong>{n}×</strong>
                    <span className="tier-spec">{256 * n} MiB RAM · {2 * n} GiB disk · {n}× CPU share ({Math.ceil(n / 4)} vCPU)</span>
                  </span>
                </label>
              ))}
            </div>
            <small className="quiet">{size} {size === 1 ? "credit" : "credits"} per awake hour</small>
          </fieldset> : releaseSelection && <Size
            value={size}
            recommended={release?.minimum_multiplier || 1}
            onChange={(n) => {
              setSize(n);
              resetKey();
            }}
          />}
          <div className={privateBuild ? "private-create-footer" : "row"}>
            <button
              className="primary create-submit-btn"
              disabled={busy || !selected || limit.reached}
              aria-describedby={limit.reached ? "app-limit-notice-create" : undefined}
              title={limit.reached ? limit.detail : undefined}
            >
              {busy ? (
                <>
                  <RuntimeSpinner />
                  <span>Creating app…</span>
                </>
              ) : (
                "Create app"
              )}
            </button>
            {privateBuild ? <a href="#/apps">Cancel</a> : <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={() => {
                setProduct("");
                setInitializedProduct("");
                setMissingNotice("");
                setError("");
                onSelectProduct?.("");
              }}
            >
              Cancel
            </button>}
          </div>
        </form>
      ) : !catalog || pendingDeepLink ? (
        !loadError && <p role="status">Loading catalog…</p>
      ) : products.length === 0 ? (
        <p className="empty">No official apps are published yet.</p>
      ) : (
        <>
          {products.length > 8 && (
            <div className="directory-filters">
              <label>
                Search catalog apps
                <input
                  type="search"
                  placeholder="App name or slug"
                  value={catalogSearch}
                  onChange={(e) => {
                    setCatalogSearch(e.target.value);
                    setCatalogPage(0);
                  }}
                />
              </label>
            </div>
          )}
          {filteredProducts.length === 0 ? (
            <p className="empty">No catalog apps match your search.</p>
          ) : (
            <>
              <ul className="catalog-grid">
                {visibleProducts.map((r) => {
                  const info = catalogPresentation(r);
                  return (
                  <li key={r.product} className="catalog-card">
                    <div className="catalog-card-top">
                      <div className="catalog-card-identity">
                        <CatalogAppIcon kind={info.icon} />
                        <div>
                          <span className="catalog-category">{info.category}</span>
                          <h3>{info.title}</h3>
                        </div>
                      </div>
                      {releaseSelection && (
                        <small className="catalog-version">
                          {r.archived ? "Archived" : "v" + r.version}
                        </small>
                      )}
                    </div>
                    <div className="catalog-card-body">
                      {info.tagline && <p className="catalog-tagline">{info.tagline}</p>}
                      <p className="catalog-description">{info.description}</p>
                    </div>
                    {info.highlights.length > 0 && (
                      <ul className="catalog-highlights">
                        {info.highlights.map((item) => (
                          <li key={item}>
                            <span className="catalog-check" aria-hidden="true">✓</span>
                            <span>{item}</span>
                          </li>
                        ))}
                      </ul>
                    )}
                    <div className="catalog-card-footer">
                      <button
                        className="primary catalog-choose-btn"
                        disabled={limit.reached}
                        aria-describedby={limit.reached ? "app-limit-notice-catalog" : undefined}
                        title={limit.reached ? limit.detail : undefined}
                        onClick={() => {
                          if (limit.reached) return;
                          setMissingNotice("");
                          setProduct(r.product);
                          setInitializedProduct(r.product);
                          setShowArchived(false);
                          setDigest(r.archived ? "" : r.sha256);
                          setName("My " + productName(r.product));
                          setSize(r.minimum_multiplier || 1);
                          setError("");
                          resetKey();
                          onSelectProduct?.(r.product);
                        }}
                      >
                        Choose {productName(r.product)}
                      </button>
                      {info.docsUrl && (
                        <a
                          className="catalog-learn-more"
                          href={info.docsUrl}
                          target="_blank"
                          rel="noopener noreferrer"
                        >
                          <span>Learn more</span>
                          <span className="catalog-learn-arrow" aria-hidden="true"><OpenArrow /></span>
                        </a>
                      )}
                    </div>
                  </li>
                  );
                })}
                {(!searchQuery ||
                  /flow|n8n|automat|workflow|custom|builder|enterprise/i.test(searchQuery)) &&
                  safeCatalogPage === totalCatalogPages - 1 && (
                    <li className="catalog-card catalog-card--flow">
                      <div className="catalog-card-top">
                        <div className="catalog-card-identity">
                          <span className="catalog-icon" aria-hidden="true" style={{ background: "var(--pc-accent-soft)", color: "var(--pc-accent)" }}>
                            <Workflow size={20} />
                          </span>
                          <div>
                            <span className="catalog-category">
                              {releaseSelection
                                ? "Custom automations · Builder"
                                : enterprise
                                  ? "Replace n8n · Builder role"
                                  : "Replace n8n · Drop Enterprise"}
                            </span>
                            <h3>PocketContext Flow</h3>
                          </div>
                        </div>
                        <small className="catalog-version">
                          {releaseSelection
                            ? "Builder unlocked"
                            : enterprise
                              ? "Builder role"
                              : "Enterprise"}
                        </small>
                      </div>
                      <div className="catalog-card-body">
                        <p className="catalog-tagline">
                          AI-built automations on your dedicated Drop Enterprise server.
                        </p>
                        <p className="catalog-description">
                          Moving off n8n, Make, or Zapier? Describe your automation in plain English to your AI assistant — it builds, tests, and deploys it to your organization’s dedicated <code>company.pocketcontext.com</code> server with in-app secrets, Drop Action Inbox approvals, and sleep-to-zero.
                        </p>
                      </div>
                      <ul className="catalog-highlights">
                        <li>
                          <span className="catalog-check" aria-hidden="true">✓</span>
                          <span>Replace fragile 40-node canvases with reliable, AI-maintained workflows</span>
                        </li>
                        <li>
                          <span className="catalog-check" aria-hidden="true">✓</span>
                          <span>Pairs natively with PocketContext Forms, Drop Schedules &amp; Action Inbox</span>
                        </li>
                        <li>
                          <span className="catalog-check" aria-hidden="true">✓</span>
                          <span>Try locally with an AI prompt (MIT) or request a free company.pocketcontext.com trial</span>
                        </li>
                      </ul>
                      <div className="catalog-card-footer">
                        {releaseSelection ? (
                          <a
                            className="button primary catalog-choose-btn no-underline"
                            href={viewHashes["custom-new"]}
                          >
                            Deploy Flow workflow
                          </a>
                        ) : (
                          <a
                            className="button primary catalog-choose-btn no-underline"
                            href={viewHashes.developer}
                          >
                            {enterprise ? "Explore Flow & Builder" : "Explore Flow & Enterprise"}
                          </a>
                        )}
                        {releaseSelection ? (
                          <a
                            className="catalog-learn-more"
                            href={viewHashes.developer}
                          >
                            <span>Flow examples</span>
                            <span className="catalog-learn-arrow" aria-hidden="true"><OpenArrow /></span>
                          </a>
                        ) : enterprise ? (
                          <a
                            className="catalog-learn-more"
                            href={ENTERPRISE_BUILDER_ROLE_HASH}
                          >
                            <span>Request Builder role</span>
                            <span className="catalog-learn-arrow" aria-hidden="true"><OpenArrow /></span>
                          </a>
                        ) : (
                          <a
                            className="catalog-learn-more"
                            href={ENTERPRISE_TRIAL_URL}
                            target="_blank"
                            rel="noopener noreferrer"
                          >
                            <span>Request trial</span>
                            <span className="catalog-learn-arrow" aria-hidden="true"><OpenArrow /></span>
                          </a>
                        )}
                      </div>
                    </li>
                  )}
              </ul>
              {totalCatalogPages > 1 && (
                <div className="row heading" style={{ marginTop: 14 }}>
                  <p className="quiet">
                    {safeCatalogPage * catalogPageSize + 1}–{safeCatalogPage * catalogPageSize + visibleProducts.length} of{" "}
                    {filteredProducts.length.toLocaleString()} apps
                  </p>
                  <div className="row">
                    <button
                      type="button"
                      className="secondary"
                      disabled={safeCatalogPage === 0}
                      onClick={() => setCatalogPage(safeCatalogPage - 1)}
                    >
                      Previous
                    </button>
                    <button
                      type="button"
                      className="secondary"
                      disabled={safeCatalogPage + 1 >= totalCatalogPages}
                      onClick={() => setCatalogPage(safeCatalogPage + 1)}
                    >
                      Next
                    </button>
                  </div>
                </div>
              )}
            </>
          )}
        </>
      )}
      {(error || loadError) && <p role="alert">{error || loadError}</p>}
    </section>
  );
}
