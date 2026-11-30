import PocketBase, { BaseAuthStore, LocalAuthStore, type RecordAuthResponse } from "pocketbase";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const key = "drop.reader.auth";
const record = { id: "user00000000001", collectionName: "users", collectionId: "_pb_users_auth_" };
const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
let api: typeof import("./api");
const servicePrototype = Object.getPrototypeOf(new PocketBase().collection("users"));
function deferred<T>() {
  let resolve!: (result: T) => void;
  const promise = new Promise<T>(done => { resolve = done; });
  return { promise, resolve };
}
function pendingEmailLogin() {
  const pending = deferred<RecordAuthResponse>();
  // Actual SDK clients and isolated stores; delay only the OTP boundary.
  const otp = vi.spyOn(servicePrototype, "authWithOTP").mockImplementation(function (this: { client: PocketBase }) {
    return pending.promise.then(result => {
      this.client.authStore.save(result.token, result.record);
      return result;
    });
  });
  return { ...pending, otp };
}
beforeEach(async () => {
  vi.resetModules();
  localStorage.clear(); sessionStorage.clear();
  vi.spyOn(window, "open");
  api = await import("./api");
});
afterEach(() => {
  api.cancelLogin(); api.pb.authStore.clear();
  vi.restoreAllMocks();
});
describe("sign-in completion fences", () => {
  it.each(["cancel", "logout"])("cannot persist a delayed SDK result after %s", async action => {
    const pending = pendingEmailLogin();
    const attempt = api.loginEmail("otp000000000001", "12345678");
    const rejected = expect(attempt).rejects.toThrow(/cancel/i);
    if (action === "logout") api.logout();
    else api.cancelLogin();
    await rejected;
    pending.resolve({ token, record });
    await pending.promise; await Promise.resolve();
    expect(api.pb.authStore.token).toBe("");
    expect(localStorage.getItem(key)).toBeNull();
  });
  it("does not replace an account that signed in while the attempt was pending", async () => {
    const pending = pendingEmailLogin();
    const attempt = api.loginEmail("otp000000000001", "12345678");
    const other = { ...record, id: "user00000000002" };
    api.pb.authStore.save("other-token", other);
    pending.resolve({ token, record });
    await expect(attempt).rejects.toThrow(/session changed/i);
    expect(api.pb.authStore.record?.id).toBe(other.id);
    expect(api.pb.authStore.token).toBe("other-token");
  });
  it.each([null, key])("cancels an anonymous pending attempt on another tab’s logout (%s)", async storageKey => {
    const pending = pendingEmailLogin();
    const attempt = api.loginEmail("otp000000000001", "12345678");
    const rejected = expect(attempt).rejects.toThrow(/cancel/i);
    window.dispatchEvent(new StorageEvent("storage", { key: storageKey, storageArea: localStorage }));
    await rejected;
    pending.resolve({ token, record });
    await pending.promise; await Promise.resolve();
    expect(api.pb.authStore.token).toBe("");
    expect(localStorage.getItem(key)).toBeNull();
  });
});
describe("SDK browser auth storage", () => {
  it("discards a stored identity from another collection", async () => {
    localStorage.setItem(key, JSON.stringify({ token, record: { ...record, collectionName: "_superusers" } }));
    vi.resetModules(); api = await import("./api");
    expect(api.pb.authStore.token).toBe("");
  });
  it("uses the named LocalAuthStore across reloads", async () => {
    localStorage.setItem(key, JSON.stringify({ token, record }));
    vi.resetModules(); api = await import("./api");
    expect(api.pb.authStore).toBeInstanceOf(LocalAuthStore);
    expect(api.pb.authStore.record?.id).toBe(record.id);
    api.pb.authStore.clear();
    api.pb.authStore.save(token, record);
    expect(JSON.parse(localStorage.getItem(key)!)).toMatchObject({ token, record });
  });
  it("keeps a usable memory session when local storage writes are blocked", async () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("Blocked", "SecurityError"); });
    vi.resetModules(); api = await import("./api");
    expect(api.pb.authStore).toBeInstanceOf(BaseAuthStore);
    expect(api.pb.authStore).not.toBeInstanceOf(LocalAuthStore);
    api.pb.authStore.save(token, record);
    expect(api.pb.authStore.isValid).toBe(true);
    api.logout(); expect(api.pb.authStore.token).toBe("");
  });
  it("clears the session on another tab's localStorage.clear event", () => {
    api.pb.authStore.save(token, record);
    const generation = api.sessionGeneration;
    localStorage.clear();
    window.dispatchEvent(new StorageEvent("storage", { key: null, storageArea: localStorage }));
    expect(api.pb.authStore.token).toBe("");
    expect(api.sessionGeneration).toBeGreaterThan(generation);
  });
});

