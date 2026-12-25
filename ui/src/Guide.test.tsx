import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import AccountMenu from "./AccountMenu";
import * as dropApiMod from "./dropApi";
import GetStarted from "./GetStarted";
import Guide from "./Guide";
import Help from "./Help";
import { helpIds, PageExplainer } from "./HideHelp";
import { resetHelpPrefsForTests, seedHelpPrefs } from "./helpPrefs";

afterEach(() => {
  cleanup();
  resetHelpPrefsForTests();
  vi.restoreAllMocks();
});

describe("Help, Guide & GetStarted onboarding", () => {
  it("opens Help popover with plain-language explanation and Guide link", () => {
    render(<Help topic="sleep-awake" />);
    const btn = screen.getByRole("button", { name: /What do sleeping and awake mean/i });
    fireEvent.click(btn);
    expect(screen.getByText(/zero compute credits/i)).toBeTruthy();
    const link = screen.getByRole("link", { name: /Learn more in Guide/i });
    expect(link.getAttribute("href")).toBe("#/guide/sleep-awake");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByText(/zero compute credits/i)).toBeNull();
  });

  it("renders GetStarted checklist and persists Don't show this again to server prefs", async () => {
    seedHelpPrefs([]);
    vi.spyOn(api, "connectedApps").mockResolvedValue([]);
    const opSpy = vi
      .spyOn(dropApiMod, "op")
      .mockResolvedValue({ hidden_help: ["apps.get_started"] });

    const { unmount } = render(<GetStarted apps={[]} />);
    expect(screen.getByRole("heading", { name: /Welcome to Drop/i })).toBeTruthy();
    expect(screen.getByText(/0 of 3 done/i)).toBeTruthy();

    const checkbox = screen.getByRole("checkbox", { name: /Don't show this again/i });
    fireEvent.click(checkbox);

    await waitFor(() => {
      expect(opSpy).toHaveBeenCalledWith("prefs.set", { hidden_help: ["apps.get_started"] });
    });
    // Remains visible on current visit until leaving the page (Crew pattern).
    expect(screen.getByRole("heading", { name: /Welcome to Drop/i })).toBeTruthy();

    // On next mount, stays hidden.
    unmount();
    render(<GetStarted apps={[]} />);
    expect(screen.queryByRole("heading", { name: /Welcome to Drop/i })).toBeNull();
  });

  it("renders Guide glossary and resets dismissed tips with Show all tips again", async () => {
    seedHelpPrefs(["apps.get_started", "page.credits"]);
    const opSpy = vi
      .spyOn(dropApiMod, "op")
      .mockResolvedValue({ hidden_help: [] });

    render(<Guide hash="#/guide/sleep-awake" />);
    expect(screen.getByRole("heading", { name: /How Drop works/i })).toBeTruthy();
    expect(screen.getByText(/2 dismissed tips are hidden/i)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Show all tips again/i }));
    await waitFor(() => {
      expect(opSpy).toHaveBeenCalledWith("prefs.set", { hidden_help: [] });
      expect(screen.getByText(/All tips, walkthroughs, and page guides will appear again/i)).toBeTruthy();
    });
  });

  it("replaces prepaid pay-only-for-use copy with metered Enterprise copy in Guide", () => {
    render(<Guide hash="#/guide" billingMode="metered" />);
    expect(screen.getByText("Transparent usage & backups")).toBeTruthy();
    expect(screen.getByText("Covered by your organization.")).toBeTruthy();
    expect(screen.getByRole("link", { name: /Open Usage/i })).toBeTruthy();
    expect(screen.queryByText("Pay only for use")).toBeNull();
    expect(screen.queryByText(/No card required to try/i)).toBeNull();
    expect(screen.queryByText(/Negative balance allowance/i)).toBeNull();
  });

  it("resets dismissed help tips live from AccountMenu and immediately re-shows PageExplainer", async () => {
    seedHelpPrefs(["page.admin-nodes"]);
    const opSpy = vi.spyOn(dropApiMod, "op").mockResolvedValue({ hidden_help: [] });

    render(
      <>
        <PageExplainer id={helpIds.page("admin-nodes")} topic="admin-nodes" />
        <AccountMenu email="admin@example.test" role="admin" />
      </>,
    );

    expect(screen.queryByLabelText(/About Nodes/i)).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    const resetBtn = screen.getByRole("button", { name: /Reset help tips \(1\)/i });
    fireEvent.click(resetBtn);

    await waitFor(() => {
      expect(opSpy).toHaveBeenCalledWith("prefs.set", { hidden_help: [] });
      expect(screen.getByLabelText(/About Nodes/i)).toBeTruthy();
    });
  });

  it("shows Admin & operations section in Guide for admins", () => {
    render(<Guide hash="#/guide/control-plane" admin />);
    expect(screen.getByText(/Admin & operations/i)).toBeTruthy();
    expect(screen.getByText("Control plane observability")).toBeTruthy();
  });
});
