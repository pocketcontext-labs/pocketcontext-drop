import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api, pb } from "./api";
import App from "./App";
import { dropApi, type Me } from "./dropApi";
import { browserNavigation, rememberLoginReturn } from "./routes";

const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
const user = { id: "user00000000001", collectionId: "_pb_users_auth_", collectionName: "users", email: "owner@example.test" };
const noApps = { apps: [], quota: { used: 0, limit: 3, unlimited: false }, has_more: false };
const member: Me = { id: user.id, email: user.email, role: "user", admin: false, owner: false };
beforeEach(() => {
  history.replaceState(null, "", "/");
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  vi.spyOn(dropApi, "me").mockResolvedValue(member);
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  pb.authStore.clear();
  localStorage.clear();
});

it("shows email sign-in until a users session exists, then the reader, and signs out", async () => {
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  const refresh = vi.spyOn(api, "refreshSession").mockResolvedValue();
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeInTheDocument();
  act(() => pb.authStore.save(token, user));
  expect(await screen.findByRole("heading", { name: "Your apps" })).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
  expect(screen.getByText("owner@example.test")).toBeInTheDocument();
  expect(refresh).toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeInTheDocument();
  expect(pb.authStore.token).toBe("");
});

it("signs in by email on the hosted origin with the code from the email", async () => {
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  vi.spyOn(globalThis, "fetch").mockResolvedValue(Response.json({ admitted: true, needs_consent: false }));
  const request = vi.spyOn(api, "requestEmailLogin").mockResolvedValue("otp000000000001");
  const redeem = vi.spyOn(api, "loginEmailCode").mockImplementation(async () => pb.authStore.save(token, user));
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeVisible();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByRole("link", {name:"Join waitlist"})).toBeNull();
  const field = await screen.findByLabelText("Email");
  fireEvent.change(field, { target: { value: "invalid" } });
  fireEvent.blur(field);
  expect(screen.getByText("Enter a valid email address.")).toBeInTheDocument();
  expect(screen.getByRole("button", {name:"Email me a sign-in code"})).toBeDisabled();
  expect(fetch).not.toHaveBeenCalled();
  fireEvent.change(field, { target: { value: "owner@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "Email me a sign-in code" }));
  expect(await screen.findByRole("heading", { name: "Check your inbox" })).toBeInTheDocument();
  expect(request).toHaveBeenCalledWith("owner@example.test");
  fireEvent.change(screen.getByLabelText("Code from the email"), { target: { value: "123 456" } });
  expect(await screen.findByRole("heading", { name: "Your apps" })).toBeInTheDocument();
  expect(redeem).toHaveBeenCalledWith("otp000000000001", "123456");
});

it("confirms an emailed link before redeeming it and clears it from the address", async () => {
  history.replaceState(null, "", "/#/login?otpId=otp000000000001&otp=12345678901234567890123456789012");
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email", legal: {
    termsURL: "https://docs.example.test/terms", privacyURL: "https://docs.example.test/privacy", termsVersion: "new-terms",
  } });
  const redeem = vi.spyOn(api, "loginEmail").mockImplementation(async () => pb.authStore.save(token, user));
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  render(<App />);
  expect(location.hash).toBe("#/login");
  expect(redeem).not.toHaveBeenCalled();
  fireEvent.click(await screen.findByRole("checkbox"));
  fireEvent.click(await screen.findByRole("button", { name: "Continue to Drop" }));
  expect(await screen.findByRole("heading", { name: "Your apps" })).toBeInTheDocument();
  expect(redeem).toHaveBeenCalledWith("otp000000000001", "12345678901234567890123456789012", "new-terms");
});

it("returns a signed-in browser to the OAuth consent request after checking the session", async () => {
  const target = "/oauth/authorize?client_id=abc&state=x";
  history.replaceState(null, "", "/#/signin?next=" + encodeURIComponent(target));
  pb.authStore.save(token, user);
  const refresh = vi.spyOn(api, "refreshSession").mockResolvedValue();
  const replace = vi.spyOn(browserNavigation, "replace").mockImplementation(() => {});
  render(<App />);
  await vi.waitFor(() => expect(replace).toHaveBeenCalledWith(target));
  expect(refresh).toHaveBeenCalledWith(true);
});

