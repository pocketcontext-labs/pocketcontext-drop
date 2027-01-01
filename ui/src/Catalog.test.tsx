import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { CreateWorkspace, OfficialCatalog, OfficialReleases, OfficialWorkspace, WorkspaceDetail } from "./Catalog";
import UserDirectory from "./UserDirectory";
import DeleteSlider from "./DeleteSlider";
import * as api from "./dropApi";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  history.replaceState(null, "", "/");
});
it("offers the same resource units for Atlas and creates the named app", async () => {
  const ops = vi
    .spyOn(api, "op")
    .mockResolvedValueOnce({
      enabled: true,
      releases: [
        { product: "atlas", version: "1.2", sha256: "abc", published: 1, minimum_multiplier: 2 },
      ],
    })
    .mockResolvedValueOnce({ app: { id: "workspace000001" } });
  render(<OfficialCatalog />);
  fireEvent.click(await screen.findByRole("button", { name: "Choose Atlas" }));
  const size = screen.getByLabelText("Resources");
  expect(size).toHaveValue("2");
  expect(size.querySelectorAll("option")).toHaveLength(8);
  expect(screen.getByRole("option", { name: "1× · 256 MiB RAM · 2 GiB disk · 1× CPU share (1 vCPU)" })).toBeInTheDocument();
  expect(screen.getByRole("option", { name: "8× · 2048 MiB RAM · 16 GiB disk · 8× CPU share (2 vCPU)" })).toBeInTheDocument();
  fireEvent.change(size, { target: { value: "8" } });
  fireEvent.change(screen.getByLabelText("App name"), {
    target: { value: "Research" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "catalog.install",
      { product: "atlas", name: "Research", multiplier: 8, sha256: "abc" },
      expect.any(String),
    ),
  );
});
it("requires source provenance before showing a usable publish action", async () => {
  vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "catalog.apps") {
      return {
        apps: [
          {
            product: "crew",
            prefix: "crew",
            retired: true,
            staged_count: 1,
            staged_version: "1.2",
            total_releases: 1,
            active_installs: 0,
            behind_count: 0,
          },
        ],
        total: 1,
        summary: {
          total_apps: 1,
          active_apps: 0,
          staged_apps: 1,
          retired_apps: 1,
          total_releases: 1,
          staged_releases: 1,
          pending_submissions: 0,
        },
      };
    }
    if (name === "catalog.releases") {
      return {
        releases: [
          {
            product: "crew",
            prefix: "crew",
            version: "1.2",
            sha256: "abc",
            published: 0,
            archived: false,
            state: "staged",
            size_bytes: 100,
            minimum_multiplier: 1,
            installs: 0,
          },
        ],
        total: 1,
        counts: { in_use: 1, staged: 1, current: 0, previous: 0, all: 1 },
        app: { product: "crew", prefix: "crew", active_installs: 0, behind_count: 0, retired: true },
        current: null,
        staged: [
          {
            product: "crew",
            prefix: "crew",
            version: "1.2",
            sha256: "abc",
            published: 0,
            archived: false,
            state: "staged",
            size_bytes: 100,
            minimum_multiplier: 1,
            installs: 0,
          },
        ],
      };
    }
    return { submissions: [], total: 0 };
  });
  render(<OfficialReleases />);
  expect(await screen.findByRole("heading", { name: "Releases" })).toBeVisible();
  fireEvent.click((await screen.findAllByRole("button", { name: "Open →" }))[0]);
  const publishButtons = await screen.findAllByRole("button", { name: "Publish release" });
  expect(publishButtons[0]).toBeDisabled();
});
it("keeps the combined directory paginated and sends selected filters to the server", async () => {
  const ops = vi
    .spyOn(api, "op")
    .mockResolvedValue({
      users: [
        {
          account: "a",
          entry: "",
          invite: "",
          email: "a@example.test",
          role: "user",
          status: "active",
          apps: 2,
          microcredits: 52000000,
          joined: "2026-11-26 10:00:00.000Z",
        },
      ],
      total: 5000,
    });
  render(
    <UserDirectory
      me={{
        hosted: true,
        id: "owner",
        email: "owner@example.test",
        role: "admin",
        admin: true,
        owner: true,
      }}
    />,
  );
  expect(
    await screen.findByRole("columnheader", { name: "Apps" }),
  ).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "user.directory",
      expect.objectContaining({ offset: 25, limit: 25 }),
    ),
  );
  fireEvent.change(screen.getByLabelText("Role"), { target: { value: "builder" } });
  await waitFor(() => expect(ops).toHaveBeenCalledWith(
    "user.directory", expect.objectContaining({ role: "builder", offset: 0 }),
  ));
  fireEvent.change(screen.getByLabelText("Status"), {
    target: { value: "waiting" },
  });
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "user.directory",
      expect.objectContaining({ status: "waiting", offset: 0 }),
    ),
  );
  fireEvent.change(screen.getByLabelText("Sort by"), {
    target: { value: "credits_asc" },
  });
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "user.directory",
      expect.objectContaining({ sort: "credits_asc", offset: 0 }),
    ),
  );
  fireEvent.change(screen.getByLabelText("Users per page"), {
    target: { value: "100" },
  });
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "user.directory",
      expect.objectContaining({ limit: 100, offset: 0 }),
    ),
  );
});
it("requires completion before keyboard confirmation and ignores track clicks", () => {
  const confirm = vi.fn();
  render(<DeleteSlider disabled={false} onConfirm={confirm} />);
  const slider = screen.getByRole("slider");
  fireEvent.click(slider);
  fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  expect(confirm).not.toHaveBeenCalled();
  for (let i = 1; i < 10; i++) fireEvent.keyDown(slider, { key: "ArrowRight" });
  fireEvent.keyDown(slider, { key: "Enter" });
  expect(confirm).toHaveBeenCalledTimes(1);
});

