import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import FlowPage, { ENTERPRISE_BUILDER_ROLE_HASH, ENTERPRISE_TRIAL_URL } from "./FlowPage";

afterEach(cleanup);

describe("FlowPage", () => {
  it("guides Pay-As-You-Go users toward a Drop Enterprise trial and switches n8n workflow examples without code", () => {
    render(<FlowPage builder={false} edition="standard" billingMode="prepaid" />);

    expect(
      screen.getByRole("heading", {
        name: /Replace n8n with AI-built automations on Drop Enterprise/i,
      }),
    ).toBeVisible();

    const trialLinks = screen.getAllByRole("link", {
      name: /Request Enterprise trial/i,
    });
    expect(trialLinks.length).toBeGreaterThanOrEqual(2);
    expect(trialLinks[0]).toHaveAttribute("href", ENTERPRISE_TRIAL_URL);

    // Switch workflow example tabs
    fireEvent.click(screen.getByRole("tab", { name: /Scheduled Daily Digest/i }));
    expect(screen.getByText(/Drop Schedule wakes at 08:30/i)).toBeVisible();
  });

  it("offers an in-app Builder role request to Users on Drop Enterprise", () => {
    render(<FlowPage builder={false} edition="enterprise" billingMode="metered" />);

    const roleLinks = screen.getAllByRole("link", {
      name: /Request Builder role/i,
    });
    expect(roleLinks.length).toBeGreaterThanOrEqual(1);
    expect(roleLinks[0]).toHaveAttribute("href", ENTERPRISE_BUILDER_ROLE_HASH);
  });

  it("lets Users switch directly to Builder in Enterprise Demo mode", () => {
    const onSwitchRole = vi.fn();
    render(
      <FlowPage
        builder={false}
        edition="enterprise_demo"
        billingMode="metered"
        enterpriseDemo={{
          enabled: true,
          can_switch_role: true,
          org_name: "Acme Dev",
          domains: ["acme.test"],
        }}
        onSwitchRole={onSwitchRole}
      />,
    );

    const switchButtons = screen.getAllByRole("button", {
      name: /Switch to Builder role/i,
    });
    expect(switchButtons.length).toBeGreaterThanOrEqual(1);
    fireEvent.click(switchButtons[0]);
    expect(onSwitchRole).toHaveBeenCalledWith("builder");
  });

  it("shows direct Flow deployment actions when Builder role is active", () => {
    render(<FlowPage builder edition="enterprise" billingMode="metered" />);

    expect(
      screen.getByRole("link", { name: /Deploy a Flow workflow/i }),
    ).toHaveAttribute("href", "#/custom/new");
  });
});
