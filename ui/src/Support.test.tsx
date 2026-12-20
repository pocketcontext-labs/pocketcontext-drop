import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import Support from "./Support";
import AdminSupport from "./AdminSupport";
import { dropApi } from "./dropApi";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Support UI", () => {
  it("prefills app and shows transparent diagnostics preview on #/support/new", async () => {
    vi.spyOn(dropApi, "listApps").mockResolvedValue({
      apps: [
        {
          id: "aaaaaaaaaaaaaaa",
          name: "My Forms",
          slug: "my-forms",
          product: "forms",
          hostname: "my-forms.example.test",
          desired_state: "on-request",
          idle_timeout_ms: 300000,
          vcpu: 1,
          memory_mib: 256,
          disk_mib: 1024,
          http_port: 8080,
          hook_port: 0,
          executable_name: "server",
          args: [],
          env: {},
          health_kind: "tcp",
          health_path: "",
          deployment_seq: 1,
          deployment_id: "d-aaaaaaaaaaaaaaa-dep-1",
          archived: false,
          archived_at: "",
          created: "2026-12-13T00:00:00Z",
          updated: "2026-12-13T00:00:00Z",
          nib_app_id: "d-aaaaaaaaaaaaaaa",
          volume_id: "d-aaaaaaaaaaaaaaa-vol",
          owner: "u1",
          owner_email: "alice@example.test",
          kind: "ordinary",
          sign_in_email_enabled: false,
          current_release: "",
          disk_locked: false,
        },
      ],
      has_more: false,
      quota: { used: 1024, limit: 10240, unlimited: false },
    });
    vi.spyOn(dropApi, "getSupportDiagnostics").mockResolvedValue({
      app: "aaaaaaaaaaaaaaa",
      app_slug: "my-forms",
      product: "forms",
      diagnostics: { captured_at: "2026-12-14T00:00:00Z", app: { phase: "running" } },
    });
    const createSpy = vi.spyOn(dropApi, "createSupportTicket").mockResolvedValue({
      ticket: {
        id: "ttttttttttttttt",
        owner: "u1",
        app: "aaaaaaaaaaaaaaa",
        app_slug: "my-forms",
        product: "forms",
        kind: "bug",
        status: "open",
        subject: "Form button stuck",
        notify_email: true,
        message_count: 1,
        last_actor: "user",
        last_message_at: "2026-12-14T00:00:00Z",
        created: "2026-12-14T00:00:00Z",
        updated: "2026-12-14T00:00:00Z",
      },
      messages: [],
    });

    render(<Support hash="#/support/new?app=aaaaaaaaaaaaaaa&kind=bug" />);

    await waitFor(() => {
      expect(screen.getByText(/Preview exact diagnostic metadata/i)).toBeTruthy();
    });
    fireEvent.change(screen.getByPlaceholderText(/Short summary/i), {
      target: { value: "Form button stuck" },
    });
    fireEvent.change(screen.getByPlaceholderText(/What were you trying to do/i), {
      target: { value: "Clicking save did not submit." },
    });
    fireEvent.click(screen.getByRole("button", { name: /Submit ticket/i }));

    await waitFor(() => {
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          kind: "bug",
          subject: "Form button stuck",
          app: "aaaaaaaaaaaaaaa",
          include_diagnostics: true,
          notify_email: true,
        }),
      );
    });
  });

  it("renders admin incidents summary and wake panel", async () => {
    vi.spyOn(dropApi, "listSupportTickets").mockResolvedValue({
      tickets: [],
      has_more: false,
      counts: { open: 0, waiting_on_user: 0, resolved: 0, closed: 0 },
    });
    vi.spyOn(dropApi, "listIncidents").mockResolvedValue({
      incidents: [
        {
          id: "iiiiiiiiiiiiiii",
          dedup_key: "app_http_5xx:aaaaaaaaaaaaaaa",
          kind: "app_http_5xx",
          severity: "critical",
          status: "open",
          app: "aaaaaaaaaaaaaaa",
          app_slug: "my-forms",
          product: "forms",
          product_version: "0.5.0",
          summary: "App my-forms returned 12 HTTP 5xx responses this hour",
          count: 3,
          first_seen: "2026-12-14T00:00:00Z",
          last_seen: "2026-12-14T00:05:00Z",
        },
      ],
      has_more: false,
      summary: {
        open: 1,
        acknowledged: 0,
        resolved: 0,
        critical: 1,
        offline_nodes: 0,
        degraded_apps: 0,
        recent_http_5xx: 12,
      },
    });
    vi.spyOn(dropApi, "getWakeStatus").mockResolvedValue({
      mode: "direct",
      configured: true,
      wake_path: "/.well-known/drop/wake",
      wake_host: "drop.bigconfig.website",
      subscribers_total: 1,
      wildcard_subscribers: 0,
      connected_topics: ["support", "incidents"],
      available_topics: ["support", "incidents"],
    });
    vi.spyOn(dropApi, "getWakeWebhook").mockResolvedValue({
      enabled: false,
      url_configured: false,
      secret_configured: false,
      topics: ["support", "incidents"],
      available_topics: ["support", "incidents"],
      last_test_ok: false,
    });

    render(<AdminSupport hash="#/admin/incidents" initialTab="incidents" />);

    await waitFor(() => {
      expect(screen.getByText(/App my-forms returned 12 HTTP 5xx/i)).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("tab", { name: /Agent Wake/i }));
    await waitFor(() => {
      expect(screen.getByRole("heading", { name: /SSE Doorbell/i })).toBeTruthy();
      expect(screen.getByRole("heading", { name: /Outbound Wake Webhook/i })).toBeTruthy();
    });
  });

  it("filters admin incidents by category and renders diagnostic highlights", async () => {
    vi.spyOn(dropApi, "listSupportTickets").mockResolvedValue({
      tickets: [],
      has_more: false,
      counts: { open: 0, waiting_on_user: 0, resolved: 0, closed: 0 },
    });
    vi.spyOn(dropApi, "listIncidents").mockResolvedValue({
      incidents: [
        {
          id: "inc000000000001",
          dedup_key: "app_s3_upstream_error:a1",
          kind: "app_s3_upstream_error",
          severity: "critical",
          status: "open",
          app: "a1",
          app_slug: "sites-demo",
          node: "n1",
          node_name: "drop-ax41",
          summary: "App sites-demo S3 objects grew for 3+ days to 684 (3 MiB)",
          detail: {
            last_upstream_error: "DeleteObjects:400:BadDigest",
            versions: 1420,
          },
          count: 12,
          first_seen: "2026-12-19T12:00:00Z",
          last_seen: "2026-12-19T12:10:00Z",
        },
        {
          id: "inc000000000002",
          dedup_key: "node_smtp_failed:n1",
          kind: "node_smtp_failed",
          severity: "warning",
          status: "open",
          node: "n1",
          node_name: "drop-ax41",
          summary: "Node drop-ax41 guest sign-in SMTP failed (2 this hour)",
          detail: { last_phase: "auth" },
          count: 2,
          first_seen: "2026-12-19T12:05:00Z",
          last_seen: "2026-12-19T12:11:00Z",
        },
      ],
      has_more: false,
      summary: {
        open: 2,
        acknowledged: 0,
        resolved: 0,
        critical: 1,
        offline_nodes: 0,
        degraded_apps: 0,
        recent_http_5xx: 0,
        storage_alerts: 1,
        platform_alerts: 1,
      },
    });

    render(<AdminSupport hash="#/admin/incidents" initialTab="incidents" />);

    await waitFor(() => {
      expect(screen.getByText(/Last error: DeleteObjects:400:BadDigest/i)).toBeTruthy();
      expect(screen.getByText(/Versions: 1420/i)).toBeTruthy();
      expect(screen.getByText(/Phase: auth/i)).toBeTruthy();
    });

    fireEvent.click(screen.getByRole("button", { name: /Storage & S3 \(1\)/i }));
    await waitFor(() => {
      expect(screen.getByText(/App sites-demo S3 objects grew/i)).toBeTruthy();
      expect(screen.queryByText(/guest sign-in SMTP failed/i)).toBeNull();
    });
  });

  it("prefills billing topic and subject when requesting a soft limit increase", async () => {
    vi.spyOn(dropApi, "listApps").mockResolvedValue({
      apps: [],
      has_more: false,
      quota: { used: 0, limit: 10240, unlimited: false },
    });
    vi.spyOn(dropApi, "getSupportDiagnostics").mockResolvedValue({
      diagnostics: {
        captured_at: "2026-12-14T00:00:00Z",
        account_limits: { apps_count: 2, app_limit: 10, unfunded_app_limit: 2, funded_app_limit: 10 },
      },
    });

    render(<Support hash="#/support/new?kind=billing&subject=Request+app+limit+increase&source=credits" />);

    await waitFor(() => {
      const billingBtn = screen.getByRole("button", { name: /Billing/i });
      expect(billingBtn.getAttribute("aria-pressed")).toBe("true");
    });
    const summaryInput = screen.getByPlaceholderText(/Short summary of the issue/i) as HTMLInputElement;
    expect(summaryInput.value).toBe("Request app limit increase");
  });

  it("shows explicit status actions, reply visibility switcher, and Send & resolve on admin ticket detail", async () => {
    const ticket = {
      id: "ttttttttttttttt",
      owner: "u1",
      owner_email: "alice@example.test",
      app: "aaaaaaaaaaaaaaa",
      app_slug: "atlas-demo",
      product: "atlas",
      kind: "bug" as const,
      status: "open" as const,
      subject: "Foo",
      notify_email: true,
      message_count: 1,
      last_actor: "user" as const,
      last_message_at: "2026-12-14T00:00:00Z",
      created: "2026-12-14T00:00:00Z",
      updated: "2026-12-14T00:00:00Z",
    };
    vi.spyOn(dropApi, "listSupportTickets").mockResolvedValue({
      tickets: [ticket],
      has_more: false,
      counts: { open: 1, waiting_on_user: 0, resolved: 0, closed: 0 },
    });
    vi.spyOn(dropApi, "getSupportTicket").mockResolvedValue({
      ticket,
      messages: [
        {
          id: "m1",
          ticket: ticket.id,
          author: "u1",
          author_email: "alice@example.test",
          author_role: "user",
          body: "Bar",
          internal_note: false,
          created: "2026-12-14T00:00:00Z",
        },
      ],
      live_context: { account_role: "developer" },
    });
    const updateSpy = vi.spyOn(dropApi, "updateSupportTicket").mockResolvedValue({
      ticket: { ...ticket, status: "waiting_on_user" },
      messages: [],
    });
    const replySpy = vi.spyOn(dropApi, "replySupportTicket").mockResolvedValue({
      ticket: { ...ticket, status: "resolved" },
      message: {
        id: "m2",
        ticket: ticket.id,
        author: "admin1",
        author_email: "admin@example.test",
        author_role: "admin",
        body: "Fixed now.",
        internal_note: false,
        created: "2026-12-14T00:05:00Z",
      },
      email_queued: true,
    });

    render(<AdminSupport hash={`#/admin/support/${ticket.id}`} initialTab="tickets" />);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: /^Resolve$/i })).toBeTruthy();
      expect(screen.getByRole("button", { name: /^Public reply$/i }).getAttribute("aria-pressed")).toBe("true");
      expect(screen.getByText(/Visible to the customer and emailed to alice@example.test/i)).toBeTruthy();
      expect(screen.getByText(/Auto \(set Waiting on user\)/i)).toBeTruthy();
    });

    // Switch to internal note and verify private wording + Send & resolve hidden.
    fireEvent.click(screen.getByRole("button", { name: /^Internal note$/i }));
    expect(screen.getByText(/Private to admins and AI agents/i)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Send & resolve/i })).toBeNull();

    // Switch back to Public reply and use Send & resolve.
    fireEvent.click(screen.getByRole("button", { name: /^Public reply$/i }));
    fireEvent.change(screen.getByPlaceholderText(/Write a public reply/i), {
      target: { value: "Fixed now." },
    });
    fireEvent.click(screen.getByRole("button", { name: /Send & resolve/i }));

    await waitFor(() => {
      expect(replySpy).toHaveBeenCalledWith({
        ticket: ticket.id,
        body: "Fixed now.",
        internal_note: false,
        status: "resolved",
      });
    });

    // Reopen button appears after resolving.
    fireEvent.click(screen.getByRole("button", { name: /^Reopen$/i }));
    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({ ticket: ticket.id, status: "open" });
    });
  });
});