describe("email sign-in and competing attempts", () => {
  it("persists email link login without opening a popup", async () => {
    const otp = vi.spyOn(servicePrototype, "authWithOTP").mockResolvedValue({ token, record });
    await api.loginEmail("otp000000000001", "12345678", "v1");
    expect(otp).toHaveBeenCalledWith("otp000000000001", "12345678", { headers: { "X-Drop-Accept-Terms": "v1" } });
    expect(window.open).not.toHaveBeenCalled();
    expect(api.pb.authStore.token).toBe(token);
    expect(JSON.parse(localStorage.getItem(key)!)).toMatchObject({ token, record });
  });
  it("keeps the newer identity after a superseded attempt completes", async () => {
    const first = pendingEmailLogin();
    const attempt = api.loginEmail("otp000000000001", "12345678");
    const rejected = expect(attempt).rejects.toThrow(/cancel/i);
    const other = { ...record, id: "user00000000002" };
    first.otp.mockResolvedValueOnce({ token, record: other });
    await api.loginEmail("otp000000000002", "87654321"); await rejected;
    first.resolve({ token, record }); await first.promise; await Promise.resolve();
    expect(api.pb.authStore.record?.id).toBe(other.id);
  });
  it("reports a failed sign-in without storing a session", async () => {
    vi.spyOn(servicePrototype, "authWithOTP").mockRejectedValue(new Error("Failed to authenticate."));
    await expect(api.loginEmail("otp000000000001", "wrong")).rejects.toThrow("Failed to authenticate.");
    expect(api.pb.authStore.token).toBe("");
  });
});

describe("email sign-in codes", () => {
  it("redeems a 6-digit code on the isolated client and saves its session", async () => {
    const send = vi.spyOn(PocketBase.prototype, "send").mockResolvedValue({ token, record });
    await api.loginEmailCode("otp000000000001", "123456", "v1");
    expect(send).toHaveBeenCalledWith("/api/collections/users/auth-with-otp-code", {
      method: "POST",
      body: { otpId: "otp000000000001", code: "123456" },
      headers: { "X-Drop-Accept-Terms": "v1" },
    });
    expect(api.pb.authStore.token).toBe(token);
    expect(JSON.parse(localStorage.getItem(key)!)).toMatchObject({ token, record });
  });
  it("does not store a session for a used or expired code", async () => {
    vi.spyOn(PocketBase.prototype, "send").mockRejectedValue(Object.assign(new Error("This sign-in code is used or expired."), { status: 401 }));
    await expect(api.loginEmailCode("otp000000000001", "123456")).rejects.toThrow(/used or expired/);
    expect(api.pb.authStore.token).toBe("");
  });
  it("rejects an identity from another collection", async () => {
    vi.spyOn(PocketBase.prototype, "send").mockResolvedValue({ token, record: { ...record, collectionName: "_superusers" } });
    await expect(api.loginEmailCode("otp000000000001", "123456")).rejects.toThrow(/identity/);
    expect(api.pb.authStore.token).toBe("");
  });
});
