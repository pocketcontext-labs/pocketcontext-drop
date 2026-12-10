import { Moon, Sun } from "lucide-react";
import Brand from "./Brand";
import { useColorScheme } from "./theme";
import { Button } from "./components/ui/primitives";

declare const __DROP_LEGAL_DOCUMENTS__: Record<string, string>;

export function publishedLegalDocument(hash: string): string | undefined {
  return Object.hasOwn(__DROP_LEGAL_DOCUMENTS__, hash)
    ? __DROP_LEGAL_DOCUMENTS__[hash]
    : undefined;
}

export function LegalDocument({ html }: { html: string }) {
  const [scheme, setScheme] = useColorScheme();
  const match = /^#\/legal\/([^/]+)\//.exec(window.location.hash);
  const version = match ? match[1] : "2026-12-05";
  const waitlist = version.endsWith("-waitlist");
  const base = "#/legal/" + version;
  return (
    <div className="beta-legal-page">
      <header>
        <Brand />
        <Button
          variant="ghost"
          size="icon"
          aria-label={scheme === "dark" ? "Switch to light theme" : "Switch to dark theme"}
          title={scheme === "dark" ? "Switch to light theme" : "Switch to dark theme"}
          onClick={() => setScheme(scheme === "dark" ? "light" : "dark")}
        >
          {scheme === "dark" ? <Sun size={16} aria-hidden="true" /> : <Moon size={16} aria-hidden="true" />}
        </Button>
      </header>
      <main dangerouslySetInnerHTML={{ __html: html }} />
      <footer>
        <a href={base + "/terms"}>{waitlist ? "Waitlist Terms" : "Terms of Service"}</a>
        <a href={base + "/privacy"}>{waitlist ? "Waitlist Privacy Notice" : "Privacy Policy"}</a>
      </footer>
    </div>
  );
}
