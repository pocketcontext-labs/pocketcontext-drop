import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { LegalDocument, publishedLegalDocument } from "./LegalDocument";

afterEach(() => {
  cleanup();
  window.location.hash = "";
});

describe("LegalDocument", () => {
  it("bundles immutable 2026-11-26 and 2026-12-05 terms and privacy documents", () => {
    const legacy = publishedLegalDocument("#/legal/2026-11-26/terms");
    expect(legacy).toContain("Version of 26 November 2026");

    const terms = publishedLegalDocument("#/legal/2026-12-05/terms");
    expect(terms).toContain("Polar Software, Inc.");
    expect(terms).toContain("Merchant of Record");
    expect(terms).toContain("Widerrufsbelehrung");
    expect(terms).toContain("Model withdrawal form");
    expect(terms).toContain("195");

    const privacy = publishedLegalDocument("#/legal/2026-12-05/privacy");
    expect(privacy).toContain("Polar Software, Inc.");
    expect(privacy).toContain("https://polar.sh/legal/privacy-policy");
  });

  it("links footer documents to the active version", () => {
    window.location.hash = "#/legal/2026-12-05/terms";
    const html = publishedLegalDocument(window.location.hash)!;
    render(<LegalDocument html={html} />);

    expect(screen.getByRole("link", { name: "Terms of Service" }).getAttribute("href")).toBe(
      "#/legal/2026-12-05/terms",
    );
    expect(screen.getByRole("link", { name: "Privacy Policy" }).getAttribute("href")).toBe(
      "#/legal/2026-12-05/privacy",
    );
  });
});