it("ignores a sign-in return target that is not the consent page", async () => {
  history.replaceState(null, "", "/#/signin?next=" + encodeURIComponent("https://evil.example.test/"));
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const replace = vi.spyOn(browserNavigation, "replace").mockImplementation(() => {});
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Your apps" })).toBeInTheDocument();
  expect(replace).not.toHaveBeenCalled();
  expect(location.hash).toBe("#/");
});

it("opens the Connect page from its hash", async () => {
  history.replaceState(null, "", "/#/connect");
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(api, "connection").mockResolvedValue({ kind: "mcp", url: "https://drop.example.test/mcp" });
  vi.spyOn(api, "connectedApps").mockResolvedValue([]);
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Connect an assistant" })).toBeInTheDocument();
  expect(await screen.findByText("https://drop.example.test/mcp")).toBeInTheDocument();
  expect(screen.getByText("https://drop.example.test/mcp/work")).toBeInTheDocument();
  expect(await screen.findByText("No apps connected yet.")).toBeInTheDocument();
});

it("does not treat another collection's token as a reader session", async () => {
  render(<App />);
  act(() => pb.authStore.save(token, { ...user, collectionName: "_superusers" }));
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeInTheDocument();
});

it("shows admins the Users directory and everyone else Not found there", async () => {
  const apiModule = await import("./dropApi");
  history.replaceState(null, "", "/#/admin/users");
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  expect(screen.queryByRole("link", { name: "Users" })).not.toBeInTheDocument();
  cleanup();
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(apiModule, "op").mockResolvedValue({ users: [], total: 0, activation_paused: true });
  const create = vi.spyOn(dropApi, "createInvite").mockResolvedValue({
    invite: { id: "inv000000000001", email: "friend@example.test", role: "user", state: "open", invited_by: user.id, expires_at: "2026-11-26 10:00:00.000Z", used_at: "", used_by: "", revoked_at: "", created: "2026-11-19 10:00:00.000Z" },
    sign_in_url: "https://drop.example.test/#/invite?email=friend%40example.test",
  });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Users" })).toBeInTheDocument();
  expect(await screen.findByText(/New account activation is paused/)).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Users" })).toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Invite someone" }));
  fireEvent.change(screen.getByLabelText("Email"), { target: { value: "friend@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "Create invitation" }));
  expect(await screen.findByText("https://drop.example.test/#/invite?email=friend%40example.test")).toBeInTheDocument();
  expect(create).toHaveBeenCalledWith({ email: "friend@example.test", role: "user" });
});

it("fills in the address of an invite's sign-in URL", async () => {
  history.replaceState(null, "", "/#/invite?email=friend%40example.test");
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  render(<App />);
  expect(await screen.findByLabelText("Email")).toHaveValue("friend@example.test");
});

it("keeps hosted admins on administration pages and never reads tenant apps for them", async () => {
  const apiModule = await import("./dropApi");
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "me").mockResolvedValue({...member, hosted:true, admin:true, role:"admin"});
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const appReads = vi.spyOn(dropApi, "listApps");
  const directory = vi.spyOn(apiModule, "op").mockResolvedValue({users:[],total:0});
  render(<App />);
  expect(await screen.findByRole("heading", {name:"Users"})).toBeVisible();
  expect(await screen.findByText("No matching users")).toBeInTheDocument();
  expect(directory).toHaveBeenCalledWith("user.directory", expect.objectContaining({offset:0, limit:25}));
  expect(screen.queryByRole("link", {name:"Waitlist"})).toBeNull();
  expect(screen.getByRole("link", {name:"Apps"})).toHaveAttribute("href", "#/admin/apps");
  expect(appReads).not.toHaveBeenCalled();
  act(() => { location.hash = "#/apps/new"; window.dispatchEvent(new HashChangeEvent("hashchange")); });
  expect(await screen.findByRole("heading", {name:"Not found"})).toBeInTheDocument();
  expect(screen.queryByLabelText("App name")).toBeNull();
});

