/**
 * PocketContext Drop brand lockup matching PocketContext Crew, Atlas, Forms and Links.
 */
export default function Brand({
  compact = false,
  href = "#/",
  showBeta = true,
}: {
  compact?: boolean;
  href?: string | null;
  showBeta?: boolean;
}) {
  const content = (
    <div className="product-brand inline-flex items-center gap-2.5 select-none">
      <svg
        xmlns="http://www.w3.org/2000/svg"
        viewBox="0 0 32 32"
        width="28"
        height="28"
        aria-hidden="true"
        className="shrink-0"
      >
        <rect
          x="2"
          y="2"
          width="28"
          height="28"
          rx="8"
          fill="var(--pc-accent)"
        />
        <path
          d="M16 5.8C16 5.8 10.4 12.1 10.4 16a5.6 5.6 0 0 0 11.2 0c0-3.9-5.6-10.2-5.6-10.2Z"
          fill="var(--pc-accent-text)"
        />
        <rect
          x="8.5"
          y="23.6"
          width="10.5"
          height="2.4"
          rx="1.2"
          fill="var(--pc-accent-text)"
          opacity="0.78"
        />
        <circle cx="22" cy="24.8" r="1.45" fill="var(--pc-accent-text)" />
      </svg>
      {!compact && (
        <div className="leading-tight text-left">
          <div className="text-sm font-semibold tracking-tight text-[var(--pc-text)]">
            PocketContext
          </div>
          <div className="inline-flex items-center gap-1.5">
            <span className="text-[11px] font-semibold uppercase tracking-[0.16em] text-[var(--pc-accent)]">
              Drop
            </span>
            {showBeta && (
              <span className="beta-ribbon inline-flex items-center rounded px-1.5 py-px text-[9px] font-semibold uppercase tracking-[0.08em] bg-[var(--pc-accent-soft)] text-[var(--pc-accent)] leading-tight">
                Beta
              </span>
            )}
          </div>
        </div>
      )}
    </div>
  );

  if (href) {
    return (
      <a
        href={href}
        aria-label="PocketContext Drop home"
        className="inline-flex items-center rounded-lg hover:opacity-85 transition-opacity no-underline focus-visible:outline-2 focus-visible:outline-[var(--pc-accent)] focus-visible:outline-offset-2"
      >
        {content}
      </a>
    );
  }
  return content;
}