it("lets administrators copy the full digest and retire a product's current release", async () => {
  const digest = "12345678" + "a".repeat(49) + "abcdef0";
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "catalog.apps") {
      return {
        apps: [
          {
            product: "atlas",
            prefix: "atlas",
            current_version: "1.0",
            current_sha256: digest,
            current_size_bytes: 1048576,
            current_published: 1700000001,
            retired: false,
            staged_count: 0,
            total_releases: 1000,
            active_installs: 12,
            behind_count: 3,
          },
        ],
        total: 1000,
        summary: {
          total_apps: 1000,
          active_apps: 990,
          staged_apps: 5,
          retired_apps: 10,
          total_releases: 1000000,
          staged_releases: 5,
          pending_submissions: 0,
        },
      };
    }
    if (name === "catalog.releases") {
      return {
        releases: [
          {
            product: "atlas",
            prefix: "atlas",
            version: "1.0",
            sha256: digest,
            published: 1700000001,
            archived: false,
            state: "current",
            size_bytes: 1048576,
            minimum_multiplier: 1,
            installs: 9,
          },
        ],
        total: 1,
        counts: { in_use: 1, staged: 0, current: 1, previous: 999, all: 1000 },
        app: { product: "atlas", prefix: "atlas", active_installs: 12, behind_count: 3, retired: false },
        current: {
          product: "atlas",
          prefix: "atlas",
          version: "1.0",
          sha256: digest,
          published: 1700000001,
          archived: false,
          state: "current",
          size_bytes: 1048576,
          minimum_multiplier: 1,
          installs: 9,
        },
        staged: [],
      };
    }
    return { archived: true };
  });
  const write = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", Object.assign(Object.create(navigator), { clipboard: { writeText: write } }));
  vi.spyOn(window, "confirm").mockReturnValue(true);
  try {
    render(<OfficialReleases />);
    fireEvent.click((await screen.findAllByRole("button", { name: "Open →" }))[0]);
    const digestNodes = await screen.findAllByText("sha256: 12345678…abcdef0");
    expect(digestNodes[0]).toHaveAttribute("title", digest);
    fireEvent.click(screen.getAllByRole("button", { name: "Copy SHA-256 for Atlas 1.0" })[0]);
    expect(write).toHaveBeenCalledWith(digest);
    fireEvent.click(screen.getByRole("button", { name: "Retire app" }));
    await waitFor(() => expect(ops).toHaveBeenCalledWith("catalog.archive", { sha256: digest }));
  } finally {
    vi.unstubAllGlobals();
  }
});

it("deploys an archived version only after the user enables and selects it", async () => {
  const ops = vi.spyOn(api, "op").mockResolvedValueOnce({ enabled: true, releases: [
    { product: "crew", version: "2", sha256: "current", published: 2 },
    { product: "crew", version: "1", sha256: "older", published: 1, archived: true, minimum_multiplier: 6 },
  ] }).mockResolvedValueOnce({ app: { id: "workspace000001" } });
  render(<OfficialCatalog />);
  fireEvent.click(await screen.findByRole("button", { name: "Choose Crew" }));
  const release = screen.getByLabelText("Release");
  expect(release).toHaveValue("current");
  expect(screen.queryByRole("option", { name: "1 (archived)" })).toBeNull();
  fireEvent.click(screen.getByLabelText("Include archived releases"));
  fireEvent.change(release, { target: { value: "older" } });
  const resources = screen.getByLabelText("Resources");
  expect(resources).toHaveValue("6");
  expect(resources.querySelectorAll("option")).toHaveLength(8);
  fireEvent.change(resources, {target: {value: "1"}});
  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await waitFor(() => expect(ops).toHaveBeenCalledWith("catalog.install",
    { product: "crew", name: "My Crew", multiplier: 1, sha256: "older", allow_archived: true }, expect.any(String)));
});

it("offers both active Crew versions and pins the older selection", async () => {
  const ops = vi.spyOn(api, "op").mockResolvedValueOnce({ enabled: true, releases: [
    { product: "crew", version: "0.45.4-drop.5", sha256: "older", published: 1 },
    { product: "crew", version: "0.45.4-drop.6", sha256: "latest", published: 2 },
  ] }).mockResolvedValueOnce({ app: { id: "workspace000001" } });
  render(<OfficialCatalog />);
  fireEvent.click(await screen.findByRole("button", { name: "Choose Crew" }));
  const release = screen.getByLabelText("Release");
  expect(release).toHaveValue("latest");
  expect(release.querySelectorAll("option")).toHaveLength(2);
  fireEvent.change(release, { target: { value: "older" } });
  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await waitFor(() => expect(ops).toHaveBeenCalledWith("catalog.install",
    expect.objectContaining({ sha256: "older" }), expect.any(String)));
});