it("shows Incidents in navigation for developers and hides it from standard users", async () => {
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);

  // Standard user: no Incidents nav link, and #/incidents shows Not found.
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "user", hosted: true });
  history.replaceState(null, "", "/#/incidents");
  const { unmount } = render(<App />);
  expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  expect(screen.queryByRole("link", { name: /Incidents/i })).toBeNull();
  unmount();

  // Developer: sees Incidents link with badge and loads developer-scoped incidents page.
  vi.spyOn(dropApi, "me").mockResolvedValue({
    ...member,
    role: "builder",
    hosted: true,
    badges: { incidents_open: 2 },
  });
  vi.spyOn(dropApi, "listIncidents").mockResolvedValue({
    incidents: [],
    has_more: false,
    summary: { open: 0, acknowledged: 0, resolved: 0, critical: 0, offline_nodes: 0, degraded_apps: 0, recent_http_5xx: 0 },
  });
  history.replaceState(null, "", "/#/incidents");
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Custom app incidents" })).toBeInTheDocument();
  expect(screen.getByRole("link", { name: /Incidents/i })).toHaveAttribute("href", "#/incidents");
});

it("hides the admin waitlist from a hosted member including direct navigation", async () => {
  const apiModule = await import("./dropApi");
  pb.authStore.save(token, user);
  vi.spyOn(dropApi,"me").mockResolvedValue({...member, hosted:true});
  vi.spyOn(api,"refreshSession").mockResolvedValue();
  const opSpy = vi.spyOn(apiModule, "op");
  history.replaceState(null,"","/#/admin/waitlist");
  render(<App />);
  expect(await screen.findByRole("heading",{name:"Not found"})).toBeInTheDocument();
  expect(screen.queryByRole("link",{name:"Waitlist"})).toBeNull();
  expect(opSpy).not.toHaveBeenCalledWith("waitlist.list", expect.anything());
});

it("shows the official catalog to a hosted developer at #/catalog", async () => {
  const apiModule = await import("./dropApi");
  history.replaceState(null, "", "/#/catalog");
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, hosted: true, role: "builder" });
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(apiModule, "op").mockResolvedValue({
    releases: [{ product: "crew", version: "1.2", sha256: "abc", published: 1 }],
  });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Catalog" })).toBeVisible();
  expect(await screen.findByRole("button", { name: "Choose Crew" })).toBeVisible();
});

it("requests only a waitlist code for an unrecognized email and keeps consent bound to that address", async () => {
  history.replaceState(null, "", "/#/account");
  const otp = vi.spyOn(api, "requestEmailLogin");
  const signIn = vi.spyOn(api, "loginEmailCode");
  const requests: string[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const data = JSON.parse(String(init?.body));
    if (data.check_access) return Response.json({admitted:false,needs_consent:false});
    requests.push(String(input));
    if (data.code && data.code !== "123456") return Response.json({code:"invalid_input",data:{field:"code"}},{status:400});
    return Response.json({ok:true});
  });
  render(<App />);
  const field = await screen.findByLabelText("Email");
  fireEvent.change(field, {target:{value:"guest@example.test"}});
  fireEvent.click(screen.getByRole("button",{name:"Email me a sign-in code"}));
  const join = await screen.findByRole("button",{name:"Join the waitlist"});
  expect(join).toBeDisabled();
  fireEvent.click(screen.getByRole("checkbox",{name:/Waitlist Terms/}));
  fireEvent.change(field, {target:{value:"different@example.test"}});
  expect(screen.queryByRole("checkbox")).toBeNull();
  fireEvent.click(screen.getByRole("button",{name:"Email me a sign-in code"}));
  fireEvent.click(await screen.findByRole("checkbox",{name:/Waitlist Terms/}));
  fireEvent.click(screen.getByRole("button",{name:"Join the waitlist"}));
  const code = await screen.findByLabelText("Code from the email");
  fireEvent.change(code,{target:{value:"111111"}});
  fireEvent.click(screen.getByRole("button",{name:"Verify and join the waitlist"}));
  expect(await screen.findByRole("alert")).toHaveTextContent("incorrect or has expired");
  fireEvent.click(screen.getByRole("button",{name:"Resend code"}));
  await screen.findByText("Check your inbox for the latest code.");
  fireEvent.change(code,{target:{value:"123456"}});
  fireEvent.click(screen.getByRole("button",{name:"Verify and join the waitlist"}));
  await screen.findByRole("heading",{name:"You’re on the waitlist"});
  expect(requests).toEqual(["request","verify","request","verify"].map(action => "/api/drop/waitlist/"+action));
  expect(otp).not.toHaveBeenCalled();
  expect(signIn).not.toHaveBeenCalled();
});

