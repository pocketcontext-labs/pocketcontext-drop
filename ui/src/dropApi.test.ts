import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { pb } from "./api";
import { dropApi, op, OpError, uploadChunked } from "./dropApi";

const user = { id: "user00000000001", collectionId: "_pb_users_auth_", collectionName: "users" };
const token = `synthetic.${btoa(JSON.stringify({ exp: 4102444800 }))}.signature`;
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

beforeEach(() => pb.authStore.save(token, user));
afterEach(() => {
  vi.restoreAllMocks();
  pb.authStore.clear();
});

it("calls one operation route with {op, input} and returns the result", async () => {
  const fetch = vi.spyOn(globalThis, "fetch").mockResolvedValue(json({ result: { invites: [] } }));
  expect(await op<{ invites: unknown[] }>("invite.list", { limit: 200 })).toEqual({ invites: [] });
  const [url, init] = fetch.mock.calls[0];
  expect(new URL(String(url)).pathname).toBe("/api/drop/op");
  expect(JSON.parse(String((init as RequestInit).body))).toEqual({ op: "invite.list", input: { limit: 200 } });
});

it("keeps the session when an operation is refused, and ends it when the token is rejected", async () => {
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
    json({ status: 403, code: "forbidden", message: "You cannot change your own role.", data: {} }, 403),
  );
  const refused = dropApi.setUser("user00000000001", { role: "user" });
  await expect(refused).rejects.toBeInstanceOf(OpError);
  await expect(refused).rejects.toMatchObject({ status: 403, code: "forbidden", message: "You cannot change your own role." });
  expect(pb.authStore.token).toBe(token);
  vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(json({ status: 401, code: "unauthenticated", message: "Sign in first.", data: {} }, 401));
  await expect(dropApi.me()).rejects.toMatchObject({ status: 401 });
  expect(pb.authStore.token).toBe("");
});

it("uploads large binaries in sequential Content-Range chunks and resumes on 409 offset mismatch", async () => {
  const ranges: string[] = [];
  let call = 0;
  vi.spyOn(globalThis, "fetch").mockImplementation(async (_url, init) => {
    call += 1;
    const headers = (init?.headers ?? {}) as Record<string, string>;
    ranges.push(headers["Content-Range"] || "");
    if (call === 1) {
      return json({ code: "upload_offset_mismatch", data: { received_bytes: 4 } }, 409);
    }
    const done = headers["Content-Range"] === "bytes 8-9/10";
    return json(done ? { release: { id: "rel1", sha256: "a".repeat(64) }, created: true, deployed: false, deployment_id: "" } : { state: "uploading" }, done ? 200 : 202);
  });
  const progress: Array<[number, number]> = [];
  const file = new Blob([new Uint8Array(10)]);
  const res = await uploadChunked<{ release: { id: string } }>("/api/drop/upload/" + "A".repeat(32), file, (l, t) => progress.push([l, t]), 4);
  expect(res.release.id).toBe("rel1");
  expect(ranges).toEqual(["bytes 0-3/10", "bytes 4-7/10", "bytes 8-9/10"]);
  expect(progress[progress.length - 1]).toEqual([10, 10]);
});