it("selects the submitted revision from the review queue into the stage dialog", async () => {
  const commit_url = "https://github.com/example/tool/commit/" + "a".repeat(40);
  vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "catalog.submissions") {
      return { submissions: [{ commit_url, submitted_by: "builder", submitted_by_email: "dev@example.test" }], total: 1 };
    }
    if (name === "catalog.apps") {
      return {
        apps: [],
        total: 0,
        summary: { total_apps: 0, active_apps: 0, staged_apps: 0, retired_apps: 0, total_releases: 0, staged_releases: 0, pending_submissions: 1 },
      };
    }
    return { releases: [], total: 0 };
  });
  render(<OfficialReleases />);
  fireEvent.click(await screen.findByRole("tab", { name: /Queue/i }));
  fireEvent.click(await screen.findByRole("button", { name: "Use reviewed commit" }));
  expect(screen.getByLabelText("Reviewed GitHub commit")).toHaveValue(commit_url);
});

it("invites an account directly as a developer", async () => {
  vi.spyOn(api, "op").mockResolvedValue({ users: [], total: 0 });
  const invite = vi.spyOn(api.dropApi, "createInvite").mockResolvedValue({
    invite: { id: "inv000000000001", email: "dev@example.test", role: "builder", state: "open", invited_by: "owner", created: "", expires_at: "", used_by: "", used_at: "", revoked_at: "" },
    sign_in_url: "https://drop.example.test/#/invite",
  });
  render(<UserDirectory me={{ hosted: true, id: "owner", email: "admin@example.test", role: "admin", admin: true, owner: true }} />);
  fireEvent.click(screen.getByRole("button", { name: "Invite someone" }));
  fireEvent.change(screen.getByLabelText("Email"), { target: { value: "dev@example.test" } });
  fireEvent.change(screen.getByLabelText("Invitation role"), { target: { value: "builder" } });
  fireEvent.click(screen.getByRole("button", { name: "Create invitation" }));
  await waitFor(() => expect(invite).toHaveBeenCalledWith({ email: "dev@example.test", role: "builder" }));
});


it("checks an uploaded executable before enabling private creation", async () => {
  const ops = vi.spyOn(api, "op").mockResolvedValue({ path: "/api/drop/upload/fixture" });
  const file = new File(["ELF fixture"], "tool");
  const put = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({
    product: "third-product", version: "0.1", sha256: "f".repeat(64), minimum_multiplier: 2,
  })));
  render(<CreateWorkspace privateBuild />);
  fireEvent.change(screen.getByLabelText("Linux executable"), {target: { files: [file] }});
  expect(await screen.findByText("Third Product · 0.1")).toBeVisible();
  expect(ops).toHaveBeenCalledWith("builder.build_upload", {});
  expect(put).toHaveBeenCalledWith("/api/drop/upload/fixture", {method: "PUT", body: file, credentials: "omit", redirect: "error"});
  expect(screen.getByRole("button", {name:"Create app"})).toBeEnabled();
  fireEvent.change(screen.getByLabelText("Source"), {target: {value: "url"}});
  expect(screen.getByRole("button", {name:"Create app"})).toBeDisabled();
});

it("supports creating a custom app from a one-time CLI upload URL and checking its inspected build", async () => {
  const tokenStr = "K".repeat(32);
  const uploadPath = `/api/drop/upload/${tokenStr}`;
  const fullUrl = `${window.location.origin}${uploadPath}`;
  const expectedCurl = `curl -fsS -T ./path/to/binary "${fullUrl}"`;
  const digest = "e".repeat(64);
  let statusCalls = 0;
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "builder.build_upload") {
      return {
        url: fullUrl,
        path: uploadPath,
        method: "PUT",
        max_bytes: 90 * 1024 * 1024,
        expires_at: "2026-12-23T16:15:00Z",
        activate: false,
        example: "",
      };
    }
    if (name === "builder.build_status") {
      statusCalls += 1;
      if (statusCalls === 1) {
        return { pending_upload: true };
      }
      return {
        pending_upload: false,
        build: {
          product: "remote-tool",
          version: "2.0.0",
          sha256: digest,
          size_bytes: 4096,
          minimum_multiplier: 3,
          inspected_at: "2026-12-23T16:01:00Z",
          expires_at: "2026-12-23T16:16:00Z",
        },
      };
    }
    if (name === "builder.build_create") {
      return { app: { id: "app000000000099", deployment_id: "d-app000000000099-dep-1" } };
    }
    throw new Error("unexpected op " + name);
  });
  const writeText = vi.fn().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText },
  });
  localStorage.clear();
  sessionStorage.clear();

  render(<CreateWorkspace privateBuild />);
  fireEvent.change(screen.getByLabelText("Source"), { target: { value: "cli" } });
  expect(screen.getByRole("button", { name: "Create app" })).toBeDisabled();

  fireEvent.click(screen.getByRole("button", { name: "Generate one-time upload URL" }));
  expect(await screen.findByLabelText("One-time build upload URL")).toHaveTextContent(fullUrl);
  expect(ops).toHaveBeenCalledWith("builder.build_upload", {});
  expect(screen.getByLabelText("Build upload curl command")).toHaveTextContent(expectedCurl);
  expect(JSON.stringify(localStorage)).not.toContain(tokenStr);
  expect(JSON.stringify(sessionStorage)).not.toContain(tokenStr);

  fireEvent.click(screen.getByRole("button", { name: "Copy URL" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(fullUrl));
  fireEvent.click(screen.getByRole("button", { name: "Copy curl command" }));
  await waitFor(() => expect(writeText).toHaveBeenCalledWith(expectedCurl));

  // First check: upload still pending.
  fireEvent.click(screen.getByRole("button", { name: "Check uploaded build" }));
  expect(await screen.findByText(/Still waiting for upload/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Create app" })).toBeDisabled();

  // Second check: remote PUT completed, one-time URL is cleared and Create app is enabled.
  fireEvent.click(screen.getByRole("button", { name: "Check uploaded build" }));
  expect(await screen.findByText("Remote Tool · 2.0.0")).toBeVisible();
  expect(screen.queryByLabelText("One-time build upload URL")).not.toBeInTheDocument();
  expect(screen.getByLabelText("App name")).toHaveValue("My Remote Tool");
  expect(screen.getByRole("radio", { name: /^3×/ })).toBeChecked();
  expect(screen.getByRole("button", { name: "Create app" })).toBeEnabled();

  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "builder.build_create",
      { name: "My Remote Tool", sha256: digest, multiplier: 3 },
      expect.any(String),
    ),
  );
});

