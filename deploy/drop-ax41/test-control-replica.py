"""Exercise the deployed Litestream configuration against loopback Moto S3.

The server runs with the durability barrier on (DROP_REPLICA_SOCKET), and the
test configuration stretches Litestream's own sync interval to an hour, so
only the barrier's sync requests upload the commits that the restore checks.

Run after make build with moto[server], aiosmtpd and Litestream 0.5.18 on PATH.
"""
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import time

import boto3
from moto.server import ThreadedMotoServer


REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "tests"))
from drop_e2e import Server
from e2e import InvitedUser, hosted_mailbox, hosted_request, isolated_env


def accounts(database):
    with sqlite3.connect(f"file:{database}?mode=ro", uri=True) as db:
        return db.execute("""SELECT u.id, u.email, a.balance FROM users u
            JOIN drop_credit_accounts a ON a.owner=u.id ORDER BY u.email""").fetchall()


def exercise(root, endpoint):
    home = root / "home"
    home.mkdir()
    project = root / "source"
    project.mkdir()
    env = isolated_env(home)
    socket = root / "control.sock"
    env.update(DROP_OWNER_EMAIL="owner@example.test", DROP_SMTP_FROM="login@example.test",
               DROP_REPLICA_SOCKET=str(socket), DROP_REPLICA_TIMEOUT="10s")
    mailbox = hosted_mailbox(project, env)
    drop = Server(REPO / "bin/drop", project, env)
    try:
        drop.start(init=True)
        drop.owner("invite", "create", "invitee@example.test", "--role", "user")
        user = InvitedUser(drop.port, project)
        live, = (home / "cache").glob("pocketcontext-drop/*/live/data.db")
        replicate(root, endpoint, live, user, drop, socket)
    finally:
        drop.stop()
        mailbox.stop()


def barrier_refused(drop, *args):
    """An operation that waits for the replica fails, retriably, without it."""
    result = drop.owner(*args, expect=1)
    assert "replica_unavailable" in result.stdout + result.stderr, result


def replicate(root, endpoint, live, user, drop, socket):
    project = root / "empty-project"
    project.mkdir()
    # Before Litestream runs, the barrier refuses and nothing leaves.
    barrier_refused(drop, "node", "create", "early-node", "--host-id", "early-host")
    env = dict(os.environ, DROP_CONTROL_LIVE_DB=str(live),
               DROP_CONTROL_REPLICA_URL="s3://control-replica/control",
               DROP_REPLICA_SOCKET=str(socket), AWS_REGION="us-east-1",
               AWS_ACCESS_KEY_ID="test", AWS_SECRET_ACCESS_KEY="test",
               AWS_SESSION_TOKEN="", AWS_EC2_METADATA_DISABLED="true")
    client = boto3.client("s3", endpoint_url=endpoint, region_name="us-east-1",
                          aws_access_key_id="test", aws_secret_access_key="test")
    client.create_bucket(Bucket="control-replica")
    source = Path(__file__).with_name("control-litestream.yml").read_text()
    config = root / "test.yml"
    assert "sync-interval: 1s" in source
    source = source.replace("sync-interval: 1s", "sync-interval: 1h")
    config.write_text(source + f"      endpoint: {endpoint}\n      force-path-style: true\n")
    process = subprocess.Popen(["litestream", "replicate", "-config", config], env=env)
    try:
        for _ in range(100):
            if process.poll() is not None:
                raise RuntimeError("replication exited before opening its socket")
            if socket.exists():
                break
            time.sleep(.1)
        status, _ = hosted_request(user.port, "POST", "/api/drop/op",
            {"op": "credits.buy", "input": {}, "idempotency_key": "replica-test-pack"},
            headers={"Authorization": user.token})
        assert status == 200, status
        expected = accounts(live)
        # Admins hold no credit account (migration 1820002840): only the invitee's.
        assert any(row[1] == "invitee@example.test" and row[2] > 0 for row in expected), expected
        # node.create answers only once the replica holds the node: no
        # explicit litestream sync follows.
        created = drop.owner("node", "create", "barrier-node", "--host-id", "barrier-host")
        assert created["node"]["name"] == "barrier-node", created
    finally:
        process.terminate()
        process.wait(timeout=30)
    barrier_refused(drop, "node", "rotate-secret", "barrier-node")
    restored = project / "drop.db"
    subprocess.run(["litestream", "restore", "-config", config, "-o", restored, live],
                   env=env, check=True, timeout=60)
    with sqlite3.connect(f"file:{restored}?mode=ro", uri=True) as db:
        assert db.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
    assert accounts(restored) == expected
    with sqlite3.connect(f"file:{restored}?mode=ro", uri=True) as db:
        names = [row[0] for row in db.execute("SELECT name FROM nodes ORDER BY name")]
    # The refused early node was committed locally and replicated later: a
    # failed wait answers an error but never rolls back.
    assert names == ["barrier-node", "early-node"], names


if __name__ == "__main__":
    server = ThreadedMotoServer(ip_address="127.0.0.1", port=0, verbose=False)
    server.start()
    try:
        with tempfile.TemporaryDirectory() as directory:
            host, port = server.get_host_and_port()
            exercise(Path(directory), f"http://{host}:{port}")
    finally:
        server.stop()
