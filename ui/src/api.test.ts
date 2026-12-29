import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  api,
  connection,
  logout,
  pb,
  refreshSession,
  validName,
  validSlug,
  watchAdminDirectory,
  watchAdminNodes,
  watchApps,
  watchAppRuntime,
  watchCustomTopic,
} from "./api";

const user = { id: "user00000000001", collectionId: "_pb_users_auth_", collectionName: "users" };
const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

beforeEach(() => pb.authStore.save(token, user));
afterEach(() => {
  vi.restoreAllMocks();
  pb.authStore.clear();
});

describe("requests", () => {
  it("clears the session when the server rejects its token", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(json({ message: "Unauthorized" }, 401));
    await expect(pb.send("/api/drop/op", { method: "POST", body: { op: "app.list" } })).rejects.toMatchObject({ status: 401 });
    expect(pb.authStore.token).toBe("");
  });
  it("keeps the session when an operation is refused for the role", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(json({ status: 403, code: "forbidden", message: "Admins only.", data: {} }, 403));
    await expect(pb.send("/api/drop/op", { method: "POST", body: { op: "user.list" } })).rejects.toMatchObject({ status: 403 });
    expect(pb.authStore.token).toBe(token);
  });
  it("discards a response that arrives after the account changed", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => {
      pb.authStore.save(token, { ...user, id: "user00000000002" });
      return json({ result: { apps: [] } });
    });
    await expect(pb.send("/api/drop/op", { method: "POST", body: { op: "app.list" } })).rejects.toThrow(/Session changed/);
  });
});

describe("connection", () => {
  it("reads the email sign-in mode without reading X-Drop-Catalog", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ mode: "email" }), {
        status: 200,
        headers: { "Content-Type": "application/json", "X-Drop-Catalog": "official" },
      }),
    );
    expect(await api.loginMode()).toEqual({ mode: "email" });
  });
  it("resolves a server-verified catalog target product from auth-mode headers", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ mode: "email" }), {
        status: 200,
        headers: {
          "Content-Type": "application/json",
          "X-Drop-Target-Product": "echo",
          "X-Drop-Target-Name": "PocketContext%20Echo",
          "X-Drop-Target-Icon": "brand:echo",
        },
      }),
    );
    expect(await api.loginMode("echo")).toEqual({
      mode: "email",
      targetProduct: {
        product: "echo",
        displayName: "PocketContext Echo",
        shortName: "Echo",
        icon: "brand:echo",
      },
    });
    expect(fetchSpy).toHaveBeenCalledWith("/api/bundle/auth-mode?product=echo", expect.any(Object));
  });
  it("refuses non-email sign-in modes", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(json({ mode: "password" }));
    await expect(api.loginMode()).rejects.toThrow(/sign-in options/i);
  });
  it("reads the MCP endpoint from the protected resource document", async () => {
    const resource = `https://${location.host}/mcp`;
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(json({ resource }));
    expect(await connection()).toEqual({ kind: "mcp", url: resource });
  });
  it("refuses a hosted origin without MCP", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response("", { status: 404 }));
    await expect(connection()).rejects.toThrow(/unavailable/);
  });
  it("refuses another origin or path", async () => {
    for (const resource of ["https://evil.example.test/mcp", `http://${location.host}/mcp`, `https://${location.host}/other`, 42]) {
      vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(json({ resource }));
      await expect(connection()).rejects.toThrow(/unavailable/);
    }
  });
});

