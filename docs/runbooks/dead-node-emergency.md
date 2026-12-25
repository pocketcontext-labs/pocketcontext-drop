# Dead Node Emergency Runbook

One-page operator runbook for recovering apps from a dead Drop NibRunner node while preserving Drop's core invariant: **an app runs on exactly one node at a time** (its microVM is the single writer of its SQLite database).

## 0. Detection & Triage

Drop alerts admins automatically on the `incidents` Web Push topic (iPhone/browser VAPID) and Admin Wake Stream (`drop watch`) for:

- **`node_offline`** (`critical`) — node has not reported for > 90 seconds.
- **`node_rebooted`** (`warning`, sticky) — node came back with a new Linux kernel `boot_id` (requires explicit admin acknowledgement/resolution).
- **`replica_barrier_failed`** (`critical`) — control-plane Litestream durability barrier failed twice consecutively.

| Symptom | What happened | Action |
| --- | --- | --- |
| `node_rebooted` and node is back `online` | Host rebooted cleanly; NibRunner restarted apps | Check `what=incidents` / Admin UI for any `failed` apps, inspect host hardware/kernel logs, then resolve `node_rebooted`. **Do not run emergency evacuate.** |
| `node_offline` for < 2–5 minutes, host responds to ping/SSH or provider console shows running | Brief network blip or agent restart | Wait for heartbeat to resume (`node_offline` auto-resolves). Do **not** disable or reassign while the host may still run VMs. |
| `node_offline` and provider console confirms host crash / hardware failure / unreachable | Confirmed dead host | Follow **Steps 1–5** below. |

---

## Step 1 — Fence the Dead Host (Mandatory Before Any Reassignment)

**Never reassign an app while the old host could wake up and write to S3 as a second SQLite writer.**

1. **Power off / hard-fence the server** in the host provider (e.g., Hetzner Robot → Server → Reset → *Shut down / Power off*, or cloud instance stop/terminate).
2. **Lock out the node agent in Drop** (revokes its tokens immediately):
   ```sh
   drop node set-state <node> disabled
   ```
   *(Or in Admin UI → **Nodes** → set State to **Disabled**; or Admin MCP `node.set_state`.)*
3. **If power-off cannot be confirmed 100%**, cut its S3 access immediately before continuing:
   - Remove the node's egress IP(s) from `NodeSourceIps` in the workload-identity CloudFormation stack, **and/or**
   - Deactivate its IAM node user access key (`aws iam update-access-key --status Inactive ...`).
4. Wait until the node shows `online: false` in `drop node list` (at most 90 seconds after its last heartbeat).

---

## Step 2 — Preview Evacuation (`dry_run`)

Preview the exact per-app reassignment plan and verify pool capacity without mutating state:

```sh
drop node evacuate <node> --emergency --confirm-node <node> --confirm-fenced --dry-run
```

*(Or in Admin UI → **Nodes** → click **Evacuate** on the disabled, offline node to inspect the live dry-run preview table.)*

Check for any `skipped` items (`no_capacity`, `resize_in_progress`, `restore_in_progress`) and verify whether healthy nodes have enough RAM/disk room.

---

## Step 3 — Execute Recovery (Choose Option A or B)

### Option A — Healthy Capacity Exists in the Pool

Reassign all active apps (and clear archived placements) in one atomic operation:

```sh
# Automatic best-fit pool placement:
drop node evacuate <node> --emergency --confirm-node <node> --confirm-fenced

# Or target a specific active, online, ready node:
drop node evacuate <node> --to <target-node> --emergency --confirm-node <node> --confirm-fenced
```

*(Or in Admin UI → **Nodes** → **Evacuate** → check the fencing confirmation box, type `<node>`, and click **Emergency Evacuate (Dead Node)**.)*

### Option B — Single-Node Pool or No Spare Capacity

1. Provision or replace the host using `drop-node`'s replacement converge workflow (see the node's deployment repository README):
   ```sh
   python3 converge.py --replace-node --admin-signin resend
   ```
2. Verify the replacement node is `active`, `online: true`, `host_state: "ready"`, and in the `shared` pool (`drop node list`).
3. Run **Option A** targeting the replacement node (`--to <new-node>`).

---

## Step 4 — Verify Recovery & Expect the Normal DNS Window

1. Confirm apps reach `running` or `sleeping` on their target node(s) (`drop app status <slug>` or Admin UI → **Apps**). Each app restores its SQLite database from its S3 Litestream replica (~1 s RPO).
2. **Expected DNS propagation window:** Cloudflare edges may keep resolving the old node's tunnel for **~2–5 minutes** after DNS sync, returning temporary `503`s on cached edges. This is accepted by design — never run an app on two nodes simultaneously.
3. Acknowledge and resolve the `node_offline` incident in Admin UI → **Incidents** (or Admin MCP `incident.update`).

---

## Step 5 — Post-Incident Cleanup

Once the dead node is `disabled`, `online: false`, and has `0` placed apps (and no pending volume deletions/backups):

1. Remove the node record from Drop:
   ```sh
   drop node delete <node> --confirm-name <node>
   ```
2. Delete the dead node's Cloudflare Tunnel (`cloudflared tunnel delete <tunnel-name>`).
3. Remove the dead node's IAM user/key and its egress CIDR(s) from `NodeSourceIps` in the workload-identity stack.