it("supports direct S3 presigned build upload and chunked browser build upload for > 90 MiB binaries", async () => {
  const s3Url = "https://s3.eu-north-1.amazonaws.com/bucket/releases/staging/upbuild00000001?X-Amz-Signature=cafebabe";
  const digest = "d".repeat(64);
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "builder.build_upload") {
      return {
        url: window.location.origin + "/api/drop/upload/" + "B".repeat(32),
        path: "/api/drop/upload/" + "B".repeat(32),
        method: "PUT",
        max_bytes: 512 * 1024 * 1024,
        single_max_bytes: 90 * 1024 * 1024,
        chunk_bytes: 4,
        upload_id: "upbuild00000001",
        direct_upload: {
          url: s3Url,
          method: "PUT",
          headers: {
            "Content-Type": "application/octet-stream",
            "If-None-Match": "*",
          },
        },
        expires_at: "2026-12-23T16:15:00Z",
        activate: false,
        example: "",
      };
    }
    if (name === "builder.build_complete") {
      return { product: "huge-tool", version: "3.0.0", sha256: digest, minimum_multiplier: 2 };
    }
    throw new Error("unexpected op " + name);
  });

  // 1. Direct S3 mode via CLI source.
  const { unmount } = render(<CreateWorkspace privateBuild />);
  fireEvent.change(screen.getByLabelText("Source"), { target: { value: "cli" } });
  fireEvent.click(screen.getByRole("button", { name: "Generate one-time upload URL" }));
  fireEvent.click(await screen.findByRole("button", { name: /Direct S3/i }));
  expect(screen.getByLabelText("One-time build upload URL")).toHaveTextContent(s3Url);
  fireEvent.click(screen.getByRole("button", { name: "Finish & inspect upload" }));
  expect(await screen.findByText("Huge Tool · 3.0.0")).toBeVisible();
  expect(ops).toHaveBeenCalledWith("builder.build_complete", { upload_id: "upbuild00000001" });
  expect(screen.getByRole("button", { name: "Create app" })).toBeEnabled();
  unmount();

  // 2. Chunked browser file upload when file.size > chunk_bytes.
  const ranges: string[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (_url, init) => {
    const h = (init?.headers ?? {}) as Record<string, string>;
    ranges.push(h["Content-Range"] || "");
    const done = ranges.length === 3;
    return new Response(
      JSON.stringify(done ? { product: "chunk-tool", version: "1.5.0", sha256: digest, minimum_multiplier: 1 } : { state: "uploading" }),
      { status: done ? 200 : 202, headers: { "Content-Type": "application/json" } },
    );
  });
  render(<CreateWorkspace privateBuild />);
  const file = new File([new Uint8Array(10)], "big-tool");
  fireEvent.change(screen.getByLabelText("Linux executable"), { target: { files: [file] } });
  expect(await screen.findByText("Chunk Tool · 1.5.0")).toBeVisible();
  expect(ranges).toEqual(["bytes 0-3/10", "bytes 4-7/10", "bytes 8-9/10"]);
  expect(screen.getByRole("button", { name: "Create app" })).toBeEnabled();
});

