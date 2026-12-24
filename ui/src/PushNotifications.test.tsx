import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import PushNotifications, { PushQuickBanner } from "./PushNotifications";
import { dropApi, type PushStatusResult } from "./dropApi";

function mockStatus(overrides: Partial<PushStatusResult> = {}): PushStatusResult {
  return {
    enabled: true,
    public_key: "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4",
    available_topics: ["incidents", "support"],
    subscriptions: [],
    ...overrides,
  };
}

describe("PushNotifications", () => {
  const origUserAgent = Object.getOwnPropertyDescriptor(navigator, "userAgent");
  const origServiceWorker = Object.getOwnPropertyDescriptor(navigator, "serviceWorker");
  const origPushManager = Object.getOwnPropertyDescriptor(window, "PushManager");
  const origNotification = Object.getOwnPropertyDescriptor(window, "Notification");

  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
    if (origUserAgent) Object.defineProperty(navigator, "userAgent", origUserAgent);
    if (origServiceWorker) Object.defineProperty(navigator, "serviceWorker", origServiceWorker);
    else delete (navigator as unknown as Record<string, unknown>).serviceWorker;
    if (origPushManager) Object.defineProperty(window, "PushManager", origPushManager);
    else delete (window as unknown as Record<string, unknown>).PushManager;
    if (origNotification) Object.defineProperty(window, "Notification", origNotification);
    else delete (window as unknown as Record<string, unknown>).Notification;
    delete (navigator as unknown as Record<string, unknown>).standalone;
  });

  it("shows Add to Home Screen instructions on iOS Safari outside standalone mode", async () => {
    Object.defineProperty(navigator, "userAgent", {
      configurable: true,
      value: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1",
    });
    vi.spyOn(dropApi, "pushStatus").mockResolvedValue(mockStatus());

    render(<PushNotifications />);
    expect(await screen.findByText(/Share → Add to Home Screen/i)).toBeInTheDocument();
  });

  it("requests permission on click, subscribes via PushManager, and sends a test notification", async () => {
    Object.defineProperty(navigator, "userAgent", {
      configurable: true,
      value: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1",
    });
    Object.defineProperty(navigator, "standalone", { configurable: true, value: true });

    const callOrder: string[] = [];
    const fakeSub = {
      endpoint: "https://web.push.apple.com/QGtest1234567890",
      options: {},
      getKey: (name: string) => {
        if (name === "p256dh") {
          const b = new Uint8Array(65);
          b[0] = 4;
          return b.buffer;
        }
        return new Uint8Array(16).fill(7).buffer;
      },
      unsubscribe: vi.fn().mockResolvedValue(true),
    };
    const fakeReg = {
      pushManager: {
        getSubscription: vi.fn().mockResolvedValue(null),
        subscribe: vi.fn().mockImplementation(async () => {
          callOrder.push("subscribe");
          return fakeSub;
        }),
      },
    };
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: {
        register: vi.fn().mockImplementation(async () => {
          callOrder.push("register");
          return fakeReg;
        }),
        getRegistration: vi.fn().mockResolvedValue(null),
        ready: Promise.resolve(fakeReg),
      },
    });
    Object.defineProperty(window, "PushManager", { configurable: true, value: function PushManager() {} });
    const requestPermission = vi.fn().mockImplementation(async () => {
      callOrder.push("requestPermission");
      return "granted";
    });
    Object.defineProperty(window, "Notification", {
      configurable: true,
      value: { permission: "default", requestPermission },
    });

    const subView = {
      id: "sub000000000001",
      label: "iPhone Safari",
      endpoint_host: "web.push.apple.com",
      topics: ["incidents", "support"] as ("incidents" | "support")[],
      created: "2026-12-24T10:00:00Z",
      updated: "2026-12-24T10:00:00Z",
      fail_count: 0,
    };
    const statusSpy = vi
      .spyOn(dropApi, "pushStatus")
      .mockResolvedValueOnce(mockStatus({ subscriptions: [] }))
      .mockResolvedValue(mockStatus({ subscriptions: [subView] }));
    const subscribeSpy = vi
      .spyOn(dropApi, "pushSubscribe")
      .mockResolvedValue({ subscription: subView, created: true });
    const testSpy = vi.spyOn(dropApi, "pushTest").mockResolvedValue({
      sent: 1,
      failed: 0,
      removed: 0,
      outcomes: [{ id: subView.id, label: subView.label, endpoint_host: subView.endpoint_host, ok: true, status_code: 201 }],
    });

    render(<PushNotifications />);
    const enableBtn = await screen.findByRole("button", { name: /Enable on this device/i });
    fireEvent.click(enableBtn);

    await waitFor(() => expect(subscribeSpy).toHaveBeenCalledTimes(1));
    // Verify Notification.requestPermission was called BEFORE serviceWorker.register (critical iOS Safari rule).
    expect(callOrder[0]).toBe("requestPermission");
    expect(callOrder).toEqual(["requestPermission", "register", "subscribe"]);

    expect(await screen.findByText("web.push.apple.com")).toBeInTheDocument();
    const testBtn = screen.getByRole("button", { name: /Send test notification/i });
    fireEvent.click(testBtn);
    await waitFor(() => expect(testSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByText(/Test notification sent/i)).toBeInTheDocument();
    expect(statusSpy).toHaveBeenCalled();
  });

  it("handles denied permission gracefully", async () => {
    Object.defineProperty(navigator, "userAgent", { configurable: true, value: "Mozilla/5.0 Chrome/130.0" });
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: { getRegistration: vi.fn().mockResolvedValue(null), register: vi.fn(), ready: Promise.resolve({}) },
    });
    Object.defineProperty(window, "PushManager", { configurable: true, value: function PushManager() {} });
    Object.defineProperty(window, "Notification", {
      configurable: true,
      value: { permission: "denied", requestPermission: vi.fn() },
    });
    vi.spyOn(dropApi, "pushStatus").mockResolvedValue(mockStatus());

    render(<PushNotifications />);
    expect(await screen.findByText(/Notifications are blocked in browser settings/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Enable on this device/i })).toBeDisabled();
  });

  it("hides PushQuickBanner when server push is disabled", async () => {
    vi.spyOn(dropApi, "pushStatus").mockResolvedValue(mockStatus({ enabled: false, public_key: "" }));
    const { container } = render(<PushQuickBanner context="incidents" />);
    await waitFor(() => expect(dropApi.pushStatus).toHaveBeenCalled());
    expect(container.textContent).toBe("");
  });

  it("renders developer-scoped topics including doorbell and custom app incidents", async () => {
    Object.defineProperty(navigator, "userAgent", { configurable: true, value: "Mozilla/5.0 Chrome/130.0" });
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: { getRegistration: vi.fn().mockResolvedValue(null), register: vi.fn(), ready: Promise.resolve({}) },
    });
    Object.defineProperty(window, "PushManager", { configurable: true, value: function PushManager() {} });
    Object.defineProperty(window, "Notification", {
      configurable: true,
      value: { permission: "default", requestPermission: vi.fn() },
    });
    vi.spyOn(dropApi, "pushStatus").mockResolvedValue(
      mockStatus({ available_topics: ["inbox", "doorbell", "incidents", "support"] }),
    );

    render(<PushNotifications role="developer" />);
    expect(await screen.findByText(/App doorbell \(Forms, Sites, Crew\)/i)).toBeInTheDocument();
    expect(screen.getByText(/Custom app incidents/i)).toBeInTheDocument();
    expect(screen.getByText(/Action Inbox approvals & alerts/i)).toBeInTheDocument();
  });
});
