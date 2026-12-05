import PrivateBuildSource, { type Build } from "./PrivateBuildSource";
import "./private-create.css";
import HelpTip from "./HelpTip";
import { useEffect, useState } from "react";
import { op, type App } from "./dropApi";
import { message } from "./errors";
import { markDeploymentStarted, RuntimeSpinner } from "./RuntimeState";
import { appHash } from "./routes";

export { OfficialReleases } from "./AdminReleases";
export { OfficialWorkspace, WorkspaceDetail } from "./WorkspaceDetail";

export type Published = {
  prefix?: string;
  minimum_multiplier: number;
  commit_url?: string;
  built_by?: string;
  archived?: boolean;
  product: string;
  version: string;
  sha256: string;
  size_bytes: number;
  published: number;
};

export type Catalog = { releases: Published[] };

export function productName(id: string) {
  return id.split("-").map((word) => word.charAt(0).toUpperCase() + word.slice(1)).join(" ");
}

export function Size({
  value,
  recommended = 4,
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
      <HelpTip topic="app size">RAM and disk are hard limits for your app. CPU is a proportional share (1×–8×): apps split host CPU fairly under load and can burst up to 1–2 vCPU when spare capacity is available. Larger sizes use more credits while awake. You can change it later in App settings.</HelpTip>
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

export function OfficialCatalog({ releaseSelection = true }: { releaseSelection?: boolean }) {
  const { catalog, error: loadError } = useCatalog(releaseSelection);
  return <CreateWorkspace catalog={catalog} loadError={loadError} releaseSelection={releaseSelection} />;
}

export function CreateWorkspace({ catalog, loadError, releaseSelection = true, privateBuild = false }: {
  catalog?: Catalog; loadError?: string; releaseSelection?: boolean; privateBuild?: boolean;
}) {
  const [build, setBuild] = useState<Build>();
  const [product, setProduct] = useState(""),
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
    ? products.filter((r) =>
        r.product.toLowerCase().includes(searchQuery) ||
        productName(r.product).toLowerCase().includes(searchQuery) ||
        (r.prefix ?? "").toLowerCase().includes(searchQuery),
      )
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
  return (
    <section className={privateBuild ? "wide official-page private-create" : product ? "panel wide official-page" : "wide official-page catalog-page"}>
      {privateBuild && <a className="private-back" href="#/apps">← Your apps</a>}
      <h2>
        {privateBuild ? "Create custom app" : product ? (`Create ${/^[aeiou]/i.test(product) ? "an" : "a"} ${productName(product)} app`) : "Catalog"}
      </h2>
      {product || privateBuild ? (
        <form
          className={privateBuild ? "private-create-card app-create-form" : "stack app-create-form"}
          onSubmit={async (e) => {
            e.preventDefault();
            if (busy || !selected) return;
            setBusy(true);
            setError("");
            try {
              const settings = { name: name.trim(), multiplier: size };
              const r = privateBuild
                ? await op<{ app: App }>("developer.build_create", { ...settings, sha256: selected.sha256 }, key)
                : await op<{ app: App }>("catalog.install", {
                    name: settings.name, product,
                    ...(releaseSelection && { multiplier: size, sha256: selected.sha256 }),
                    ...(releaseSelection && release?.archived && { allow_archived: true }),
                  }, key);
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
            <legend>Compute Size{" "}<HelpTip topic="compute size">RAM and disk are hard limits for your app. CPU is a proportional share (1×–8×): apps split host CPU fairly under load and can burst up to 1–2 vCPU when spare capacity is available.</HelpTip></legend>
            <div className="tier-grid">
              {Array.from({ length: 8 }, (_, index) => index + 1).map((n) => (
                <label className="tier-option" key={n}>
                  <input type="radio" name="private-size" value={n} checked={size === n}
                    onChange={() => { setSize(n); resetKey(); }} />
                  <span><strong>{n}×</strong> {n === 4 && <small>Recommended</small>}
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
            <button className="primary create-submit-btn" disabled={busy || !selected}>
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
              onClick={() => setProduct("")}
            >
              Cancel
            </button>}
          </div>
        </form>
      ) : !catalog ? (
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
                {visibleProducts.map((r) => (
                  <li key={r.product}>
                    <h3>{["crew", "atlas"].includes(r.product) && "PocketContext "}{productName(r.product)}</h3>
                    {["crew", "atlas"].includes(r.product) && <p>
                      {r.product === "crew"
                        ? "Notes, tasks and human review."
                        : "Your knowledge base and project files."}
                    </p>}
                    {releaseSelection && <small>{r.archived ? "Archived releases available" : "Version " + r.version}</small>}
                    <button
                      className="primary"
                      onClick={() => {
                        setProduct(r.product);
                        setShowArchived(false);
                        setDigest(r.archived ? "" : r.sha256);
                        setName("My " + productName(r.product));
                        setSize(r.minimum_multiplier || 1);
                        resetKey();
                      }}
                    >
                      Choose {productName(r.product)}
                    </button>
                  </li>
                ))}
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