describe("writes", () => {
  it("validates the name and slug before sending", () => {
    expect(() => validName("   ")).toThrow(/Name/);
    expect(() => validName("x".repeat(81))).toThrow(/80/);
    expect(validName("x".repeat(80))).toHaveLength(80);
    for (const bad of ["ab", "1abc", "abc-", "Abc", "a_bc", "a".repeat(33)])
      expect(() => validSlug(bad)).toThrow(/slug/);
    expect(validSlug("hello-app")).toBe("hello-app");
    expect(validSlug("a".repeat(32))).toHaveLength(32);
  });
  it("subscribes to app changes and ignores events after sign-out", async () => {
    let handler = (_event: {record: {app: string}}) => {};
    const unsubscribe = vi.fn().mockResolvedValue(undefined);
    const subscribe = vi.fn(async (_topic: string, callback: typeof handler) => { handler = callback; return unsubscribe; });
    vi.spyOn(pb, "collection").mockReturnValue({ subscribe } as never);
    const notify = vi.fn();
    const stop = await watchApps(notify);
    expect(subscribe).toHaveBeenCalledWith("*", expect.any(Function));
    handler({record: {app: "removed"}});
    expect(notify).toHaveBeenCalledTimes(1);
    logout();
    handler({record: {app: "removed"}});
    expect(notify).toHaveBeenCalledTimes(1);
    stop();
    expect(unsubscribe).toHaveBeenCalled();
  });
  it("subscribes to app runtime realtime topics and ignores events after sign-out", async () => {
    vi.stubGlobal("EventSource", class {});
    try {
      const handlers: Array<() => void> = [];
      const unsubscribe = vi.fn().mockResolvedValue(undefined);
      const subscribe = vi.fn(async (_topic: string, callback: () => void) => {
        handlers.push(callback);
        return unsubscribe;
      });
      const collection = vi.spyOn(pb, "collection").mockReturnValue({ subscribe } as never);
      const notify = vi.fn();
      const stop = await watchAppRuntime("app000000000001", notify);
      expect(collection).toHaveBeenCalledWith("node_reports");
      expect(collection).toHaveBeenCalledWith("events");
      expect(collection).toHaveBeenCalledWith("apps");
      handlers[0]?.();
      expect(notify).toHaveBeenCalledWith("report");
      logout();
      handlers[0]?.();
      expect(notify).toHaveBeenCalledTimes(1);
      stop();
      expect(unsubscribe).toHaveBeenCalledTimes(3);
    } finally {
      vi.unstubAllGlobals();
    }
  });
  it("subscribes to custom realtime topics and ignores events after sign-out", async () => {
    vi.stubGlobal("EventSource", class {});
    try {
      let handler: (() => void) | undefined;
      const unsubscribe = vi.fn().mockResolvedValue(undefined);
      const subscribe = vi.fn(async (_topic: string, callback: () => void) => {
        handler = callback;
        return unsubscribe;
      });
      vi.spyOn(pb.realtime, "subscribe").mockImplementation(subscribe as never);
      const notify = vi.fn();
      const stop = await watchCustomTopic("drop_support", notify);
      expect(subscribe).toHaveBeenCalledWith("drop_support", expect.any(Function));
      handler?.();
      expect(notify).toHaveBeenCalledTimes(1);
      logout();
      handler?.();
      expect(notify).toHaveBeenCalledTimes(1);
      stop();
      expect(unsubscribe).toHaveBeenCalledTimes(1);
    } finally {
      vi.unstubAllGlobals();
    }
  });
  it("subscribes to admin directory collections and drop_incidents", async () => {
    vi.stubGlobal("EventSource", class {});
    try {
      const handlers: Array<() => void> = [];
      const unsubscribe = vi.fn().mockResolvedValue(undefined);
      const subscribeCol = vi.fn(async (_topic: string, callback: () => void) => {
        handlers.push(callback);
        return unsubscribe;
      });
      const collection = vi.spyOn(pb, "collection").mockReturnValue({ subscribe: subscribeCol } as never);
      const subscribeCustom = vi.spyOn(pb.realtime, "subscribe").mockImplementation((async (_topic: string, callback: () => void) => {
        handlers.push(callback);
        return unsubscribe;
      }) as never);
      const notify = vi.fn();
      const stop = await watchAdminDirectory(notify);
      expect(collection).toHaveBeenCalledWith("apps");
      expect(collection).toHaveBeenCalledWith("placements");
      expect(collection).toHaveBeenCalledWith("node_reports");
      expect(subscribeCustom).toHaveBeenCalledWith("drop_incidents", expect.any(Function));
      handlers[3]?.();
      expect(notify).toHaveBeenCalledTimes(1);
      stop();
      expect(unsubscribe).toHaveBeenCalledTimes(4);
    } finally {
      vi.unstubAllGlobals();
    }
  });
  it("subscribes to admin nodes collections and drop_incidents", async () => {
    vi.stubGlobal("EventSource", class {});
    try {
      const handlers: Array<() => void> = [];
      const unsubscribe = vi.fn().mockResolvedValue(undefined);
      const subscribeCol = vi.fn(async (_topic: string, callback: () => void) => {
        handlers.push(callback);
        return unsubscribe;
      });
      const collection = vi.spyOn(pb, "collection").mockReturnValue({ subscribe: subscribeCol } as never);
      const subscribeCustom = vi.spyOn(pb.realtime, "subscribe").mockImplementation((async (_topic: string, callback: () => void) => {
        handlers.push(callback);
        return unsubscribe;
      }) as never);
      const notify = vi.fn();
      const stop = await watchAdminNodes(notify);
      expect(collection).toHaveBeenCalledWith("nodes");
      expect(collection).toHaveBeenCalledWith("placements");
      expect(subscribeCustom).toHaveBeenCalledWith("drop_incidents", expect.any(Function));
      handlers[0]?.();
      expect(notify).toHaveBeenCalledTimes(1);
      stop();
      expect(unsubscribe).toHaveBeenCalledTimes(3);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("session", () => {
  it("refreshes explicitly and ignores a refresh that completes after sign-out", async () => {
    const send = vi.spyOn(pb, "send").mockImplementation(async () => {
      logout();
      return { token: "renewed", record: user };
    });
    await refreshSession();
    expect(send).toHaveBeenCalledWith("/api/collections/users/auth-refresh", { method: "POST", headers: { Authorization: token } });
    expect(pb.authStore.token).toBe("");
  });
});