it("lets the admin assign a new product's prefix at publication without upgrade_from", async () => {
  const commit = "https://github.com/example/tool/commit/" + "a".repeat(40);
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "catalog.apps") {
      return {
        apps: [
          {
            product: "my-tool",
            retired: true,
            staged_count: 1,
            staged_version: "1",
            total_releases: 1,
            active_installs: 0,
            behind_count: 0,
          },
        ],
        total: 1,
        summary: { total_apps: 1, active_apps: 0, staged_apps: 1, retired_apps: 1, total_releases: 1, staged_releases: 1, pending_submissions: 0 },
      };
    }
    if (name === "catalog.releases") {
      const staged = {
        product: "my-tool",
        version: "1",
        size_bytes: 100,
        sha256: "abc",
        published: 0,
        archived: false,
        state: "staged",
        minimum_multiplier: 1,
        installs: 0,
        commit_url: commit,
      };
      return {
        releases: [staged],
        total: 1,
        counts: { in_use: 1, staged: 1, current: 0, previous: 0, all: 1 },
        app: { product: "my-tool", prefix: "", active_installs: 0, behind_count: 0, retired: true },
        current: null,
        staged: [staged],
      };
    }
    return { published: true };
  });
  render(<OfficialReleases />);
  fireEvent.click((await screen.findAllByRole("button", { name: "Open →" }))[0]);
  fireEvent.click((await screen.findAllByRole("button", { name: "Publish release" }))[0]);
  const dialog = await screen.findByRole("dialog");
  const prefix = screen.getByLabelText("Catalog prefix");
  const confirmPublish = dialog.querySelector("button.primary") as HTMLButtonElement;
  fireEvent.change(prefix, { target: { value: "dev-labs" } });
  expect(confirmPublish).toBeDisabled();
  fireEvent.change(prefix, { target: { value: "tool" } });
  fireEvent.click(confirmPublish);
  await waitFor(() => expect(ops).toHaveBeenCalledWith("catalog.publish", { sha256: "abc", prefix: "tool" }));
});

