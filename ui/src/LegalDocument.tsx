import Brand from "./Brand";

declare const __DROP_LEGAL_DOCUMENTS__: Record<string, string>;

export function publishedLegalDocument(hash: string): string | undefined {
  return Object.hasOwn(__DROP_LEGAL_DOCUMENTS__, hash)
    ? __DROP_LEGAL_DOCUMENTS__[hash]
    : undefined;
}

export function LegalDocument({ html }: { html: string }) {
  const match = /^#\/legal\/([^/]+)\//.exec(window.location.hash);
  const version = match ? match[1] : "2026-12-05";
  const waitlist = version.endsWith("-waitlist");
  const base = "#/legal/" + version;
  return (
    <div className="beta-legal-page">
      <header>
        <Brand />
      </header>
      <main dangerouslySetInnerHTML={{ __html: html }} />
      <footer>
        <a href={base + "/terms"}>{waitlist ? "Waitlist Terms" : "Terms of Service"}</a>
        <a href={base + "/privacy"}>{waitlist ? "Waitlist Privacy Notice" : "Privacy Policy"}</a>
      </footer>
    </div>
  );
}
