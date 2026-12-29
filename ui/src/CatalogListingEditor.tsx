import { useState } from "react";
import { ArrowDown, ArrowUp, Plus, RotateCcw, Trash2, Upload } from "lucide-react";
import { CatalogCard } from "./CatalogCard";
import {
  BRAND_ICON_PRESETS,
  CatalogAppIcon,
  LUCIDE_ICON_PRESETS,
} from "./CatalogIcons";
import {
  op,
  type CatalogListing,
  type CatalogListingDefaults,
  type CatalogListingResolved,
  type CatalogListingSetInput,
  type CatalogListingsImportResult,
} from "./dropApi";
import { message } from "./errors";

function humanProductName(id: string) {
  return id
    .split("-")
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ");
}

const MAX_HIGHLIGHTS = 6;

export function CatalogListingEditorModal({
  product,
  currentVersion,
  listing,
  defaults,
  resolved,
  onClose,
  onSaved,
}: {
  product: string;
  currentVersion?: string;
  listing?: CatalogListing | null;
  defaults?: CatalogListingDefaults;
  resolved?: CatalogListingResolved;
  onClose: () => void;
  onSaved: (statusText: string) => void;
}) {
  const [displayName, setDisplayName] = useState(listing?.display_name ?? "");
  const [category, setCategory] = useState(listing?.category ?? "");
  const [tagline, setTagline] = useState(listing?.tagline ?? "");
  const [description, setDescription] = useState(listing?.description ?? "");
  const [highlights, setHighlights] = useState<string[]>(
    listing?.highlights ? [...listing.highlights] : [],
  );
  const [docsUrl, setDocsUrl] = useState(listing?.docs_url ?? "");
  const [icon, setIcon] = useState(listing?.icon ?? "");
  const [badge, setBadge] = useState(listing?.badge ?? "");
  const [sortOrder, setSortOrder] = useState(
    String(listing?.sort_order ?? resolved?.sort_order ?? 1000),
  );
  const [createNotice, setCreateNotice] = useState(listing?.create_notice ?? "");
  const [customDomainNotice, setCustomDomainNotice] = useState(
    listing?.custom_domain_notice ?? "",
  );
  const [customDomainPlaceholder, setCustomDomainPlaceholder] = useState(
    listing?.custom_domain_placeholder ?? "",
  );
  const [publicDeepLink, setPublicDeepLink] = useState(
    listing ? listing.public_deeplink : (resolved?.public_deeplink ?? true),
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const fallbackTitle = defaults?.display_name || humanProductName(product);
  const fallbackDescription =
    defaults?.summary ||
    "Official hosted app ready to launch on PocketContext Drop.";

  const previewTitle = displayName.trim() || fallbackTitle;
  const previewCategory = category.trim() || "Hosted app";
  const previewDescription = description.trim() || fallbackDescription;
  const previewHighlights = highlights.map((h) => h.trim()).filter(Boolean);
  const previewIcon = icon.trim() || "lucide:box";

  function updateHighlight(index: number, value: string) {
    setHighlights((prev) => prev.map((item, i) => (i === index ? value : item)));
  }

  function moveHighlight(index: number, delta: -1 | 1) {
    setHighlights((prev) => {
      const target = index + delta;
      if (target < 0 || target >= prev.length) return prev;
      const next = [...prev];
      const [item] = next.splice(index, 1);
      next.splice(target, 0, item);
      return next;
    });
  }

  function removeHighlight(index: number) {
    setHighlights((prev) => prev.filter((_, i) => i !== index));
  }

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (busy) return;
    const parsedOrder = Number(sortOrder);
    if (!Number.isInteger(parsedOrder) || parsedOrder < 0 || parsedOrder > 100000) {
      setError("Sort order must be an integer between 0 and 100000.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const payload: CatalogListingSetInput = {
        product,
        display_name: displayName.trim(),
        category: category.trim(),
        tagline: tagline.trim(),
        description: description.trim(),
        highlights: previewHighlights,
        docs_url: docsUrl.trim(),
        icon: icon.trim(),
        badge: badge.trim(),
        sort_order: parsedOrder,
        create_notice: createNotice.trim(),
        custom_domain_notice: customDomainNotice.trim(),
        custom_domain_placeholder: customDomainPlaceholder.trim(),
        public_deeplink: publicDeepLink,
      };
      await op("catalog.listing_set", payload);
      onSaved(`Saved catalog card for ${previewTitle}.`);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  async function resetToDefaults() {
    if (busy) return;
    if (
      !window.confirm(
        `Reset ${previewTitle} catalog card back to its manifest defaults? Custom tagline, highlights, icon, docs link, and notices will be cleared.`,
      )
    ) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      await op("catalog.listing_set", { product, reset: true });
      onSaved(`Reset ${humanProductName(product)} catalog card to manifest defaults.`);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div
      className="release-modal-backdrop"
      data-pc-scroll-lock="true"
      role="dialog"
      aria-modal="true"
      aria-labelledby="catalog-editor-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) onClose();
      }}
    >
      <div className="release-modal release-modal--wide">
        <div className="release-modal-head">
          <div>
            <h3 id="catalog-editor-title">Edit catalog card · {humanProductName(product)}</h3>
            <p className="quiet">
              Changes take effect immediately across the catalog, API, and MCP — no Drop release required.
            </p>
          </div>
          <button
            type="button"
            className="secondary release-btn-sm"
            disabled={busy}
            onClick={onClose}
          >
            Close
          </button>
        </div>

        <form className="release-modal-form" onSubmit={(e) => void save(e)}>
          <div className="release-modal-scroll">
            {error && (
              <p role="alert" className="error" style={{ margin: 0 }}>
                {error}
              </p>
            )}

            <div className="listing-editor-grid">
              <div className="listing-editor-form">
                <div className="listing-field-row">
                  <label>
                    Display name
                    <input
                      maxLength={80}
                      placeholder={fallbackTitle}
                      value={displayName}
                      disabled={busy}
                      onChange={(e) => setDisplayName(e.target.value)}
                    />
                  </label>
                  <label>
                    Category
                    <input
                      maxLength={48}
                      placeholder="Hosted app"
                      value={category}
                      disabled={busy}
                      onChange={(e) => setCategory(e.target.value)}
                    />
                  </label>
                </div>

                <label>
                  Tagline
                  <input
                    maxLength={140}
                    placeholder="Short one-line pitch shown above the description"
                    value={tagline}
                    disabled={busy}
                    onChange={(e) => setTagline(e.target.value)}
                  />
                </label>

                <label>
                  Description
                  <textarea
                    rows={3}
                    maxLength={600}
                    placeholder={fallbackDescription}
                    value={description}
                    disabled={busy}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                </label>

                <div className="listing-highlights-editor">
                  <div className="listing-subhead">
                    <span>Highlights ({highlights.length}/{MAX_HIGHLIGHTS})</span>
                    <button
                      type="button"
                      className="secondary release-btn-sm"
                      disabled={busy || highlights.length >= MAX_HIGHLIGHTS}
                      onClick={() => setHighlights((prev) => [...prev, ""])}
                    >
                      <Plus size={13} aria-hidden="true" />
                      Add highlight
                    </button>
                  </div>
                  {highlights.length === 0 ? (
                    <p className="quiet" style={{ margin: 0, fontSize: "13px" }}>
                      No bullet highlights configured yet. Add up to {MAX_HIGHLIGHTS} plain-text points.
                    </p>
                  ) : (
                    <div className="listing-highlights-list">
                      {highlights.map((item, idx) => (
                        <div key={idx} className="listing-highlight-row">
                          <input
                            aria-label={`Highlight ${idx + 1}`}
                            maxLength={140}
                            value={item}
                            disabled={busy}
                            placeholder="Key feature or benefit"
                            onChange={(e) => updateHighlight(idx, e.target.value)}
                          />
                          <button
                            type="button"
                            className="secondary release-btn-sm"
                            aria-label={`Move highlight ${idx + 1} up`}
                            disabled={busy || idx === 0}
                            onClick={() => moveHighlight(idx, -1)}
                          >
                            <ArrowUp size={13} aria-hidden="true" />
                          </button>
                          <button
                            type="button"
                            className="secondary release-btn-sm"
                            aria-label={`Move highlight ${idx + 1} down`}
                            disabled={busy || idx === highlights.length - 1}
                            onClick={() => moveHighlight(idx, 1)}
                          >
                            <ArrowDown size={13} aria-hidden="true" />
                          </button>
                          <button
                            type="button"
                            className="secondary release-btn-sm"
                            aria-label={`Remove highlight ${idx + 1}`}
                            disabled={busy}
                            onClick={() => removeHighlight(idx)}
                          >
                            <Trash2 size={13} aria-hidden="true" />
                          </button>
                        </div>
                      ))}
                    </div>
                  )}
                </div>

                <label>
                  Learn more URL (https://)
                  <input
                    type="url"
                    maxLength={512}
                    placeholder="https://www.pocketcontext.com/..."
                    value={docsUrl}
                    disabled={busy}
                    onChange={(e) => setDocsUrl(e.target.value)}
                  />
                </label>

                <div className="listing-icon-picker">
                  <div className="listing-subhead">
                    <span>
                      Icon preset{" "}
                      <code className="mono">{previewIcon}</code>
                    </span>
                    {icon && (
                      <button
                        type="button"
                        className="link"
                        disabled={busy}
                        onClick={() => setIcon("")}
                      >
                        Use default
                      </button>
                    )}
                  </div>
                  <div className="listing-icon-group-label">PocketContext brand</div>
                  <div className="listing-icon-grid" role="radiogroup" aria-label="Brand icons">
                    {BRAND_ICON_PRESETS.map((preset) => {
                      const active = previewIcon === preset.id;
                      return (
                        <button
                          key={preset.id}
                          type="button"
                          role="radio"
                          aria-checked={active}
                          aria-label={preset.label}
                          title={`${preset.label} (${preset.id})`}
                          className={`listing-icon-option${active ? " is-selected" : ""}`}
                          disabled={busy}
                          onClick={() => setIcon(preset.id)}
                        >
                          <CatalogAppIcon kind={preset.id} />
                        </button>
                      );
                    })}
                  </div>
                  <div className="listing-icon-group-label">Standard icons</div>
                  <div className="listing-icon-grid" role="radiogroup" aria-label="Standard icons">
                    {LUCIDE_ICON_PRESETS.map((preset) => {
                      const active = previewIcon === preset.id;
                      return (
                        <button
                          key={preset.id}
                          type="button"
                          role="radio"
                          aria-checked={active}
                          aria-label={preset.label}
                          title={`${preset.label} (${preset.id})`}
                          className={`listing-icon-option${active ? " is-selected" : ""}`}
                          disabled={busy}
                          onClick={() => setIcon(preset.id)}
                        >
                          <CatalogAppIcon kind={preset.id} />
                        </button>
                      );
                    })}
                  </div>
                </div>

                <details className="listing-advanced">
                  <summary>Ordering, badge, notices &amp; deep link</summary>
                  <div className="listing-advanced-body">
                    <div className="listing-field-row">
                      <label>
                        Sort order (lower shows first)
                        <input
                          type="number"
                          min={0}
                          max={100000}
                          value={sortOrder}
                          disabled={busy}
                          onChange={(e) => setSortOrder(e.target.value)}
                        />
                      </label>
                      <label>
                        Badge (optional)
                        <input
                          maxLength={24}
                          placeholder="e.g. New, Beta"
                          value={badge}
                          disabled={busy}
                          onChange={(e) => setBadge(e.target.value)}
                        />
                      </label>
                    </div>
                    <label>
                      Create-form notice (optional)
                      <textarea
                        rows={2}
                        maxLength={600}
                        placeholder="Shown on #/catalog/<product> before creating an app"
                        value={createNotice}
                        disabled={busy}
                        onChange={(e) => setCreateNotice(e.target.value)}
                      />
                    </label>
                    <label>
                      Custom domain notice (optional)
                      <textarea
                        rows={2}
                        maxLength={600}
                        placeholder="Shown on app overview and Custom domain panel until a custom domain is active"
                        value={customDomainNotice}
                        disabled={busy}
                        onChange={(e) => setCustomDomainNotice(e.target.value)}
                      />
                    </label>
                    <label>
                      Custom domain example placeholder (optional)
                      <input
                        maxLength={64}
                        placeholder="www.yourdomain.com"
                        value={customDomainPlaceholder}
                        disabled={busy}
                        onChange={(e) => setCustomDomainPlaceholder(e.target.value)}
                      />
                    </label>
                    <label className="release-confirm-check">
                      <input
                        type="checkbox"
                        checked={publicDeepLink}
                        disabled={busy}
                        onChange={(e) => setPublicDeepLink(e.target.checked)}
                      />
                      <span>
                        <strong>Show product preview on sign-in deep links</strong>
                        <span className="quiet" style={{ display: "block" }}>
                          Displays this app&apos;s name and icon on the sign-in screen for{" "}
                          <code>#/catalog/{product}</code> in Pay-As-You-Go mode (always disabled on Enterprise editions).
                        </span>
                      </span>
                    </label>
                  </div>
                </details>
              </div>

              <div className="listing-editor-preview">
                <div className="listing-preview-sticky">
                  <div className="listing-preview-head">
                    <span>Live card preview</span>
                    <span className="quiet mono">order {sortOrder || "1000"}</span>
                  </div>
                  <CatalogCard
                    preview
                    card={{
                      product,
                      shortName: humanProductName(product),
                      title: previewTitle,
                      category: previewCategory,
                      tagline: tagline.trim(),
                      description: previewDescription,
                      highlights: previewHighlights,
                      docsUrl: docsUrl.trim(),
                      icon: previewIcon,
                      badge: badge.trim(),
                      versionLabel: currentVersion ? `v${currentVersion}` : "v1.0.0",
                    }}
                  />
                  <div className="listing-defaults-note quiet">
                    <div>
                      <strong>Manifest defaults:</strong>{" "}
                      {defaults?.display_name || "—"}
                    </div>
                    {defaults?.summary && <div>{defaults.summary}</div>}
                    <div>
                      Leave Display name or Description empty to inherit from the current release manifest.
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>

          <div className="release-modal-foot listing-editor-foot">
            <div>
              {listing && (
                <button
                  type="button"
                  className="secondary"
                  disabled={busy}
                  onClick={() => void resetToDefaults()}
                >
                  <RotateCcw size={14} aria-hidden="true" />
                  Reset to manifest defaults
                </button>
              )}
            </div>
            <div className="row">
              <button
                type="button"
                className="secondary"
                disabled={busy}
                onClick={onClose}
              >
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy}>
                {busy ? "Saving…" : "Save catalog card"}
              </button>
            </div>
          </div>
        </form>
      </div>
    </div>
  );
}