it("shows a single forward-only Upgrade button for any prior release without upgrade_from", async () => {
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "app.status") {
      return { phase: "running", deployment_id: "d-1-dep-1", reported_deployment_id: "d-1-dep-1", placed: true };
    }
    return { app: { id: "app1" } };
  });
  const reload = vi.fn();
  render(
    <WorkspaceDetail
      app={{
        id: "app1",
        kind: "managed",
        sign_in_email_enabled: true,
        owner_email: "alice@example.test",
        name: "My Crew",
        slug: "crew-abc",
        owner: "u1",
        nib_app_id: "d-app1",
        volume_id: "d-app1-vol",
        hostname: "crew-abc.pocketcontext.store",
        desired_state: "on-request",
        idle_timeout_ms: 300000,
        vcpu: 1,
        memory_mib: 512,
        disk_mib: 4096,
        http_port: 8080,
        hook_port: 9090,
        executable_name: "crew",
        args: [],
        env: {},
        health_kind: "tcp",
        health_path: "",
        deployment_seq: 1,
        deployment_id: "d-app1-dep-1",
        current_release: "rel1",
        disk_locked: true,
        archived: false,
        archived_at: "",
        created: "",
        updated: "",
        product: "crew",
        target_sha256: "very-old-sha",
        installed_version: "0.45.4-drop.5",
      }}
      latest={{
        product: "crew",
        version: "0.45.4-drop.11",
        sha256: "current-sha",
        size_bytes: 1048576,
        published: 2,
        minimum_multiplier: 2,
      }}
      reload={reload}
      showSettings={false}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Upgrade" }));
  fireEvent.click(screen.getByRole("button", { name: "Confirm upgrade" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith("app.upgrade", { app: "app1", sha256: "current-sha" }),
  );
});

it("shows published products beyond Crew and Atlas in the catalog", async () => {
  vi.spyOn(api, "op").mockResolvedValue({enabled: true, releases: [
    {product: "new-product", version: "2.0", sha256: "abc", published: 2, minimum_multiplier: 2},
  ]});
  render(<OfficialCatalog />);
  fireEvent.click(await screen.findByRole("button", {name: "Choose New Product"}));
  expect(screen.getByLabelText("App name")).toHaveValue("My New Product");
  expect(screen.getByLabelText("Release")).toHaveValue("abc");
  expect(screen.getByLabelText("Resources").querySelectorAll("option")).toHaveLength(8);
});

it("does not show an activation toggle on Releases when no releases exist", async () => {
  vi.spyOn(api, "op").mockImplementation(async (name) =>
    name === "catalog.apps"
      ? { apps: [], total: 0, summary: { total_apps: 0, active_apps: 0, staged_apps: 0, retired_apps: 0, total_releases: 0, staged_releases: 0, pending_submissions: 0 } }
      : { submissions: [], releases: [], total: 0 },
  );
  render(<OfficialReleases />);
  expect(await screen.findByRole("heading", { name: "Releases" })).toBeVisible();
  expect(screen.queryByRole("button", { name: /Enable official app catalog/i })).toBeNull();
});

it("shows an empty catalog message when no official releases are published", async () => {
  vi.spyOn(api, "op").mockResolvedValue({ releases: [] });
  render(<OfficialCatalog />);
  expect(await screen.findByText("No official apps are published yet.")).toBeVisible();
  expect(screen.queryByText(/awaiting activation/i)).toBeNull();
  expect(
    screen.queryAllByRole("button").filter((b) => !b.classList.contains("drop-help-button")),
  ).toHaveLength(0);
});

it("shows local disk usage, credits breakdown, and auto-scale banner on the app page without S3 byte tiles", async () => {
  vi.spyOn(api, "op").mockResolvedValue({ releases: [] });
  const totalBytes = 6 * 1024 ** 3;
  const usedBytes = 2 * 1024 ** 3;
  render(
    <OfficialWorkspace
      app={{
        id: "app1", name: "crew", slug: "crew", owner: "u1", owner_email: "u@example.test",
        nib_app_id: "d-app1", volume_id: "vol1", hostname: "crew.drop.test",
        desired_state: "on-request", idle_timeout_ms: 300000, vcpu: 1, memory_mib: 768, disk_mib: 6144,
        http_port: 8080, hook_port: 0, executable_name: "crew", args: [], env: {},
        health_kind: "tcp", health_path: "/", deployment_seq: 3, deployment_id: "d-app1-dep-3",
        current_release: "rel1", disk_locked: true, archived: false, archived_at: "",
        created: "", updated: "", kind: "managed", crew_owner_email: "u@example.test", sign_in_email_enabled: true,
        product: "crew", installed_version: "0.45.4-drop.17", target_sha256: "sha1", minimum_multiplier: 2,
        disk_resize_supported: true,
        volume_usage: { total_bytes: totalBytes, used_bytes: usedBytes, measured_at: "2026-12-04T22:00:00Z" },
        auto_resize: { from_multiplier: 2, to_multiplier: 3, used_percent: 82, at: 1_796_420_000 },
      }}
      credits={{
        compute: 25_000_000, s3: 1_200_000, live_s3_today: 500_000, backup_storage: 0,
        total: 26_200_000, euro_micros_per_credit: 10000,
      }}
      reload={() => {}}
    />,
  );
  expect(screen.getByRole("heading", { name: "Usage & storage" })).toBeVisible();
  expect(screen.getByRole("meter", { name: "Local disk" })).toBeInTheDocument();
  expect(screen.getByText(/Scaled automatically from 2× to 3× because local disk reached 82%/i)).toBeVisible();
  expect(screen.getByText(/Scales up one tier automatically at 80% disk usage/i)).toBeVisible();
  expect(screen.queryByText("S3 stored")).toBeNull();
  expect(screen.queryByText("S3 ingress (upload)")).toBeNull();
  expect(screen.queryByText("S3 egress (download)")).toBeNull();
  expect(screen.getByText("25 credits")).toBeVisible();
  expect(screen.getByText("1.2 credits")).toBeVisible();
  expect(screen.getByText(/~0\.5 credits est\. today/i)).toBeVisible();
});

it("lets an admin force-upgrade behind official apps from the Releases detail card", async () => {
  const current = {
    product: "crew",
    prefix: "crew",
    version: "0.46.1",
    sha256: "sha-current",
    size_bytes: 2 * 1024 * 1024,
    published: 20,
    archived: false,
    minimum_multiplier: 2,
    state: "current",
    installs: 1,
    commit_url: "https://github.com/pocketcontext-labs/pocketcontext-crew/commit/1234567890abcdef1234567890abcdef12345678",
  };
  const ops = vi.spyOn(api, "op").mockImplementation(async (name) => {
    if (name === "catalog.apps") {
      return {
        apps: [
          {
            product: "crew",
            prefix: "crew",
            current_version: "0.46.1",
            current_sha256: "sha-current",
            active_installs: 2,
            behind_count: 1,
            retired: false,
            total_releases: 2,
          },
        ],
        total: 1,
        summary: {
          total_apps: 1,
          active_apps: 1,
          staged_apps: 0,
          retired_apps: 0,
          total_releases: 2,
          staged_releases: 0,
          pending_submissions: 0,
        },
      };
    }
    if (name === "catalog.releases") {
      return {
        releases: [current],
        total: 1,
        current,
        staged: [],
        app: {
          product: "crew",
          prefix: "crew",
          active_installs: 2,
          behind_count: 1,
          retired: false,
        },
        counts: { in_use: 1, staged: 0, previous: 1, all: 2 },
      };
    }
    if (name === "app.list") {
      return {
        apps: [
          {
            id: "app-old",
            name: "Customer Crew",
            slug: "crew-old",
            owner: "u1",
            owner_email: "customer@example.test",
            product: "crew",
            target_sha256: "sha-old",
            installed_version: "0.45.4-drop.11",
            archived: false,
          },
          {
            id: "app-current",
            name: "Up To Date Crew",
            slug: "crew-cur",
            owner: "u2",
            owner_email: "other@example.test",
            product: "crew",
            target_sha256: "sha-current",
            installed_version: "0.46.1",
            archived: false,
          },
        ],
        has_more: false,
      };
    }
    return { app: { id: "app-old", target_sha256: "sha-current" } };
  });
  render(<OfficialReleases />);
  fireEvent.click((await screen.findAllByRole("button", { name: "Open →" }))[0]);
  fireEvent.click(await screen.findByRole("button", { name: "Force upgrade…" }));
  expect(await screen.findByText("Customer Crew")).toBeVisible();
  expect(screen.queryByText("Up To Date Crew")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Upgrade" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith("catalog.upgrade_app", {
      app: "app-old",
      sha256: "sha-current",
    }),
  );
});