it("requests an activation code only after Beta consent and resets it when the email changes", async () => {
  history.replaceState(null, "", "/#/account");
  vi.spyOn(api,"loginMode").mockResolvedValue({mode:"email",legal:{termsURL:"https://drop.example.test/terms",privacyURL:"https://drop.example.test/privacy",termsVersion:"v1"}});
  vi.spyOn(globalThis, "fetch").mockResolvedValue(Response.json({admitted:true,needs_consent:true}));
  const send = vi.spyOn(api,"requestEmailLogin").mockResolvedValue("otp000000000001");
  render(<App />);
  fireEvent.change(await screen.findByLabelText("Email"),{target:{value:"new@example.test"}});
  fireEvent.click(screen.getByRole("button",{name:"Email me a sign-in code"}));
  const consent = await screen.findByRole("checkbox",{name:/Beta Terms of Service/});
  expect(screen.getByRole("button",{name:"Email me a sign-in code"})).toBeDisabled();
  expect(send).not.toHaveBeenCalled();
  fireEvent.click(consent);
  fireEvent.click(screen.getByRole("button",{name:"Email me a sign-in code"}));
  await screen.findByRole("heading",{name:"Check your inbox"});
  fireEvent.click(screen.getByRole("button",{name:"Resend code"}));
  await screen.findByText("Check your inbox for the latest code.");
  expect(send).toHaveBeenCalledTimes(2);
  fireEvent.click(screen.getByRole("button",{name:"Change email"}));
  expect(await screen.findByLabelText("Email")).toHaveValue("");
  expect(screen.queryByRole("checkbox")).toBeNull();
});

it("shows the empty official catalog to a hosted user at #/apps/new", async () => {
  const apiModule = await import("./dropApi");
  history.replaceState(null, "", "/#/apps/new");
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, hosted: true });
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(apiModule, "op").mockResolvedValue({ releases: [] });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Catalog" })).toBeVisible();
  expect(await screen.findByText("No official apps are published yet.")).toBeVisible();
  expect(screen.queryByText(/awaiting activation/i)).toBeNull();
});

it("shows the email login form directly at root on hosted origins", async () => {
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeVisible();
  expect(screen.queryByText("Deploy your PocketContext app")).toBeNull();
});

it("uses the current Drop session to authorize an app callback", async () => {
  const challenge = "a".repeat(43);
  const nonce = "b".repeat(43);
  const state = "c".repeat(43);
  const redirect = "https://guest.example.test/";
  const query = new URLSearchParams({
    response_type: "code", response_mode: "fragment", scope: "openid",
    code_challenge_method: "S256", code_challenge: challenge,
    client_id: "app000000000001", redirect_uri: redirect, nonce, state,
  });
  history.replaceState(null, "", "/?" + query);
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const send = vi.spyOn(pb, "send").mockImplementation(async (_path, options) => {
    const body = options?.body as { op?: string } | undefined;
    if (body?.op === "app.get") {
      return { result: { app: { id: "app000000000001", name: "My Crew", hostname: "guest.example.test" } } };
    }
    return { result: { code: "synthetic-code" } };
  });
  const navigate = vi.spyOn(browserNavigation, "replace").mockImplementation(() => {});
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Confirm app sign-in" })).toBeVisible();
  expect(await screen.findByText("My Crew")).toBeVisible();
  expect(screen.getByText("guest.example.test")).toBeVisible();
  expect(screen.getByText(user.email)).toBeVisible();
  expect(screen.getByText(/each app runs separately from Drop/i)).toBeVisible();
  const submit = screen.getByRole("button", { name: "Continue to app" });
  await act(async () => fireEvent.click(submit));
  expect(send).toHaveBeenCalledWith("/api/drop/op", {
    method: "POST",
    body: {
      op: "identity.authorize",
      input: { client_id: "app000000000001", redirect_uri: redirect, code_challenge: challenge, nonce },
    },
  });
  expect(navigate).toHaveBeenCalledWith(redirect + "#code=synthetic-code&state=" + state);
});

