# SQLite replica benchmark

From the Drop repository root, with Litestream 0.5.18 on PATH and a Python environment containing boto3, moto[server] and requests, run:

```sh
go build -tags "$(cat build-tags.txt)" -o /tmp/drop-replicabench ./tests/replicabench
mkdir -p "$HOME/.cache/drop-replicabench"
TMPDIR="$HOME/.cache/drop-replicabench" python tests/replicabench/run.py /tmp/drop-replicabench
```

Choose a disk-backed temporary directory for SQLite. Moto stores its objects in the test process. Each of the nine trials starts a new Go writer, Litestream process and loopback S3 endpoint. A setup sync seeds an empty table before measurement. The client sends 32 bursts spaced 1.15 seconds apart, with 1, 10 or 50 unique inserts per burst. Each burst waits for its responses before the next one starts. Each insert commits independently on a single SQLite writer connection.

The baseline replies on local commit. The grouped writer detaches pending acknowledgements once a second, calls Drop's Litestream socket client, then releases that group. Later commits wait for another group. A two-second timeout still returns success with an unconfirmed header counted by the client. This healthy-path benchmark has no outage circuit breaker.

Results are JSON lines. Latencies are nearest-rank percentiles of client-observed HTTP round trips. PUTs count successful HTTP PUT requests at the S3 endpoint after setup. The runner kills Litestream and the writer immediately after the last burst returns and restores from the replica to a new database. It checks SQLite integrity and compares restored IDs against client acknowledgements. Baseline writes have no socket confirmation. A grouped run with any unconfirmed acknowledgements or missing confirmed IDs fails the healthy-path check.

The captured results-local.jsonl run used Go 1.27.3 on Linux/amd64, ext4, Litestream 0.5.18 and Moto 5.1.17. Each trial ran once for about 36 seconds, covering one 30-second periodic interval. The PUT counts include any Litestream object types written during that window. The run exercises burst traffic and healthy loopback storage.