it("renders dynamic catalog cards, sort_order, badges, highlights, docs links, and clean fallbacks", async () => {
  vi.spyOn(api, "op").mockResolvedValue({
    enabled: true,
    releases: [
      {
        product: "echo",
        display_name: "PocketContext Echo",
        category: "Mirror · WhatsApp",
        tagline: "Your WhatsApp Web conversations, searchable by AI.",
        description: "Passively mirror WhatsApp Web chats as you browse.",
        highlights: ["Passive Chrome extension capture"],
        docs_url: "https://www.pocketcontext.com/echo/",
        icon: "brand:echo",
        badge: "New",
        sort_order: 60,
        version: "0.6.0",
        sha256: "sha-echo",
        published: 9,
        minimum_multiplier: 1,
      },
      {
        product: "crew",
        display_name: "PocketContext Crew",
        category: "AI agent board",
        tagline: "One board for you and your AI agents.",
        description: "Write down what your agents should know, once.",
        highlights: ["Versioned notes in folders"],
        docs_url: "https://www.pocketcontext.com/crew/",
        icon: "brand:crew",
        sort_order: 10,
        version: "0.46.1",
        sha256: "sha-crew",
        published: 2,
        minimum_multiplier: 1,
      },
      {
        product: "dealbook",
        display_name: "DealBook",
        summary: "Track deals, contacts, and follow-ups.",
        icon: "lucide:briefcase",
        sort_order: 100,
        version: "1.0.0",
        sha256: "sha-db",
        published: 10,
        minimum_multiplier: 1,
      },
      {
        product: "bare-tool",
        version: "0.1.0",
        sha256: "sha-bare",
        published: 11,
        minimum_multiplier: 1,
      },
    ],
  });
  render(<OfficialCatalog releaseSelection={false} />);
  expect(await screen.findByRole("heading", { name: "PocketContext Crew" })).toBeVisible();
  expect(screen.getByText("One board for you and your AI agents.")).toBeVisible();
  expect(screen.getByText("PocketContext Echo")).toBeVisible();
  expect(screen.getByText("New")).toBeVisible();
  expect(screen.getByRole("heading", { name: "DealBook" })).toBeVisible();
  expect(screen.getByText("Track deals, contacts, and follow-ups.")).toBeVisible();
  expect(screen.getByRole("heading", { name: "Bare Tool" })).toBeVisible();
  expect(screen.getByText(/Official hosted app ready to launch/i)).toBeVisible();

  // Verify sort_order takes precedence over published timestamp (Crew 10 before Echo 60 before DealBook 100 before Bare Tool 1000).
  const headings = screen
    .getAllByRole("heading", { level: 3 })
    .map((h) => h.textContent);
  expect(headings.slice(0, 4)).toEqual([
    "PocketContext Crew",
    "PocketContext Echo",
    "DealBook",
    "Bare Tool",
  ]);
  const learnMore = screen.getAllByRole("link", { name: /Learn more/i });
  expect(learnMore.map((el) => el.getAttribute("href"))).toEqual([
    "https://www.pocketcontext.com/crew/",
    "https://www.pocketcontext.com/echo/",
  ]);
});

