import assert from "node:assert/strict";

export async function checkWaitlist(browser, origin, viewport) {
  const redacted = "anonymous@example.test";
  const email = "alex@example.test";
  const waitingUser = {
    owner: false,
    account: "",
    entry: "verified123",
    invite: "",
    email,
    role: "user",
    status: "waiting",
    apps: 0,
    microcredits: 0,
    joined: "2026-11-26 10:00:00.000Z",
  };
  const publicContext = await browser.newContext({ viewport });
  try {
    const page = await publicContext.newPage();
    const publicWrites = [];
    await page.route("**/api/**", async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      if (path === "/api/bundle/auth-mode")
        return route.fulfill({ json: { mode: "email" } });
      assert.ok(
        !request.headers().authorization,
        "public waitlist request uses no account credential",
      );
      const input = request.postDataJSON();
      publicWrites.push(path);
      if (path.endsWith("/request") && input.check_access) {
        assert.deepEqual(input, { email, check_access: true, login_flow: true });
        return route.fulfill({json:{admitted:false,needs_consent:false}});
      }
      if (path.endsWith("/request")) {
        assert.deepEqual(input, {
          email,
          terms_version: "2026-11-26-waitlist",
        });
        return route.fulfill({ status: 202, json: { ok: true } });
      }
      if (path.endsWith("/verify")) {
        assert.equal(input.email, email);
        return route.fulfill({
          status: input.code === "123456" ? 200 : 400,
          json: { ok: input.code === "123456" },
        });
      }
      if (path.endsWith("/leave")) {
        assert.equal(input.token, "synthetic-leave-token");
        return route.fulfill({ json: { ok: true } });
      }
      throw new Error("Unexpected public endpoint " + path);
    });
    await page.goto(origin);
    await page.getByRole("heading", { name: "Log in to Drop" }).waitFor();
    await page.goto(origin + "/#/waitlist");
    await page.getByRole("heading", { name: "Join the waitlist" }).waitFor();
    const signIn = page.getByRole("link", { name: "Sign in to Drop" });
    await signIn.waitFor();
    const terms = page.getByRole("link", { name: "Waitlist Terms" });
    const privacy = page.getByRole("link", { name: "Waitlist Privacy Notice" });
    assert.equal(
      await terms.getAttribute("href"),
      "#/legal/2026-11-26-waitlist/terms",
    );
    assert.equal(
      await privacy.getAttribute("href"),
      "#/legal/2026-11-26-waitlist/privacy",
    );
    await page.getByLabel("Email", { exact: true }).fill(email);
    assert.equal(await page.getByRole("checkbox").isChecked(), false);
    assert.equal(
      await page
        .getByRole("button", { name: "Send verification code" })
        .isDisabled(),
      true,
    );
    await page.getByRole("checkbox").check();
    await page.getByRole("button", { name: "Send verification code" }).click();
    await signIn.click();
    await page.getByRole("heading", { name: "Log in to Drop" }).waitFor();
    await page.getByRole("button", { name: "Email me a sign-in code" }).waitFor();
    assert.equal(await page.getByRole("checkbox").count(), 0);
    const loginSubmit = page.getByRole("button", {name:"Email me a sign-in code"});
    assert(await loginSubmit.isDisabled());
    await page.getByLabel("Email", {exact:true}).fill(email);
    await loginSubmit.click();
    await page.getByText("This email doesn’t have access yet.").waitFor();
    const join = page.getByRole("button", {name:"Join the waitlist",exact:true});
    assert(await join.isDisabled());
    await page.getByRole("checkbox", {name:/Waitlist Terms/}).check();
    await join.click();
    await page.getByRole("heading", {name:"Check your inbox"}).waitFor();
    await page.getByRole("button", {name:"Change email"}).click();
    assert.equal(await page.getByRole("checkbox").count(),0);
    await page.goBack();
    await page.getByLabel("Email", { exact: true }).fill(email);
    await page.getByRole("checkbox").check();
    await page.getByRole("button", { name: "Send verification code" }).click();
    await page.getByLabel("Verification code").fill("101010");
    await page.getByRole("button", { name: "Verify and join the waitlist" }).click();
    await page.getByRole("alert").filter({ hasText: "expired" }).waitFor();
    await page.getByRole("button", { name: "Resend code" }).click();
    await page.getByRole("status").filter({ hasText: "latest code" }).waitFor();
    await page.getByLabel("Verification code").fill("123456");
    await page.getByRole("button", { name: "Verify and join the waitlist" }).click();
    await page
      .getByRole("heading", { name: "You’re on the waitlist" })
      .waitFor();
    await page.goto(origin + "/#/waitlist/leave?token=synthetic-leave-token");
    await page.getByRole("button", { name: "Confirm and leave" }).waitFor();
    assert.ok(!new URL(page.url()).hash.includes("token"));
    assert.ok(!publicWrites.includes("/api/drop/waitlist/leave"));
    await page.getByRole("button", { name: "Confirm and leave" }).click();
    await page
      .getByRole("heading", { name: "You left the waitlist" })
      .waitFor();
  } finally {
    await publicContext.close();
  }

  const record = {
    id: "admin0000000001",
    collectionName: "users",
    email: "owner@example.test",
  };
  const token =
    "fixture." +
    Buffer.from(JSON.stringify({ exp: 4102444800 })).toString("base64url") +
    ".fixture";
  const context = await browser.newContext({
    viewport,
    storageState: {
      cookies: [],
      origins: [
        {
          origin,
          localStorage: [
            {
              name: "drop.reader.auth",
              value: JSON.stringify({ record, token }),
            },
          ],
        },
      ],
    },
  });
  try {
    const page = await context.newPage();
    const writes = [];
    const users = [
      { ...waitingUser },
      {
        ...waitingUser,
        entry: "joined123",
        account: "joined000000001",
        email: "joined@example.test",
        status: "active",
      },
    ];
    let rejectResend = true;
    await page.route("**/api/**", async (route) => {
      const request = route.request();
      const path = new URL(request.url()).pathname;
      if (path === "/api/bundle/auth-mode")
        return route.fulfill({ json: { mode: "email" } });
      if (path.endsWith("/auth-refresh"))
        return route.fulfill({ json: { record, token } });
      assert.equal(path, "/api/drop/op");
      const { op, input } = request.postDataJSON();
      const reply = (result) => route.fulfill({ json: { result } });
      if (op === "me")
        return reply({ ...record, hosted: true, admin: true, role: "admin" });
      if (op === "user.directory") {
        const filtered = users.filter((u) =>
          (!input.search || u.email.includes(input.search)) &&
          (!input.status || u.status === input.status),
        );
        return reply({ users: filtered, total: filtered.length });
      }
      writes.push(op);
      if (op === "user.set") {
        assert.equal(input.user, users[1].account);
        users[1].status = input.suspended ? "suspended" : "active";
        return reply({ user: { id: users[1].account } });
      }
      assert.equal(input.id, waitingUser.entry);
      if (op === "waitlist.invite") {
        assert.equal(input.role, "developer");
        users[0].role = "developer";
        users[0].status = "invited";
      } else if (op === "waitlist.resend") {
        if (rejectResend) {
          rejectResend = false;
          return route.fulfill({
            status: 429,
            json: { code: "rate_limited", message: "Try again in a minute." },
          });
        }
      } else if (op === "waitlist.revoke") {
        users[0].status = "revoked";
      } else throw new Error("Unexpected admin operation " + op);
      return reply({ ok: true });
    });
    await page.goto(origin);
    await page
      .getByRole("heading", { name: "Users", exact: true })
      .waitFor();
    assert.equal(
      await page.getByRole("link", { name: /^(Apps|Waitlist|Deploy|Connect)$/ }).count(),
      0,
    );
    const firstRow = page.getByRole("row").filter({ hasText: email });
    const activeRow = page
      .getByRole("row")
      .filter({ hasText: "joined@example.test" });
    await firstRow.getByText("waiting", { exact: true }).waitFor();
    await firstRow.getByRole("button", { name: email }).click();
    await page.getByLabel("Role on approval").selectOption("developer");
    await page
      .getByRole("button", { name: "Approve and send invitation" })
      .click();
    await firstRow.getByText("invited", { exact: true }).waitFor();
    await firstRow.getByRole("button", { name: email }).click();
    await page.getByRole("button", { name: "Resend welcome email" }).click();
    await page.getByRole("alert").filter({ hasText: "Try again" }).waitFor();
    await page.getByRole("button", { name: "Resend welcome email" }).click();
    await firstRow.getByText("invited", { exact: true }).waitFor();
    await firstRow.getByRole("button", { name: email }).click();
    page.once("dialog", (dialog) => dialog.accept());
    await page.getByRole("button", { name: "Revoke invitation" }).click();
    await firstRow.getByText("revoked", { exact: true }).waitFor();
    await activeRow.getByRole("button", { name: "joined@example.test", exact: true }).click();
    page.once("dialog", (dialog) => dialog.dismiss());
    await page.getByRole("button", { name: "Suspend access" }).click();
    assert.ok(!writes.includes("user.set"));
    page.once("dialog", (dialog) => dialog.accept());
    await page.getByRole("button", { name: "Suspend access" }).click();
    await activeRow.getByText("suspended", { exact: true }).waitFor();
    await activeRow.getByRole("button", { name: "joined@example.test", exact: true }).click();
    page.once("dialog", (dialog) => dialog.accept());
    await page.getByRole("button", { name: "Restore access" }).click();
    await activeRow.getByText("active", { exact: true }).waitFor();
    await page.getByLabel("Search users").fill(redacted);
    await page.getByText("No matching users").waitFor();
    await page.getByRole("button", { name: "Clear filters" }).click();
    await activeRow.getByText("active", { exact: true }).waitFor();
    assert.ok(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    );
    await page.goto(origin + "/#/apps/new");
    await page.getByRole("heading", { name: "Not found" }).waitFor();
    assert.equal(
      await page.getByRole("button", { name: "Deploy app" }).count(),
      0,
    );
  } finally {
    await context.close();
  }
}
