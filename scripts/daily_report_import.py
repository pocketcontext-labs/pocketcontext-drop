# /// script
# requires-python = ">=3.11"
# dependencies = ["boto3==1.44.13", "pyarrow==21.0.0"]
# ///
"""Import provider evidence and record a sponsored comparison for each closed UTC day."""
import argparse
import datetime as dt
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
from contextlib import closing
import subprocess
import sys
import tempfile
from types import SimpleNamespace
from urllib.parse import urlsplit

import boto3

from usage_export import APP_PREFIX, local_object, project


UTC = dt.timezone.utc
LENS_TYPES = {"lens": "StorageLens", "expanded": "StorageLensExpandedPrefixes"}


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def save(path, value):
    tmp = path.with_suffix(".tmp")
    with tmp.open("wb") as out:
        out.write(encoded(value))
        out.flush()
        os.fsync(out.fileno())
    tmp.replace(path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def objects(client, bucket, prefix):
    for page in client.get_paginator("list_objects_v2").paginate(Bucket=bucket, Prefix=prefix):
        for item in page.get("Contents", []):
            yield dict(bucket=bucket, key=item["Key"], etag=item["ETag"],
                       modified=item["LastModified"].astimezone(UTC).isoformat())


def base(prefix, suffix):
    return prefix.strip("/") + "/" + suffix if prefix.strip("/") else suffix


def discover(args, lens_client, cur_client, today):
    days = {}
    for label, kind in LENS_TYPES.items():
        prefix = base(args.lens_prefix, f"{kind}/{args.account}/{args.lens_config}/V_1/manifests/")
        for obj in objects(lens_client, args.lens_bucket, prefix):
            match = re.fullmatch(r"dt=(\d{4}-\d{2}-\d{2})/manifest\.json", obj["key"][len(prefix):])
            if match and args.first_day <= match[1] < today:
                dt.date.fromisoformat(match[1])
                days.setdefault(match[1], {})[label] = obj
    months = {}
    prefix = base(args.cur_prefix, args.cur_export_name + "/metadata/")
    for obj in objects(cur_client, args.cur_bucket, prefix):
        match = re.fullmatch(r"BILLING_PERIOD=(\d{4}-\d{2})/(?:"
                             + re.escape(args.cur_export_name + "-") + r")?Manifest\.json",
                             obj["key"][len(prefix):])
        if match:
            if match[1] in months:
                raise ValueError("Ambiguous current CUR manifest for " + match[1])
            months[match[1]] = obj
    for day, src in days.items():
        cur = months.get(day[:7])
        if cur and cur["modified"][:10] > day:
            src["cur"] = cur
    return days


def fetch_manifest(client, obj):
    response = client.get_object(Bucket=obj["bucket"], Key=obj["key"], IfMatch=obj["etag"])
    with response["Body"] as body:
        return json.loads(body.read())


def materialize(args, client, obj, label, day, root):
    bucket = obj["bucket"]
    path = local_object(root, bucket, obj["key"])
    if path.exists():  # current monthly CUR is shared by several days within this run
        return path
    manifest = fetch_manifest(client, obj)
    if label == "cur":
        if manifest["exportArn"] != args.cur_export_arn:
            raise ValueError("Unexpected CUR export")
        prefix = base(args.cur_prefix, f"{args.cur_export_name}/data/BILLING_PERIOD={day[:7]}/")
        keys = []
        for uri in manifest["dataFiles"]:
            loc = urlsplit(uri)
            key = loc.path.removeprefix("/")
            parts = key.removeprefix(prefix).split("/")
            if (loc.scheme != "s3" or loc.netloc != bucket or loc.query or loc.fragment
                    or not key.startswith(prefix) or len(parts) != 2
                    or not manifest["executionId"] or not parts[0].endswith("-" + manifest["executionId"])
                    or not parts[1].endswith(".parquet")):
                raise ValueError("Expected versioned Parquet parts from the configured CUR execution")
            keys.append(key)
    else:
        if manifest["destinationBucket"].removeprefix("arn:aws:s3:::") != bucket:
            raise ValueError("Unexpected Lens destination bucket")
        prefix = base(args.lens_prefix, f"{LENS_TYPES[label]}/{args.account}/{args.lens_config}/V_1/reports/dt={day}/")
        keys = [part["key"] for part in manifest["reportFiles"]]
        if any(not key.startswith(prefix) for key in keys):
            raise ValueError("Unexpected Lens report key")
    if not keys or len(keys) != len(set(keys)):
        raise ValueError("Missing or repeated report parts")
    for key in keys:
        dest = local_object(root, bucket, key)
        dest.parent.mkdir(parents=True, exist_ok=True)
        response = client.get_object(Bucket=bucket, Key=key)
        with response["Body"] as body, dest.open("wb") as out:
            shutil.copyfileobj(body, out)
        if dest.stat().st_size != response["ContentLength"]:
            raise ValueError("Incomplete report download")
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(encoded(manifest))
    return path


def revision(labels, sources, old, field):
    if old and all(sources[k] == old["sources"][k] for k in labels):
        return old["projection"][field]
    if old and any(sources[k]["modified"] < old["sources"][k]["modified"] for k in labels):
        raise ValueError("A source manifest predates the previous import")
    # S3 timestamps have second precision. Retain room for same-second corrections.
    stamp = max(int(dt.datetime.fromisoformat(sources[k]["modified"]).timestamp()) for k in labels)
    return max(stamp * 1000, old["projection"][field] + 1 if old else 1)


def drop_cli(args, command, data):
    proc = subprocess.run([args.drop, "--db", args.db, *command], input=data, capture_output=True, timeout=120)
    if proc.returncode:
        raise RuntimeError(f"Drop {command[0]} failed ({proc.returncode}): "
                           + proc.stderr.decode(errors="replace")[:500])
    return json.loads(proc.stdout)


def sample(bundle, database):
    costs = {r["prefix"]: r for r in bundle["cur"]}
    choices = sorted((r for r in bundle["lens"] if r["prefix"] in costs and r["uploaded"] + r["downloaded"]),
                     key=lambda r: (r["uploaded"] + r["downloaded"], r["prefix"]))
    day = dt.date.fromisoformat(bundle["day"])
    for traffic in choices:
        prefix = traffic["prefix"]
        if not APP_PREFIX.fullmatch(prefix):
            raise ValueError("Unexpected app prefix")
        rows = database.execute("""SELECT a.id AS app, COUNT(h.id) AS hours,
                   SUM(h.bytes_in) AS bytes_in, SUM(h.bytes_out) AS bytes_out
            FROM apps a LEFT JOIN app_usage_hourly h ON h.app = a.id AND h.source = 's3log'
              AND h.hour >= ? AND h.hour < ?
            WHERE a.nib_app_id = ? AND a.archived = 0 AND a.deleting = 0 GROUP BY a.id""",
            (f"{day}T00:00:00Z", f"{day + dt.timedelta(days=1)}T00:00:00Z", prefix)).fetchall()
        if len(rows) > 1:
            raise ValueError("Ambiguous Drop usage comparison")
        if not rows:
            continue
        local = dict(rows[0])
        downloaded = bundle["bucket_downloaded"]
        egress = bundle["eligible_egress_nanousd"] * traffic["downloaded"] // downloaded if downloaded else 0
        comparison = "no_access_log_hours"
        if local["hours"]:
            matches = (traffic["uploaded"], traffic["downloaded"]) == (local["bytes_in"], local["bytes_out"])
            comparison = "observed_bytes_match" if matches else "observed_bytes_differ"
        return dict(comparison=comparison, activity=traffic, cost=costs[prefix], egress_nanousd=egress,
                    drop_access_logs=local)
    return {"comparison": "no_active_app_with_nonzero_covered_traffic"}


def process_day(args, clients, day, sources, root, cli, database):
    path = args.state_dir / (day + ".json")
    old = json.loads(path.read_bytes()) if path.exists() else None
    if old and old["sources"] == sources:
        bundle = old["projection"]
        if bundle["bucket"] != args.bucket:
            raise ValueError("State belongs to a different replica bucket")
        identities = old["manifest_sha256"]
        execution = old["cur_execution"]
    else:
        paths = {k: materialize(args, clients[k], src, k, day, root) for k, src in sources.items()}
        identities = {k: hashlib.sha256(path.read_bytes()).hexdigest() for k, path in paths.items()}
        execution = json.loads(paths["cur"].read_bytes())["executionId"]
        lens_rev = revision(("lens", "expanded"), sources, old, "lens_revision")
        cur_rev = revision(("cur",), sources, old, "cur_revision")
        bundle = project(SimpleNamespace(**vars(args), root=root, day=day, **paths,
                                         cur_revision=cur_rev, lens_revision=lens_rev))
    payload = encoded(bundle)
    key = hashlib.sha256(payload).hexdigest()
    header = database.execute("SELECT lens_revision,cur_revision FROM drop_daily_exports WHERE bucket=? AND day=?",
                              (args.bucket, day)).fetchone()
    committed = (old and key == old["projection_sha256"] and header and
                 tuple(header) == (bundle["lens_revision"], bundle["cur_revision"]))
    result = old["drop"] if committed else cli(["op", "usage.import_daily", "-", "--idempotency-key", key], payload)
    if result["bucket"] != args.bucket or result["day"] != day:
        raise ValueError("Drop import acknowledgement does not match the report")
    try:
        comparison = sample(bundle, database)
    except Exception as exc:
        comparison = {"comparison": "drop_read_failed", "error": str(exc)}
    receipt = dict(day=day, status="sponsored_pending_review", sources=sources, manifest_sha256=identities,
                   cur_execution=execution, projection=bundle, projection_sha256=key, drop=result,
                   sample=comparison)
    save(path, receipt)
    if comparison["comparison"] == "drop_read_failed":
        raise RuntimeError(comparison["error"])
    return comparison["comparison"]


def run(args, lens, cur, today, cli):
    args.state_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    with (args.state_dir / "import.lock").open("a") as lock, tempfile.TemporaryDirectory(dir=args.state_dir) as tmp:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with closing(sqlite3.connect(args.evidence_db.resolve().as_uri() + "?mode=ro", uri=True)) as db:
            db.row_factory = sqlite3.Row
            return process_days(args, lens, cur, today, cli, Path(tmp), db)


def process_days(args, lens, cur, today, cli, root, database):
    days = discover(args, lens, cur, today)
    failed = False
    if not days:
        print("Waiting for the first closed UTC day with Lens reports")
    date = dt.date.fromisoformat(args.first_day)
    while date.isoformat() < today:
        day = date.isoformat()
        date += dt.timedelta(days=1)
        sources = days.get(day, {})
        if sources.keys() != {"lens", "expanded", "cur"}:
            print(day, "waiting for", ", ".join(sorted({"lens", "expanded", "cur"} - sources.keys())))
            if (args.state_dir / (day + ".json")).exists():
                failed = True
            continue
        try:
            result = process_day(args, {"cur": cur, "lens": lens, "expanded": lens}, day, sources, root, cli, database)
            print(day, result)
        except Exception as exc:
            print(day, str(exc), file=sys.stderr)
            failed = True
    return int(failed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--evidence-db", type=Path, required=True, help="Live control SQLite database, opened read-only")
    parser.add_argument("--state-dir", type=Path, required=True)
    for field in ("first-day", "region", "account", "bucket", "lens-config", "lens-bucket",
                  "cur-bucket", "cur-export-arn", "db", "drop"):
        parser.add_argument("--" + field, required=True)
    for source in ("lens", "cur"):
        parser.add_argument("--" + source + "-profile")
        parser.add_argument("--" + source + "-prefix", default="reports/")
    parser.add_argument("--cur-export-name")
    args = parser.parse_args()
    if dt.date.fromisoformat(args.first_day).isoformat() != args.first_day:
        parser.error("first-day must be a canonical UTC date")
    if not args.cur_export_name:
        name = args.cur_export_arn.rsplit("/", 1)[-1]
        args.cur_export_name = re.sub(r"-[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$", "", name)
    def client(profile):
        return boto3.Session(profile_name=profile, region_name=args.region).client("s3")
    return run(args, client(args.lens_profile), client(args.cur_profile), dt.datetime.now(UTC).date().isoformat(),
               lambda cmd, data: drop_cli(args, cmd, data))


if __name__ == "__main__":
    sys.exit(main())