it("tells #/waitlist visitors to sign in directly when the waitlist is disabled", async () => {
  history.replaceState(null, "", "/#/waitlist");
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email", waitlistEnabled: false });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "No waitlist right now" })).toBeVisible();
  expect(screen.getByRole("link", { name: "Sign in with email" })).toHaveAttribute("href", "#/login");
});

it("lets an admin toggle the waitlist on the Users page", async () => {
  const apiModule = await import("./dropApi");
  let waitlistOn = true;
  history.replaceState(null, "", "/#/admin/users");
  pb.authStore.save(token, { ...user, role: "admin" });
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const opSpy = vi.spyOn(apiModule, "op").mockImplementation(async (name, input) => {
    if (name === "user.directory") {
      return {
        users: [],
        total: 0,
        summary: { total: 1, active: 1, waiting: 0, invited: 0, suspended: 0, revoked: 0, expired: 0 },
        activation_paused: false,
        waitlist_enabled: waitlistOn,
      };
    }
    if (name === "waitlist.configure") {
      waitlistOn = Boolean((input as { enabled: boolean }).enabled);
      return { enabled: waitlistOn };
    }
    throw new Error("unexpected op " + name);
  });

  render(<App />);
  expect(await screen.findByText("Enabled · invite-only")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Disable waitlist" }));
  await waitFor(() => expect(opSpy).toHaveBeenCalledWith("waitlist.configure", { enabled: false }));
  expect(await screen.findByText("Disabled · open sign-in")).toBeVisible();
  expect(screen.getByRole("button", { name: "Enable waitlist" })).toBeVisible();

  fireEvent.click(screen.getByRole("button", { name: "Enable waitlist" }));
  await waitFor(() => expect(opSpy).toHaveBeenCalledWith("waitlist.configure", { enabled: true }));
  expect(await screen.findByText("Enabled · invite-only")).toBeVisible();
});

it("shows a top-up banner on the Apps page when an unfunded account reaches its app limit", async () => {
  history.replaceState(null, "", "/#/apps");
  pb.authStore.save(token, user);
  vi.spyOn(dropApi, "me").mockResolvedValue({
    ...member,
    credits: {
      balance: 0,
      available: 50_000_000,
      overdraft_limit: 50,
      euro_micros_per_credit: 10_000,
      daily_cost: 0,
      awake_rate: 0,
      active_rate: 0,
      apps_count: 2,
      app_limit: 2,
      unfunded_app_limit: 2,
      funded_app_limit: 10,
    },
  });
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(dropApi, "listApps").mockResolvedValue({
    apps: [
      { id: "a1", name: "App One", slug: "app-one", owner: "u1", owner_email: "a@example.test", kind: "ordinary", nib_app_id: "d-a1", volume_id: "d-a1-vol", hostname: "", desired_state: "on-request", idle_timeout_ms: 60000, vcpu: 1, memory_mib: 256, disk_mib: 1024, http_port: 8080, hook_port: 0, executable_name: "app", args: [], env: {}, health_kind: "tcp", health_path: "", deployment_seq: 1, deployment_id: "d-a1-dep-1", current_release: "r1", disk_locked: false, archived: false, archived_at: "", created: "2026-12-07 08:00:00.000Z", updated: "2026-12-07 08:00:00.000Z", sign_in_email_enabled: true },
      { id: "a2", name: "App Two", slug: "app-two", owner: "u1", owner_email: "a@example.test", kind: "ordinary", nib_app_id: "d-a2", volume_id: "d-a2-vol", hostname: "", desired_state: "on-request", idle_timeout_ms: 60000, vcpu: 1, memory_mib: 256, disk_mib: 1024, http_port: 8080, hook_port: 0, executable_name: "app", args: [], env: {}, health_kind: "tcp", health_path: "", deployment_seq: 1, deployment_id: "d-a2-dep-1", current_release: "r2", disk_locked: false, archived: false, archived_at: "", created: "2026-12-07 08:01:00.000Z", updated: "2026-12-07 08:01:00.000Z", sign_in_email_enabled: true },
    ],
    quota: { used: 2048, limit: 10240, unlimited: false },
    has_more: false,
  });

  render(<App />);
  expect(await screen.findByText(/App limit reached \(2 of 2 without credits\)/i)).toBeVisible();
  expect(screen.getByText(/Add credits \(from €5\.00\) to create up to 10 apps/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Create app" })).toBeDisabled();
});

it("lets an admin edit a customer's personal app limits from the Users directory", async () => {
  const apiModule = await import("./dropApi");
  let unfundedLimit = 2;
  let fundedLimit = 10;
  history.replaceState(null, "", "/#/admin/users");
  pb.authStore.save(token, { ...user, role: "admin" });
  vi.spyOn(dropApi, "me").mockResolvedValue({ ...member, role: "admin", admin: true, owner: true });
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const opSpy = vi.spyOn(apiModule, "op").mockImplementation(async (name, input) => {
    if (name === "user.directory") {
      return {
        users: [{
          owner: false,
          account: "u-cust",
          entry: "",
          invite: "",
          email: "cust@example.test",
          role: "user",
          status: "active",
          apps: 2,
          microcredits: 0,
          unfunded_app_limit: unfundedLimit,
          funded_app_limit: fundedLimit,
          joined: "2026-12-07 08:00:00.000Z",
        }],
        total: 1,
        summary: { total: 1, active: 1, waiting: 0, invited: 0, suspended: 0, revoked: 0, expired: 0 },
        activation_paused: false,
        waitlist_enabled: true,
      };
    }
    if (name === "user.set") {
      const req = input as { unfunded_app_limit: number; funded_app_limit: number };
      unfundedLimit = req.unfunded_app_limit;
      fundedLimit = req.funded_app_limit;
      return { user: { id: "u-cust", unfunded_app_limit: unfundedLimit, funded_app_limit: fundedLimit } };
    }
    throw new Error("unexpected op " + name);
  });

  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "cust@example.test" }));
  const uField = await screen.findByLabelText("Max apps without credits");
  const fField = screen.getByLabelText("Max apps with credits");
  expect(uField).toHaveValue(2);
  expect(fField).toHaveValue(10);

  fireEvent.change(uField, { target: { value: "4" } });
  fireEvent.change(fField, { target: { value: "25" } });
  fireEvent.click(screen.getByRole("button", { name: "Save limits" }));
  await waitFor(() =>
    expect(opSpy).toHaveBeenCalledWith("user.set", {
      user: "u-cust",
      unfunded_app_limit: 4,
      funded_app_limit: 25,
    }),
  );
  expect(await screen.findByText(/Saved app limits: up to 4 without credits, up to 25 with credits/i)).toBeVisible();
});