it("gives early soft-limit feedback on Catalog and guides the user to add credits or manage apps", async () => {
  vi.spyOn(api, "op").mockResolvedValue({
    enabled: true,
    releases: [
      { product: "forms", version: "0.1.3", sha256: "sha-forms", published: 3, minimum_multiplier: 1 },
      { product: "atlas", version: "0.27.2", sha256: "sha-atlas", published: 2, minimum_multiplier: 2 },
    ],
  });
  render(
    <OfficialCatalog
      releaseSelection={false}
      credits={{
        balance: -1_080_000,
        available: 48_920_000,
        overdraft_limit: 50,
        euro_micros_per_credit: 10_000,
        daily_cost: 0,
        awake_rate: 0,
        active_rate: 0,
        apps_count: 2,
        app_limit: 2,
        unfunded_app_limit: 2,
        funded_app_limit: 10,
        app_limit_reached: true,
        app_limit_next_step: "add_credits",
        min_top_up_label: "€5.00",
        app_limit_message:
          "You've reached the limit of 2 apps without credits. Add credits (from €5.00) to create up to 10 apps, or delete an unused app.",
      }}
    />,
  );
  expect(await screen.findByText(/App limit reached \(2 of 2 without credits\)/i)).toBeVisible();
  expect(screen.getByRole("link", { name: "Add credits" })).toHaveAttribute("href", "#/credits");
  expect(screen.getByRole("link", { name: "Manage your apps" })).toHaveAttribute("href", "#/apps");
  expect(screen.getByRole("button", { name: "Choose Forms" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Choose Atlas" })).toBeDisabled();
});

it("opens a deep-linked official app directly in the create form and submits catalog.install", async () => {
  const onSelectProduct = vi.fn();
  const ops = vi
    .spyOn(api, "op")
    .mockResolvedValueOnce({
      releases: [
        {
          product: "sites",
          version: "0.1.3",
          sha256: "sha-sites",
          published: 5,
          minimum_multiplier: 1,
          create_notice: "Custom domain required to publish publicly: attach your own domain after creation.",
        },
        { product: "crew", version: "0.47.0", sha256: "sha-crew", published: 4, minimum_multiplier: 1 },
      ],
    })
    .mockResolvedValueOnce({ app: { id: "siteapp00000001" } });
  render(
    <OfficialCatalog
      releaseSelection={false}
      selectedProduct="sites"
      onSelectProduct={onSelectProduct}
    />,
  );
  expect(await screen.findByRole("heading", { name: "Create a Sites app" })).toBeVisible();
  const nameInput = await screen.findByLabelText("App name");
  expect(nameInput).toHaveValue("My Sites");
  expect(screen.getByText(/Custom domain required to publish publicly/i)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Create app" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "catalog.install",
      { product: "sites", name: "My Sites" },
      expect.any(String),
    ),
  );
  expect(onSelectProduct).not.toHaveBeenCalled();
});

it("falls back to the catalog grid when a deep-linked product is unavailable", async () => {
  const onSelectProduct = vi.fn();
  vi.spyOn(api, "op").mockResolvedValueOnce({
    releases: [
      { product: "sites", version: "0.1.3", sha256: "sha-sites", published: 5, minimum_multiplier: 1 },
    ],
  });
  render(
    <OfficialCatalog
      releaseSelection={false}
      selectedProduct="retired-app"
      onSelectProduct={onSelectProduct}
    />,
  );
  expect(await screen.findByRole("heading", { name: "Catalog" })).toBeVisible();
  expect(await screen.findByText(/isn’t available in the catalog/i)).toBeVisible();
  expect(screen.getByRole("button", { name: "Choose Sites" })).toBeVisible();
  expect(onSelectProduct).toHaveBeenCalledWith("", true);
});

it("syncs selection callbacks on Choose and Cancel", async () => {
  const onSelectProduct = vi.fn();
  vi.spyOn(api, "op").mockResolvedValueOnce({
    releases: [
      { product: "sites", version: "0.1.3", sha256: "sha-sites", published: 5, minimum_multiplier: 1 },
    ],
  });
  render(
    <OfficialCatalog
      releaseSelection={false}
      onSelectProduct={onSelectProduct}
    />,
  );
  fireEvent.click(await screen.findByRole("button", { name: "Choose Sites" }));
  expect(onSelectProduct).toHaveBeenCalledWith("sites");
  expect(await screen.findByRole("heading", { name: "Create a Sites app" })).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(onSelectProduct).toHaveBeenCalledWith("");
  expect(await screen.findByRole("heading", { name: "Catalog" })).toBeVisible();
});

it("lets admins edit a catalog card with live preview and import listings JSON", async () => {
  const { CatalogListingEditorModal, CatalogListingsImportModal } = await import(
    "./CatalogListingEditor"
  );
  const ops = vi
    .spyOn(api, "op")
    .mockResolvedValueOnce({ product: "echo" })
    .mockResolvedValueOnce({
      schema: "drop.catalog-listings/v1",
      applied: ["echo"],
      skipped: [],
      applied_count: 1,
      skipped_count: 0,
    });
  const onSaved = vi.fn();
  const { unmount } = render(
    <CatalogListingEditorModal
      product="echo"
      currentVersion="0.6.0"
      defaults={{ display_name: "PocketContext Echo", summary: "Default summary" }}
      onClose={vi.fn()}
      onSaved={onSaved}
    />,
  );
  fireEvent.change(screen.getByLabelText("Category"), {
    target: { value: "Mirror · WhatsApp" },
  });
  fireEvent.change(screen.getByLabelText("Tagline"), {
    target: { value: "Live preview tagline" },
  });
  fireEvent.click(screen.getByRole("button", { name: /Add highlight/i }));
  fireEvent.change(screen.getByLabelText("Highlight 1"), {
    target: { value: "Passive Chrome extension" },
  });
  expect(screen.getByText("Live preview tagline")).toBeVisible();
  expect(screen.getByText("Passive Chrome extension")).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Save catalog card" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith(
      "catalog.listing_set",
      expect.objectContaining({
        product: "echo",
        category: "Mirror · WhatsApp",
        tagline: "Live preview tagline",
        highlights: ["Passive Chrome extension"],
      }),
    ),
  );
  expect(onSaved).toHaveBeenCalled();
  unmount();

  const onImported = vi.fn();
  render(<CatalogListingsImportModal onClose={vi.fn()} onImported={onImported} />);
  fireEvent.change(screen.getByLabelText("Catalog listings JSON"), {
    target: {
      value: JSON.stringify({
        schema: "drop.catalog-listings/v1",
        listings: [{ product: "echo", tagline: "Imported tagline" }],
      }),
    },
  });
  expect(screen.getByText(/1 listing ready/i)).toBeVisible();
  fireEvent.click(screen.getByRole("button", { name: "Import catalog cards" }));
  await waitFor(() =>
    expect(ops).toHaveBeenCalledWith("catalog.listings_import", {
      schema: "drop.catalog-listings/v1",
      listings: [{ product: "echo", tagline: "Imported tagline" }],
      only_existing: true,
      overwrite: false,
    }),
  );
  expect(onImported).toHaveBeenCalledWith(
    "Imported catalog listings: 1 applied, 0 skipped.",
  );
});

it("renders the brand:tape SVG preset instead of a Lucide fallback", async () => {
  const { BRAND_ICON_PRESETS, CatalogAppIcon } = await import("./CatalogIcons");
  expect(BRAND_ICON_PRESETS).toContainEqual({
    id: "brand:tape",
    label: "Tape",
    group: "brand",
  });
  const { container } = render(<CatalogAppIcon kind="brand:tape" />);
  const wrapper = container.querySelector(".catalog-icon");
  expect(wrapper).not.toBeNull();
  expect(wrapper).not.toHaveClass("catalog-icon--preset");
  expect(wrapper?.querySelector("svg")).toHaveAttribute("viewBox", "0 0 32 32");
  expect(wrapper?.querySelectorAll("circle")).toHaveLength(2);
});
