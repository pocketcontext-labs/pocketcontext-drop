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
import { CatalogCard } from "./CatalogCard";
import { Workflow } from "lucide-react";

export { OfficialReleases } from "./AdminReleases";
export { OfficialWorkspace, WorkspaceDetail } from "./WorkspaceDetail";
export { CatalogAppIcon } from "./CatalogIcons";

export type Published = {
  prefix?: string;
  minimum_multiplier: number;
  commit_url?: string;
  built_by?: string;
  archived?: boolean;
  product: string;
  display_name?: string;
  summary?: string;
  category?: string;
  tagline?: string;
  description?: string;
  highlights?: string[];
  docs_url?: string;
  icon?: string;
  badge?: string;
  sort_order?: number;
  create_notice?: string;
  custom_domain_notice?: string;
  custom_domain_placeholder?: string;
  version: string;
  sha256: string;
  size_bytes: number;
  published: number;
};

export type Catalog = { releases: Published[] };

export function productName(id: string) {
  return id.split("-").map((word) => word.charAt(0).toUpperCase() + word.slice(1)).join(" ");
}

function catalogPresentation(r: Published) {
  const title = r.display_name || productName(r.product);
  const category = r.category || "Hosted app";
  const tagline = r.tagline || "";
  const description =
    r.description ||
    r.summary ||
    "Official hosted app ready to launch on PocketContext Drop.";
  const highlights = r.highlights ?? [];
  const docsUrl = r.docs_url || "";
  const icon = r.icon || "lucide:box";
  const badge = r.badge || "";
  const createNotice = r.create_notice || "";
  return {
    title,
    category,
    tagline,
    description,
    highlights,
    docsUrl,
    icon,
    badge,
    createNotice,
  };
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
    <div className="size-field">
      <div className="size-label-row">
        <label className="size-label" htmlFor="workspace-size">Resources</label>
        <Help topic="compute-size" />
      </div>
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
  const published = (catalog?.releases ?? [])
    .filter((r) => r.published > 0)
    .sort((a, b) => b.published - a.published);
  const versions = published.filter((r) => r.product === product);
  const choices = versions.filter((r) => showArchived || !r.archived);
  const release = choices.find((r) => r.sha256 === digest);
  const selected = privateBuild ? build : release;
  const products = Array.from(new Set(published.map((r) => r.product)))
    .map(
      (id) =>
        published.find((r) => r.product === id && !r.archived) ??
        published.find((r) => r.product === id),
    )
    .filter((r): r is Published => !!r)
    .sort(
      (a, b) =>
        (a.sort_order ?? 1000) - (b.sort_order ?? 1000) ||
        b.published - a.published ||
        a.product.localeCompare(b.product),
    );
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
  const headingProduct = showCreateForm ? product : "";
  const matchedInfo = matchedProduct ? catalogPresentation(matchedProduct) : null;
  return (
    <section className={privateBuild ? "wide official-page private-create" : showCreateForm ? "panel wide official-page" : "wide official-page catalog-page"}>
      {privateBuild && <a className="private-back" href="#/apps">← Your apps</a>}
      <div className="official-page-heading">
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
          {!privateBuild && matchedInfo?.createNotice && (
            <div className="credit-note credit-banner-warn" role="note">
              {matchedInfo.createNotice}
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
                    <CatalogCard
                      key={r.product}
                      card={{
                        product: r.product,
                        shortName: productName(r.product),
                        title: info.title,
                        category: info.category,
                        tagline: info.tagline,
                        description: info.description,
                        highlights: info.highlights,
                        docsUrl: info.docsUrl,
                        icon: info.icon,
                        badge: info.badge,
                        versionLabel: releaseSelection
                          ? r.archived
                            ? "Archived"
                            : "v" + r.version
                          : undefined,
                      }}
                      chooseDisabled={limit.reached}
                      chooseAriaDescribedBy={
                        limit.reached ? "app-limit-notice-catalog" : undefined
                      }
                      chooseTitle={limit.reached ? limit.detail : undefined}
                      onChoose={() => {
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
                    />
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
