import { afterEach, describe, expect, it } from "vitest";
import {
  appHash,
  appRouteFromHash,
  catalogProductFromHash,
  catalogProductHash,
  inviteEmailFromHash,
  loginReturnHash,
  oauthTargetFromHash,
  peekLoginReturn,
  readEmailLoginLink,
  rememberLoginReturn,
  safeOAuthTarget,
  takeLoginReturn,
  viewFromHash,
} from "./routes";

afterEach(() => localStorage.clear());

describe("routes", () => {
  it("knows its pages and defaults to the apps", () => {
    expect(viewFromHash("#/connect")).toBe("connect");
    expect(viewFromHash("#/backups")).toBe("backups");
    expect(viewFromHash("#/schedules")).toBe("schedules");
    expect(viewFromHash("#/schedules?app=app000000000001")).toBe("schedules");
    expect(viewFromHash("#/credits")).toBe("credits");
    expect(viewFromHash("#/credits?checkout_id=chk_123")).toBe("credits");
    expect(viewFromHash("#/apps")).toBe("apps");
    expect(viewFromHash("#/admin/users")).toBe("admin-users");
    expect(viewFromHash("#/admin/nodes")).toBe("admin-nodes");
    expect(viewFromHash("#/admin/other")).toBe("apps");
    expect(viewFromHash("")).toBe("apps");
    expect(viewFromHash("#/catalog")).toBe("catalog");
    expect(viewFromHash("#/flow")).toBe("developer");
    expect(viewFromHash("#/developer")).toBe("developer");
    expect(viewFromHash("#/catalog/sites")).toBe("catalog");
    expect(viewFromHash("#/catalog/sites?ref=web")).toBe("catalog");
    expect(viewFromHash("#/catalog/INVALID")).toBe("apps");
    expect(viewFromHash("#/apps/new")).toBe("catalog");
    expect(viewFromHash("#/apps/app000000000001")).toBe("app");
    expect(viewFromHash("#/apps/app000000000001/env")).toBe("app");
    expect(viewFromHash("#/apps/not-an-id")).toBe("apps");
    expect(viewFromHash("#/deploy")).toBe("apps");
    expect(loginReturnHash("#/deploy")).toBeNull();
  });
  it("reads an app's page and tab", () => {
    expect(appRouteFromHash("#/apps/app000000000001")).toEqual({ id: "app000000000001", tab: "overview" });
    expect(appRouteFromHash("#/apps/app000000000001/settings")).toEqual({ id: "app000000000001", tab: "settings" });
    expect(appRouteFromHash("#/apps/app000000000001/releases")).toEqual({ id: "app000000000001", tab: "releases" });
    expect(appRouteFromHash("#/apps/app000000000001/usage")).toEqual({ id: "app000000000001", tab: "usage" });
    expect(appRouteFromHash("#/apps/app000000000001/other")).toBeNull();
    expect(appRouteFromHash("#/apps/new")).toBeNull();
    expect(appHash("app000000000001", "env")).toBe("#/apps/app000000000001/env");
    expect(loginReturnHash("#/apps/app000000000001/env")).toBe("#/apps/app000000000001");
  });
  it("reads a catalog product deep link", () => {
    expect(catalogProductFromHash("#/catalog/sites")).toBe("sites");
    expect(catalogProductFromHash("#/catalog/my-app-2?utm=1")).toBe("my-app-2");
    expect(catalogProductHash("sites")).toBe("#/catalog/sites");
    expect(catalogProductFromHash("#/catalog")).toBe("");
    expect(catalogProductFromHash("#/catalog/")).toBe("");
    expect(catalogProductFromHash("#/catalog/a")).toBe("");
    expect(catalogProductFromHash("#/catalog/Sites")).toBe("");
    expect(catalogProductFromHash("#/catalog/sites/extra")).toBe("");
    expect(catalogProductFromHash("#/apps/new")).toBe("");
  });
  it("reads the address of an invite's sign-in URL", () => {
    expect(inviteEmailFromHash("#/invite?email=friend%40example.test")).toBe("friend@example.test");
    expect(inviteEmailFromHash("#/invite?email=a%40b&email=c%40d")).toBe("");
    expect(inviteEmailFromHash("#/invite?email=not-an-address")).toBe("");
    expect(inviteEmailFromHash("#/apps?email=friend%40example.test")).toBe("");
  });
  it("reads only well-formed email links", () => {
    expect(readEmailLoginLink("#/login?otpId=abc123&otp=12345678")).toEqual({ otpId: "abc123", password: "12345678" });
    expect(readEmailLoginLink("#/login?otpId=abc&otpId=def&otp=12345678")).toEqual({ otpId: "", password: "" });
    expect(readEmailLoginLink("#/login?otpId=a b&otp=1234")).toEqual({ otpId: "", password: "" });
    expect(readEmailLoginLink("#/apps")).toBeNull();
  });
  it("follows only the consent page of this origin", () => {
    expect(safeOAuthTarget("/oauth/authorize?client_id=x")).toBe("/oauth/authorize?client_id=x");
    for (const bad of ["https://evil.example.test/oauth/authorize?x", "//evil.example.test/oauth/authorize?x", "/oauth/token?x", "/oauth/authorize", "/oauth/authorize?x#y", "/oauth/authorize?\u0000"])
      expect(safeOAuthTarget(bad)).toBeNull();
    expect(oauthTargetFromHash("#/signin?next=" + encodeURIComponent("/oauth/authorize?a=1"))).toBe("/oauth/authorize?a=1");
    expect(oauthTargetFromHash("#/signin?next=a&next=b")).toBeNull();
  });
  it("remembers a return place once, only in the forms it writes", () => {
    const signin = "#/signin?next=" + encodeURIComponent("/oauth/authorize?a=1");
    expect(loginReturnHash(signin)).toBe(signin);
    expect(loginReturnHash("#/connect")).toBe("#/connect");
    expect(loginReturnHash("#/catalog")).toBe("#/catalog");
    expect(loginReturnHash("#/flow")).toBe("#/flow");
    expect(loginReturnHash("#/catalog/sites")).toBe("#/catalog/sites");
    expect(loginReturnHash("#/catalog/sites?ref=web")).toBe("#/catalog/sites");
    expect(loginReturnHash("#/catalog/INVALID")).toBeNull();
    expect(loginReturnHash("#/custom/new")).toBe("#/custom/new");
    expect(loginReturnHash("#/admin/releases")).toBe("#/admin/releases");
    expect(loginReturnHash("#/apps")).toBeNull();
    rememberLoginReturn("#/catalog/sites");
    expect(peekLoginReturn()).toBe("#/catalog/sites");
    expect(takeLoginReturn()).toBe("#/catalog/sites");
    expect(peekLoginReturn()).toBeNull();
    expect(takeLoginReturn()).toBeNull();
    localStorage.setItem("drop.reader.login_return", JSON.stringify({ hash: "#/catalog/sites?extra=1", expires: Date.now() + 1000 }));
    expect(takeLoginReturn()).toBeNull();
    rememberLoginReturn(signin);
    expect(takeLoginReturn()).toBe(signin);
    expect(takeLoginReturn()).toBeNull();
    rememberLoginReturn("#/admin/releases");
    expect(takeLoginReturn()).toBe("#/admin/releases");
    rememberLoginReturn("#/custom/new");
    expect(takeLoginReturn()).toBe("#/custom/new");
    localStorage.setItem("drop.reader.login_return", JSON.stringify({ hash: "#/elsewhere", expires: Date.now() + 1000 }));
    expect(takeLoginReturn()).toBeNull();
  });
});