it("keeps a catalog product deep link through email + 6-digit code sign-in", async () => {
  history.replaceState(null, "", "/#/catalog/sites");
  const mode = vi.spyOn(api, "loginMode").mockResolvedValue({
    mode: "email",
    targetProduct: {
      product: "sites",
      displayName: "PocketContext Sites",
      shortName: "Sites",
      icon: "brand:sites",
    },
  });
  vi.spyOn(globalThis, "fetch").mockResolvedValue(Response.json({ admitted: true, needs_consent: false }));
  const request = vi.spyOn(api, "requestEmailLogin").mockResolvedValue("otp000000000002");
  const redeem = vi.spyOn(api, "loginEmailCode").mockImplementation(async () => pb.authStore.save(token, user));
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const apiModule = await import("./dropApi");
  vi.spyOn(apiModule, "op").mockResolvedValue({
    releases: [
      { product: "sites", version: "0.1.3", sha256: "sha-sites", published: 5, minimum_multiplier: 1 },
    ],
  });

  render(<App />);
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeVisible();
  expect(mode).toHaveBeenCalledWith("sites");
  expect(screen.getByText("Continue to PocketContext Sites")).toBeVisible();

  fireEvent.change(screen.getByLabelText("Email"), { target: { value: "owner@example.test" } });
  fireEvent.click(screen.getByRole("button", { name: "Email me a sign-in code" }));
  expect(await screen.findByRole("heading", { name: "Check your inbox" })).toBeVisible();
  expect(request).toHaveBeenCalledWith("owner@example.test");
  expect(screen.getByText("Continue to PocketContext Sites")).toBeVisible();

  fireEvent.change(screen.getByLabelText("Code from the email"), { target: { value: "654321" } });
  expect(await screen.findByRole("heading", { name: "Create a Sites app" })).toBeVisible();
  expect(await screen.findByLabelText("App name")).toHaveValue("My Sites");
  expect(redeem).toHaveBeenCalledWith("otp000000000002", "654321");
  expect(location.hash).toBe("#/catalog/sites");
});

