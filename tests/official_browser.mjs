// Invoked by TestOfficialBrowser with a disposable database and signed test sessions.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { json } from "node:stream/consumers";
const { chromium } = createRequire(
  new URL("../ui/package.json", import.meta.url),
)("playwright");
const origin = process.argv[2];
const fixture = await json(process.stdin);
const browser = await chromium.launch();
async function session(role, mobile = false) {
  const auth = {
    token: fixture[role],
    record: { id: fixture[role + "Id"], collectionName: "users" },
  };
  const context = await browser.newContext({
    viewport: mobile
      ? { width: 390, height: 844 }
      : { width: 1440, height: 960 },
    isMobile: mobile,
    hasTouch: mobile,
    storageState: {
      cookies: [],
      origins: [
        {
          origin,
          localStorage: [
            { name: "drop.reader.auth", value: JSON.stringify(auth) },
          ],
        },
      ],
    },
  });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  return page;
}
async function drag(page, mobile, start, end, y) {
  if (mobile) {
    const cdp = await page.context().newCDPSession(page);
    for (const [type, x] of [
      ["touchStart", start],
      ["touchMove", end],
      ["touchEnd", end],
    ]) {
      await cdp.send("Input.dispatchTouchEvent", {
        type,
        touchPoints: type === "touchEnd" ? [] : [{ x, y }],
      });
    }
    await cdp.detach();
  } else {
    await page.mouse.move(start, y);
    await page.mouse.down();
    await page.mouse.move(end, y, { steps: 8 });
    await page.mouse.up();
  }
}
try {
  const admin = await session("admin");
  await admin.goto(origin + "/#/admin/releases");
  await admin.getByRole("heading", { name: "Releases" }).waitFor();
  for (const product of ["crew", "atlas"]) {
    await admin.getByRole("button", { name: "Stage release", exact: true }).click();
    const stageDialog = admin.getByRole("dialog");
    await stageDialog.getByLabel("App", { exact: true }).fill(product);
    await stageDialog
      .getByLabel("Reviewed GitHub commit")
      .fill("https://github.com/example/" + product + "/commit/" + "a".repeat(40));
    await stageDialog.getByLabel("Version", { exact: true }).fill("1.0.0");
    await stageDialog
      .getByLabel("Linux executable")
      .setInputFiles(fixture.files[product]);
    await stageDialog.getByRole("button", { name: "Upload reviewed build" }).click();
    await stageDialog.waitFor({ state: "hidden" });
    await admin.getByRole("heading", { name: new RegExp("^" + product + "$", "i") }).waitFor();
    await admin.getByRole("button", { name: "Publish release" }).first().click();
    const publishDialog = admin.getByRole("dialog");
    await publishDialog.getByRole("button", { name: "Publish release" }).click();
    await publishDialog.waitFor({ state: "hidden" });
    await admin.getByText("Current release (new installs & upgrades)").waitFor();
    await admin.getByRole("button", { name: /^← All apps/ }).click();
    await admin.getByRole("heading", { name: "Releases" }).waitFor();
  }
  await admin.setViewportSize({ width: 390, height: 844 });
  const releasesFit = await admin.evaluate(
    () => document.documentElement.scrollWidth <= innerWidth,
  );
  assert.equal(releasesFit, true, "Releases page must fit mobile viewport without overflow");
  await admin.setViewportSize({ width: 1440, height: 960 });
  await admin.getByRole("link", { name: "Users", exact: true }).click();
  await admin
    .getByRole("combobox", { name: /^Status/ })
    .selectOption("waiting");
  await admin.getByRole("button", { name: "Next" }).click();
  await admin.getByLabel("Search users").fill("waiting-4999");
  const account = admin.getByRole("button", {
    name: "waiting-4999@example.test",
  });
  await account.click();
  await admin
    .getByRole("button", { name: "Approve and send invitation" })
    .click();
  await account.waitFor({ state: "hidden" });
  await admin
    .getByRole("combobox", { name: /^Status/ })
    .selectOption("invited");
  await account.waitFor();
  await admin.getByRole("button", { name: "Clear filters" }).click();
  await admin.getByRole("combobox", { name: /^Role/ }).selectOption("user");
  await admin.getByLabel("Has apps").selectOption("yes");
  await admin.getByLabel("Has credits").selectOption("no");
  await admin.getByRole("button", { name: "browser@example.test", exact: true }).waitFor();
  await admin.setViewportSize({ width: 390, height: 844 });
  const fits = await admin.evaluate(
    () => document.documentElement.scrollWidth <= innerWidth,
  );
  assert.equal(fits, true, "Users table must scroll inside its own container");
  for (const [mobile, product] of [
    [false, "Crew"],
    [true, "Atlas"],
  ]) {
    const page = await session("customer", mobile);
    await page.goto(origin + "/#/apps/" + fixture.legacy);
    await page
      .getByRole("heading", { name: "Retained workspace", exact: true })
      .waitFor();
    if (mobile) {
      await page.getByRole("button", { name: "Open navigation" }).click();
      await page.getByRole("link", { name: "Backups", exact: true }).click();
    } else {
      await page.getByRole("link", { name: "Backups", exact: true }).click();
    }
    await page.getByRole("heading", { name: "Saved backups", exact: true }).waitFor();
    if (!mobile) {
      assert.equal(
        await page.getByRole("link", { name: "Backups", exact: true }).getAttribute("aria-current"),
        "page",
      );
    }
    assert.equal(await page.locator("dialog[open]").count(), 0);
    if (mobile) {
      const topbarFits = await page.evaluate(() => {
        const bar = document.querySelector(".drop-mobile-topbar");
        return Boolean(bar && bar.scrollWidth <= bar.clientWidth && bar.getBoundingClientRect().right <= innerWidth + 0.5);
      });
      assert.equal(topbarFits, true, "Mobile top bar must fit without overflow");
      await page.getByRole("button", { name: "Open navigation" }).click();
      const drawer = page.getByRole("dialog", { name: "Navigation menu" });
      await drawer.waitFor();
      assert.equal(
        await drawer.getByRole("link", { name: "Backups", exact: true }).getAttribute("aria-current"),
        "page",
      );
      await drawer.getByRole("link", { name: "Connect", exact: true }).waitFor();
      await drawer.getByRole("button", { name: "Close navigation" }).click();
      await drawer.waitFor({ state: "hidden" });
      assert.equal(await page.locator("dialog[open]").count(), 0);
      const longBackups = await session("customer", true);
      await longBackups.route("**/api/drop/op", async (route) => {
        if (route.request().postDataJSON()?.op !== "backup.list")
          return route.fallback();
        return route.fulfill({
          json: {
            result: {
              eligible_apps: [
                {
                  id: "longapp00000001",
                  name: "Backup verification 20261128 with an extra long workspace name",
                  slug: "crew-chvdlkwlxl8xs0u",
                },
              ],
              backups: [
                {
                  id: "longbak00000001",
                  app: "longapp00000001",
                  name: "SuperLongUnbrokenApplicationNameWithoutSpaces2026112899999999",
                  state: "ready",
                  created: 1796195086,
                  bytes: 53382,
                  microcredits_per_gib_month: 2875000,
                },
              ],
              policies: [],
              jobs: [],
              pricing: {
                microcredits_per_gib_month: 2875000,
                available_microcredits: 10000000,
              },
            },
          },
        });
      });
      await longBackups.goto(origin + "/#/backups");
      await longBackups.locator(".backups-page select").waitFor();
      const layout = await longBackups.evaluate(() => {
        const panel = document.querySelector(".backup-panel");
        const select = document.querySelector(".backups-page select");
        const record = document.querySelector(".backup-record");
        const app = document.querySelector(".app");
        const selStyle = getComputedStyle(select);
        return {
          fits: document.documentElement.scrollWidth <= innerWidth,
          htmlOverflowX: getComputedStyle(document.documentElement).overflowX,
          bodyOverflowX: getComputedStyle(document.body).overflowX,
          appOverflowX: getComputedStyle(app).overflowX,
          panelOverflowX: getComputedStyle(panel).overflowX,
          selectOverflowX: selStyle.overflowX,
          selectTextOverflow: selStyle.textOverflow,
          selectInsideViewport:
            select.getBoundingClientRect().right <= innerWidth + 0.5,
          panelInsideViewport:
            panel.getBoundingClientRect().right <= innerWidth + 0.5,
          recordInsideViewport:
            record.getBoundingClientRect().right <= innerWidth + 0.5,
        };
      });
      assert.equal(layout.fits, true, JSON.stringify(layout));
      assert.equal(layout.htmlOverflowX, "clip", JSON.stringify(layout));
      assert.equal(layout.bodyOverflowX, "clip", JSON.stringify(layout));
      assert.equal(layout.appOverflowX, "clip", JSON.stringify(layout));
      assert.equal(layout.panelOverflowX, "clip", JSON.stringify(layout));
      assert.ok(
        ["hidden", "clip"].includes(layout.selectOverflowX),
        JSON.stringify(layout),
      );
      assert.equal(layout.selectTextOverflow, "ellipsis", JSON.stringify(layout));
      assert.equal(layout.selectInsideViewport, true, JSON.stringify(layout));
      assert.equal(layout.panelInsideViewport, true, JSON.stringify(layout));
      assert.equal(layout.recordInsideViewport, true, JSON.stringify(layout));
      await longBackups.context().close();
    }
    await page.goto(origin + "/#/catalog");
    const choose = page.getByRole("button", { name: "Choose " + product });
    await choose.waitFor();
    assert.equal(await page.getByText(/^Version /).count(), 0);
    await choose.click();
    assert.equal(await page.getByLabel("Release", { exact: true }).count(), 0);
    assert.equal(await page.getByLabel("Resources", { exact: true }).count(), 0);
    await page.getByLabel("App name").fill("Hosted " + product);
    const creation = page.waitForResponse(
      (r) =>
        r.url().endsWith("/api/drop/op") &&
        r.request().postDataJSON()?.op === "catalog.install",
    );
    await page.getByRole("button", { name: "Create app" }).click();
    const result = await (await creation).json();
    assert.equal(
      result.result?.app?.memory_mib,
      256 * 2,
      JSON.stringify(result),
    );
    const remove = page.getByRole("button", { name: "Delete app permanently" });
    await remove.waitFor();
    assert.equal(await page.getByRole("heading", { name: "App settings" }).count(), 0);
    assert.equal(await page.getByText(/^Installed ·/).count(), 0);
    await page.getByText("Deletion is available after deployment finishes.").waitFor();
    assert.equal(await remove.isDisabled(), true);
    // Open app must not be clickable while deploying, and live progress must be visible.
    const openLocked = page.getByRole("button", { name: /^Open app/ });
    assert.equal(await openLocked.isDisabled(), true);
    assert.equal(await page.getByRole("link", { name: /^Open app/ }).count(), 0);
    await page.getByRole("progressbar", { name: "Deployment progress" }).waitFor();
    if (mobile) {
      const deployFits = await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      );
      assert.equal(deployFits, true, "Deploying workspace card must fit mobile viewport without overflow");
    }
    const app = result.result.app;
    const reported = await page.request.post(origin + "/api/drop/agent/report", {
      headers: { Authorization: fixture.nodeToken },
      data: { ...fixture.nodeReport, apps: [{
        appId: app.nib_app_id, deploymentId: app.deployment_id, phase: "running",
        message: "", restartCount: 0, lastExitCode: null, convergedAt: "",
      }] },
    });
    assert.equal(reported.status(), 200, await reported.text());
    await page.getByRole("link", { name: /^Open app/ }).waitFor();
    await remove.click();
    const slider = page.getByRole("slider");
    await page.locator("[role=slider][aria-disabled=false]").waitFor();
    await slider.scrollIntoViewIfNeeded();
    const box = await slider.boundingBox(),
      handle = await slider.locator("span").boundingBox();
    const x = handle.x + handle.width / 2,
      y = handle.y + handle.height / 2,
      end = box.x + box.width - handle.width / 2 + 2;
    await drag(page, mobile, x, (x + end) / 2, y);
    assert.equal(await slider.getAttribute("aria-valuenow"), "0");
    await drag(page, mobile, x, end, y);
    await page
      .getByRole("heading", { name: "Your apps" })
      .waitFor();
    const removed = await page.request.post(origin + "/api/drop/op", {
      headers: { Authorization: fixture.customer },
      data: { op: "app.create", input: { name: "Blocked", slug: "blocked" } },
    });
    assert.equal(removed.status(), 400);
    const denied = await page.request.post(origin + "/api/drop/op", {
      headers: { Authorization: fixture.customer },
      data: { op: "developer.build_upload", input: {} },
    });
    assert.equal(denied.status(), 403);
    await page.context().close();
  }
} finally {
  await browser.close();
}
