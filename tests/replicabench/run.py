"""Build main.go with Drop's build tags. Run: python run.py /path/to/binary
Requires boto3, moto[server], requests, and litestream 0.5.18 on PATH.
Prints one JSON result per trial. All storage and network traffic are local.
"""
import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
import json
import logging
import math
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import threading
import time

import boto3
from moto.server import create_backend_app
import requests
from werkzeug.serving import make_server


def stop(proc):
    if proc.poll() is None:
        proc.kill()
    proc.wait()


def run(binary, interval, grouped, clients, rounds):
    puts = Counter()
    lock = threading.Lock()
    backend = create_backend_app("s3")

    def meter(env, start):
        def respond(status, headers, exc_info=None):
            if env["REQUEST_METHOD"] == "PUT" and status.startswith("2"):
                with lock:
                    puts[env["PATH_INFO"]] += 1
            return start(status, headers, exc_info)
        return backend(env, respond)

    with tempfile.TemporaryDirectory() as tmp, ExitStack() as cleanup:
        root = Path(tmp)
        server = make_server("127.0.0.1", 0, meter, threaded=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        cleanup.callback(server.server_close)
        cleanup.callback(server.shutdown)
        endpoint = f"http://127.0.0.1:{server.server_port}"
        s3 = boto3.client("s3", endpoint_url=endpoint, region_name="us-east-1",
                          aws_access_key_id="test", aws_secret_access_key="test")
        bucket = f"bench-{interval}-{int(grouped)}-{clients}"
        s3.create_bucket(Bucket=bucket)
        live, sock = root/"data.db", root/"sock"
        writer = subprocess.Popen([binary, "-db", live, "-socket", str(sock) if grouped else ""],
                                  stdout=subprocess.PIPE, text=True)
        cleanup.callback(stop, writer)
        addr = writer.stdout.readline().strip()
        assert addr.startswith("127.0.0.1:")
        env = dict(os.environ, DROP_CONTROL_LIVE_DB=str(live), DROP_REPLICA_SOCKET=str(sock),
                   DROP_CONTROL_REPLICA_URL=f"s3://{bucket}/db", AWS_REGION="us-east-1",
                   AWS_ACCESS_KEY_ID="test", AWS_SECRET_ACCESS_KEY="test", AWS_SESSION_TOKEN="",
                   AWS_EC2_METADATA_DISABLED="true")
        template = Path(__file__).resolve().parents[2]/"deploy/drop-ax41/control-litestream.yml"
        config = root/"ls.yml"
        config.write_text(template.read_text().replace("sync-interval: 1s", f"sync-interval: {interval}s")
                          + f"      endpoint: {endpoint}\n      force-path-style: true\n")
        ls = subprocess.Popen(["litestream", "replicate", "-config", config], env=env,
                              stdout=subprocess.DEVNULL)
        cleanup.callback(stop, ls)
        for _ in range(150):
            if sock.exists():
                init = subprocess.run(["litestream", "sync", "-wait", "-socket", sock, live],
                                      capture_output=True)
                if init.returncode == 0:
                    break
            time.sleep(.1)
        else:
            raise RuntimeError("Litestream did not initialize")
        with lock:
            puts.clear()

        def write(key):
            begin = time.monotonic()
            res = requests.post(f"http://{addr}/", params={"id": key}, timeout=5)
            res.raise_for_status()
            assert res.text == key
            return key, (time.monotonic()-begin)*1000, "X-Replica-Unconfirmed" in res.headers

        samples = []
        with ThreadPoolExecutor(clients) as pool:
            begin = time.monotonic()
            for batch in range(rounds):
                time.sleep(max(0, begin + batch*1.15 - time.monotonic()))
                samples.extend(pool.map(write, [f"{batch}-{i}" for i in range(clients)]))
            # Cut immediately after the final acknowledgement; no drain or final sync.
            stop(ls)
            stop(writer)
        restored = root/"restore.db"
        subprocess.run(["litestream", "restore", "-config", config, "-o", restored, live],
                       env=env, check=True, stdout=subprocess.DEVNULL)
        with sqlite3.connect(restored) as db:
            assert db.execute("pragma integrity_check").fetchone() == ("ok",)
            recovered = {row[0] for row in db.execute("select id from writes")}
        ack = {x[0] for x in samples}
        confirmed = {x[0] for x in samples if grouped and not x[2]}
        latency = sorted(x[1] for x in samples)
        def percentile(q):
            return round(latency[math.ceil(q*len(latency))-1], 2)
        return dict(interval=interval, grouped=grouped, clients=clients, acks=len(ack),
                    p50_ms=percentile(.5), p95_ms=percentile(.95), puts=sum(puts.values()),
                    restored=len(ack & recovered), unconfirmed=sum(x[2] for x in samples),
                    missing_confirmed=len(confirmed-recovered))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("binary")
    parser.add_argument("--rounds", type=int, default=32)
    args = parser.parse_args()
    logging.getLogger("werkzeug").setLevel(logging.ERROR)
    for n in (1, 10, 50):
        for interval, grouped in ((1, False), (1, True), (30, True)):
            result = run(args.binary, interval, grouped, n, args.rounds)
            print(json.dumps(result), flush=True)
            if grouped and (result["unconfirmed"] or result["missing_confirmed"]):
                raise SystemExit("healthy socket confirmation check failed")