it("returns to a deep-linked catalog product after confirming an emailed sign-in link", async () => {
  rememberLoginReturn("#/catalog/sites");
  history.replaceState(null, "", "/#/login?otpId=otp000000000003&otp=12345678901234567890123456789012");
  vi.spyOn(api, "loginMode").mockResolvedValue({
    mode: "email",
    targetProduct: {
      product: "sites",
      displayName: "PocketContext Sites",
      shortName: "Sites",
      icon: "brand:sites",
    },
  });
  vi.spyOn(api, "loginEmail").mockImplementation(async () => pb.authStore.save(token, user));
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const apiModule = await import("./dropApi");
  vi.spyOn(apiModule, "op").mockResolvedValue({
    releases: [
      { product: "sites", version: "0.1.3", sha256: "sha-sites", published: 5, minimum_multiplier: 1 },
    ],
  });

  render(<App />);
  expect(await screen.findByText("Continue to PocketContext Sites")).toBeVisible();
  fireEvent.click(await screen.findByRole("button", { name: "Continue to Drop" }));
  expect(await screen.findByRole("heading", { name: "Create a Sites app" })).toBeVisible();
  expect(await screen.findByLabelText("App name")).toHaveValue("My Sites");
  expect(location.hash).toBe("#/catalog/sites");
});

it("does not echo unknown catalog slugs on the unauthenticated sign-in screen", async () => {
  history.replaceState(null, "", "/#/catalog/untrusted-slug");
  vi.spyOn(api, "loginMode").mockResolvedValue({ mode: "email" });
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Log in to Drop" })).toBeVisible();
  expect(screen.queryByText(/untrusted-slug/i)).toBeNull();
  expect(screen.queryByText(/Continue to/i)).toBeNull();
});

it("navigates between #/catalog/sites and #/catalog when signed in", async () => {
  history.replaceState(null, "", "/#/catalog/sites");
  pb.authStore.save(token, user);
  vi.spyOn(api, "refreshSession").mockResolvedValue();
  const apiModule = await import("./dropApi");
  vi.spyOn(apiModule, "op").mockResolvedValue({
    releases: [
      { product: "sites", version: "0.1.3", sha256: "sha-sites", published: 5, minimum_multiplier: 1 },
    ],
  });

  render(<App />);
  expect(await screen.findByRole("heading", { name: "Create a Sites app" })).toBeVisible();
  fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(location.hash).toBe("#/catalog"));
  expect(await screen.findByRole("heading", { name: "Catalog" })).toBeVisible();
});

it("shows Enterprise Demo sign-in copy and skips waitlist check_access", async () => {
  vi.spyOn(api, "loginMode").mockResolvedValue({
    mode: "email",
    edition: "enterprise_demo",
    enterpriseOrg: "Zalando",
    enterpriseDomains: ["zalando.de", "zalando.com"],
    enterpriseDemo: { enabled: true, domains: ["zalando.de", "zalando.com"], orgName: "Zalando" },
  });
  const fetchSpy = vi.spyOn(globalThis, "fetch");
  const request = vi.spyOn(api, "requestEmailLogin").mockResolvedValue("otp000000000099");

  render(<App />);
  expect(await screen.findByRole("heading", { name: "Sign in to Drop Enterprise Demo" })).toBeVisible();
  expect(screen.getByText("Enterprise Demo")).toBeVisible();
  expect(screen.getByText(/@zalando\.de, @zalando\.com/)).toBeVisible();
  expect(screen.queryByText(/sandbox/i)).toBeNull();

  const field = screen.getByLabelText("Work email");
  fireEvent.change(field, { target: { value: "alice@zalando.de" } });
  fireEvent.click(screen.getByRole("button", { name: "Email me a sign-in code" }));
  expect(await screen.findByRole("heading", { name: "Check your inbox" })).toBeVisible();
  expect(request).toHaveBeenCalledWith("alice@zalando.de");
  expect(fetchSpy).not.toHaveBeenCalled();
});

