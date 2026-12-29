import { CatalogAppIcon } from "./CatalogIcons";
import OpenArrow from "./OpenArrow";

export type CatalogCardData = {
  product: string;
  shortName: string;
  title: string;
  category: string;
  tagline?: string;
  description: string;
  highlights?: string[];
  docsUrl?: string;
  icon?: string;
  badge?: string;
  versionLabel?: string;
};

function safeDocsURL(raw?: string): string {
  const cleaned = (raw ?? "").trim();
  if (!cleaned) return "";
  try {
    const parsed = new URL(cleaned);
    if (parsed.protocol !== "https:" || parsed.username || parsed.password) return "";
    return cleaned;
  } catch {
    return "";
  }
}

export function CatalogCard({
  card,
  onChoose,
  chooseDisabled = false,
  chooseAriaDescribedBy,
  chooseTitle,
  preview = false,
}: {
  card: CatalogCardData;
  onChoose?: () => void;
  chooseDisabled?: boolean;
  chooseAriaDescribedBy?: string;
  chooseTitle?: string;
  preview?: boolean;
}) {
  const docsUrl = safeDocsURL(card.docsUrl);
  const highlights = (card.highlights ?? []).filter((item) => item.trim().length > 0);
  const inner = (
    <>
      <div className="catalog-card-top">
        <div className="catalog-card-identity">
          <CatalogAppIcon kind={card.icon} />
          <div>
            <div className="catalog-category-row">
              <span className="catalog-category">{card.category || "Hosted app"}</span>
              {card.badge && <span className="catalog-badge">{card.badge}</span>}
            </div>
            <h3>{card.title}</h3>
          </div>
        </div>
        {card.versionLabel && (
          <small className="catalog-version">{card.versionLabel}</small>
        )}
      </div>
      <div className="catalog-card-body">
        {card.tagline && <p className="catalog-tagline">{card.tagline}</p>}
        <p className="catalog-description">{card.description}</p>
      </div>
      {highlights.length > 0 && (
        <ul className="catalog-highlights">
          {highlights.map((item, idx) => (
            <li key={`${idx}:${item}`}>
              <span className="catalog-check" aria-hidden="true">✓</span>
              <span>{item}</span>
            </li>
          ))}
        </ul>
      )}
      <div className="catalog-card-footer">
        <button
          type="button"
          className="primary catalog-choose-btn"
          disabled={preview || chooseDisabled}
          aria-describedby={chooseAriaDescribedBy}
          title={chooseTitle}
          onClick={preview ? undefined : onChoose}
        >
          Choose {card.shortName}
        </button>
        {docsUrl && (
          <a
            className="catalog-learn-more"
            href={docsUrl}
            target="_blank"
            rel="noopener noreferrer"
          >
            <span>Learn more</span>
            <span className="catalog-learn-arrow" aria-hidden="true">
              <OpenArrow />
            </span>
          </a>
        )}
      </div>
    </>
  );

  if (preview) {
    return <div className="catalog-card catalog-card--preview">{inner}</div>;
  }
  return <li className="catalog-card">{inner}</li>;
}