export function CatalogListingsImportModal({
  onClose,
  onImported,
}: {
  onClose: () => void;
  onImported: (statusText: string) => void;
}) {
  const [rawJSON, setRawJSON] = useState("");
  const [onlyExisting, setOnlyExisting] = useState(true);
  const [overwrite, setOverwrite] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  let parsedSummary = "";
  let parseError = "";
  if (rawJSON.trim()) {
    try {
      const parsed = JSON.parse(rawJSON) as {
        schema?: unknown;
        listings?: unknown;
      };
      if (!Array.isArray(parsed.listings)) {
        parseError = 'JSON must contain a "listings" array.';
      } else {
        const slugs = parsed.listings
          .map((item) =>
            item && typeof item === "object" && "product" in item
              ? String((item as { product?: unknown }).product ?? "")
              : "",
          )
          .filter(Boolean);
        parsedSummary = `${parsed.listings.length} ${
          parsed.listings.length === 1 ? "listing" : "listings"
        } ready (${slugs.slice(0, 12).join(", ")}${slugs.length > 12 ? "…" : ""}).`;
      }
    } catch {
      parseError = "Invalid JSON syntax.";
    }
  }

  async function onChooseFile(file?: File) {
    if (!file) return;
    try {
      const text = await file.text();
      setRawJSON(text);
      setError("");
    } catch {
      setError("Could not read the selected JSON file.");
    }
  }

  async function submitImport(e: React.FormEvent) {
    e.preventDefault();
    if (busy || !rawJSON.trim() || parseError) return;
    setBusy(true);
    setError("");
    try {
      const parsed = JSON.parse(rawJSON) as {
        schema?: string;
        listings: CatalogListingSetInput[];
      };
      const res = await op<CatalogListingsImportResult>("catalog.listings_import", {
        ...(parsed.schema ? { schema: parsed.schema } : {}),
        listings: parsed.listings,
        only_existing: onlyExisting,
        overwrite,
      });
      onImported(
        `Imported catalog listings: ${res.applied_count} applied, ${res.skipped_count} skipped.`,
      );
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div
      className="release-modal-backdrop"
      data-pc-scroll-lock="true"
      role="dialog"
      aria-modal="true"
      aria-labelledby="catalog-import-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) onClose();
      }}
    >
      <div className="release-modal">
        <div className="release-modal-head">
          <div>
            <h3 id="catalog-import-title">Import catalog cards (JSON)</h3>
            <p className="quiet">
              Load a <code>drop.catalog-listings/v1</code> JSON bundle (for example from a Drop GitHub Release or exported from another instance).
            </p>
          </div>
          <button
            type="button"
            className="secondary release-btn-sm"
            disabled={busy}
            onClick={onClose}
          >
            Close
          </button>
        </div>
        <form className="release-modal-form" onSubmit={(e) => void submitImport(e)}>
          <div className="release-modal-scroll">
            {error && (
              <p role="alert" className="error" style={{ margin: 0 }}>
                {error}
              </p>
            )}
            <label>
              JSON file (optional)
              <span className="release-file">
                <span className="release-file-button" aria-hidden="true">
                  <Upload size={13} aria-hidden="true" /> Choose .json file
                </span>
                <span className="release-file-name" aria-hidden="true">
                  Select catalog-listings.json or paste below
                </span>
                <input
                  type="file"
                  accept="application/json,.json"
                  disabled={busy}
                  onChange={(e) => void onChooseFile(e.target.files?.[0])}
                />
              </span>
            </label>
            <label>
              Catalog listings JSON
              <textarea
                rows={8}
                placeholder='{"schema":"drop.catalog-listings/v1","listings":[...]}'
                value={rawJSON}
                disabled={busy}
                onChange={(e) => setRawJSON(e.target.value)}
              />
            </label>
            {parseError && (
              <p role="alert" className="error" style={{ margin: 0 }}>
                {parseError}
              </p>
            )}
            {parsedSummary && !parseError && (
              <p role="status" className="quiet" style={{ margin: 0 }}>
                {parsedSummary}
              </p>
            )}
            <label className="release-confirm-check">
              <input
                type="checkbox"
                checked={onlyExisting}
                disabled={busy}
                onChange={(e) => setOnlyExisting(e.target.checked)}
              />
              <span>
                <strong>Only apply to existing products</strong>
                <span className="quiet" style={{ display: "block" }}>
                  Skip products that have no staged or published release on this Drop server yet.
                </span>
              </span>
            </label>
            <label className="release-confirm-check">
              <input
                type="checkbox"
                checked={overwrite}
                disabled={busy}
                onChange={(e) => setOverwrite(e.target.checked)}
              />
              <span>
                <strong>Overwrite existing customized cards</strong>
                <span className="quiet" style={{ display: "block" }}>
                  When unchecked, products with an existing custom card are skipped safely.
                </span>
              </span>
            </label>
          </div>
          <div className="release-modal-foot">
            <button
              type="button"
              className="secondary"
              disabled={busy}
              onClick={onClose}
            >
              Cancel
            </button>
            <button
              type="submit"
              className="primary"
              disabled={busy || !rawJSON.trim() || !!parseError}
            >
              {busy ? "Importing…" : "Import catalog cards"}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