it("renders the Enterprise Demo role switcher, banner, and switches roles smoothly", async () => {
  const demoInfo = {
    enabled: true,
    can_switch_role: true,
    demo_admin: false,
    domains: ["zalando.de"],
    org_name: "Zalando",
  };
  const devMe: Me = {
    id: user.id,
    email: "alice@zalando.de",
    role: "builder",
    admin: false,
    owner: false,
    billing_mode: "metered",
    enterprise_demo: demoInfo,
    credits: {
      balance: 0,
      available: 0,
      overdraft_limit: 0,
      euro_micros_per_credit: 10000,
      daily_cost: 0,
      awake_rate: 0,
      active_rate: 0,
      usage_today: 0,
      usage_30d: 0,
      usage_total: 0,
    },
  };
  const adminMe: Me = {
    id: user.id,
    email: "alice@zalando.de",
    role: "admin",
    admin: true,
    owner: false,
    billing_mode: "metered",
    enterprise_demo: { ...demoInfo, demo_admin: true },
  };
  vi.spyOn(dropApi, "me").mockResolvedValue(devMe);
  vi.spyOn(dropApi, "listApps").mockResolvedValue(noApps);
  vi.spyOn(dropApi, "appDirectory").mockResolvedValue({
    apps: [],
    total: 0,
    summary: {
      total: 0,
      catalog: 0,
      custom: 0,
      suspended: 0,
      degraded: 0,
      with_incidents: 0,
      archived: 0,
      products: [],
      nodes: [],
    },
  });
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  const refresh = vi.spyOn(api, "refreshSession").mockResolvedValue();
  const switchSpy = vi.spyOn(dropApi, "demoSetRole").mockResolvedValue({
    role: "admin",
    previous_role: "builder",
    me: adminMe,
  });

  pb.authStore.save(token, { ...user, email: "alice@zalando.de" });
  render(<App />);
  expect(await screen.findByText("Enterprise Demo")).toBeVisible();
  expect(screen.getByRole("button", { name: "Copy demo link" })).toBeVisible();
  expect(screen.queryByText(/sandbox/i)).toBeNull();
  expect(screen.getByRole("link", { name: "Usage" })).toBeVisible();
  expect(screen.queryByRole("link", { name: "Credits" })).toBeNull();

  const switcher = screen.getByRole("group", { name: "Switch demo role" });
  expect(switcher).toBeVisible();
  const adminBtn = screen.getByRole("button", { name: "Admin" });
  fireEvent.click(adminBtn);

  await waitFor(() => expect(switchSpy).toHaveBeenCalledWith("admin"));
  expect(await screen.findByText(/Admin view/i)).toBeVisible();
  expect(location.hash).toBe("#/admin/apps");
  expect(refresh).toHaveBeenCalledWith(true);
});

it("shows Admin & operations (12) on #/guide for admins and hides it for non-admins", async () => {
  history.replaceState(null, "", "/#/guide");
  vi.spyOn(api, "watchApps").mockResolvedValue(() => {});
  vi.spyOn(api, "refreshSession").mockResolvedValue();

  // Admin sees Admin & operations (12) on bare #/guide.
  vi.spyOn(dropApi, "me").mockResolvedValue({
    id: user.id,
    email: user.email,
    role: "admin",
    admin: true,
    owner: true,
  });
  pb.authStore.save(token, user);
  const { unmount } = render(<App />);
  expect(await screen.findByText("Admin & operations (12)")).toBeVisible();
  expect(screen.getByText("Control plane observability")).toBeVisible();
  unmount();

  // Non-admin visiting bare #/guide does not see Admin & operations.
  vi.spyOn(dropApi, "me").mockResolvedValue(member);
  render(<App />);
  expect(await screen.findByRole("heading", { name: "How Drop works" })).toBeVisible();
  expect(screen.queryByText(/Admin & operations/i)).toBeNull();
});
