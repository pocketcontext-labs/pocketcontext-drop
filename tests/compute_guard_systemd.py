"""Exercise funded process admission and exhaustion on a disposable systemd runner."""
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time


def main():
    if os.geteuid() or os.environ.get("GITHUB_ACTIONS") != "true" or os.environ.get("RUNNER_ENVIRONMENT") != "github-hosted":
        raise SystemExit("requires a disposable GitHub-hosted runner and root")
    guard = [str(Path(sys.argv[1]).resolve()), "agent", "compute-guard"]
    with tempfile.TemporaryDirectory() as tmp:
        env = dict(os.environ, DROP_AGENT_STATE_DIR=tmp)
        epoch = subprocess.check_output([*guard, "init"], env=env, text=True).strip()
        env["DROP_COMPUTE_GUARD_EPOCH"] = epoch
        app = "d-abc123abc123abc"
        deployment = app + "-dep-1"
        command = [*guard, "exec", app, deployment]
        subprocess.run([*command, "/usr/bin/true"], env=env, check=True, timeout=10)
        seconds_left = 86400 - time.time() % 86400
        if seconds_left < 15:
            time.sleep(seconds_left + 0.1)
        starts = int(time.time()) // 86400 * 86400
        body = json.dumps(dict(app=app, deployment=deployment, epoch=epoch, computeUnits=1))
        with sqlite3.connect(Path(tmp) / "offline-grants.db") as db:
            db.execute("INSERT INTO compute_enrollments VALUES(?,?)", (app, deployment))
            db.execute("INSERT INTO grants(id,body,starts,ends,compute,s3) VALUES(?,?,?,?,1389,0)",
                       ("a" * 32, body, starts, starts + 86400))
        marker = Path(tmp) / "started"
        launch = [*command, "/bin/sh", "-c", 'touch "$1" && exec /usr/bin/sleep 60', "guard-test", str(marker)]
        process = subprocess.run(launch, env=env, timeout=15)
        if process.returncode != -signal.SIGKILL or not marker.exists():
            raise AssertionError(f"funded process failed to start or outlived watchdog: {process.returncode}")
        marker.unlink()
        refused = subprocess.run(launch, env=env, timeout=10)
        if refused.returncode == 0 or marker.exists():
            raise AssertionError("unfunded VMM entered its executable")
        with sqlite3.connect(Path(tmp) / "offline-grants.db") as db:
            assert db.execute("SELECT compute_spent FROM grants").fetchone() == (1389,)


if __name__ == "__main__":
    main()
