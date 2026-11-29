# /// script
# requires-python = ">=3.11"
# dependencies = ["boto3==1.44.13", "pyarrow==21.0.0"]
# ///
"""Exercise manifest discovery, the Drop boundary and local comparisons without AWS."""
import copy
import datetime as dt
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import sqlite3
import sys
from types import SimpleNamespace
import unittest

import usage_export_parquet as fixture

scripts = Path(__file__).resolve().parents[1] / "scripts"
sys.path.insert(0, str(scripts))
spec = importlib.util.spec_from_file_location("import_worker", scripts / "daily_report_import.py")
worker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(worker)


class Bucket:
    def __init__(self):
        self.data = {}
        self.stamp = dt.datetime(2026, 11, 21, tzinfo=worker.UTC)
        self.reads = 0

    def put(self, key, data):
        if isinstance(data, dict):
            data = worker.encoded(data)
        self.data[key] = (data, self.stamp, hashlib.sha256(data).hexdigest())

    def get_paginator(self, name):
        assert name == "list_objects_v2"
        return self

    def paginate(self, Bucket, Prefix):
        for k, (_, modified, etag) in self.data.items():
            if k.startswith(Prefix):
                yield {"Contents": [{"Key": k, "LastModified": modified, "ETag": etag}]}

    def get_object(self, Bucket, Key, IfMatch=None):
        data, _, etag = self.data[Key]
        if IfMatch and IfMatch != etag:
            raise ValueError("Precondition failed")
        self.reads += 1
        return {"Body": io.BytesIO(data), "ContentLength": len(data)}


class DailyImport(unittest.TestCase):
    def setUp(self):
        parquet = fixture.ParquetProjection()
        parquet.setUp()
        self.addCleanup(parquet.doCleanups)
        f = parquet.args
        self.args = SimpleNamespace(account=f.account, bucket=f.bucket, region=f.region,
                                    lens_config=f.lens_config, lens_prefix="reports/", cur_prefix="reports/",
                                    lens_bucket=fixture.DEST, cur_bucket=fixture.DEST, cur_export_name="fixture",
                                    cur_export_arn=f.cur_export_arn, first_day=f.day, state_dir=f.root / "state",
                                    evidence_db=f.root / "local.db")
        self.lens, self.cur = Bucket(), Bucket()
        for label in ("lens", "expanded"):
            m = json.loads(getattr(f, label).read_bytes())
            k = m["reportFiles"][0]["key"]
            self.lens.put(k, (f.root / fixture.DEST / k).read_bytes())
            key = k.replace("/reports/dt=", "/manifests/dt=").rsplit("/", 1)[0] + "/manifest.json"
            self.lens.put(key, m)
        self.cur_manifest = json.loads(f.cur.read_bytes())
        self.cur_key = "reports/fixture/metadata/BILLING_PERIOD=2026-11/fixture-Manifest.json"
        self.part = "reports/fixture/data/BILLING_PERIOD=2026-11/20261121-fixture/fixture-1.snappy.parquet"
        self.cur_manifest["dataFiles"] = [f"s3://{fixture.DEST}/{self.part}"]
        self.cur.put(self.part, (f.root / fixture.DEST / "cur/part.snappy.parquet").read_bytes())
        self.cur.put(self.cur_key, self.cur_manifest)
        self.db = sqlite3.connect(self.args.evidence_db)
        self.addCleanup(self.db.close)
        self.db.executescript("""
            CREATE TABLE drop_daily_exports(bucket, day, lens_revision, cur_revision, UNIQUE(bucket,day));
            CREATE TABLE apps(id, nib_app_id, archived, deleting);
            CREATE TABLE app_usage_hourly(id, app, hour, source, bytes_in, bytes_out);""")
        self.db.execute("INSERT INTO apps VALUES ('small', ?, 0, 0)", (fixture.SMALL,))
        self.db.executemany("INSERT INTO app_usage_hourly VALUES (1, 'small', ?, 's3log', ?, ?)",
                            [(fixture.DAY + "T00:00:00Z", 2, 1), ("2026-11-21T00:00:00Z", 100, 100)])
        self.db.commit()
        self.payloads = []

    def cli(self, cmd, payload):
        self.assertEqual(cmd[:4], ["op", "usage.import_daily", "-", "--idempotency-key"])
        self.assertEqual(cmd[4], hashlib.sha256(payload).hexdigest())
        self.payloads.append(payload)
        d = json.loads(payload)
        self.db.execute("INSERT OR REPLACE INTO drop_daily_exports VALUES (?, ?, ?, ?)",
                        (d["bucket"], d["day"], d["lens_revision"], d["cur_revision"]))
        self.db.commit()
        return {"bucket": d["bucket"], "day": d["day"]}

    def invoke(self, cli=None, today="2026-11-21"):
        return worker.run(self.args, self.lens, self.cur, today, cli or self.cli)

    def receipt(self):
        return json.loads((self.args.state_dir / (fixture.DAY + ".json")).read_bytes())

    def test_import_replay_correction_and_restored_database(self):
        self.assertEqual(self.invoke(), 0)
        first = self.receipt()
        self.assertEqual(first["sample"]["comparison"], "observed_bytes_match")
        self.assertEqual(first["sample"]["egress_nanousd"], 20_000_000)
        self.assertEqual(first["sample"]["drop_access_logs"]["hours"], 1)
        self.assertEqual(first["status"], "sponsored_pending_review")
        self.assertEqual(set(first["manifest_sha256"]), {"lens", "expanded", "cur"})
        reads = (self.lens.reads, self.cur.reads)
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(reads, (self.lens.reads, self.cur.reads))
        self.assertEqual(len(self.payloads), 1)
        self.db.execute("DELETE FROM drop_daily_exports")
        self.db.commit()
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.payloads[0], self.payloads[1])
        corrected = dict(self.cur_manifest, executionId="corrected",
                         dataFiles=[self.cur_manifest["dataFiles"][0].replace("21-fixture/", "21-corrected/")])
        self.cur.put(self.part.replace("21-fixture/", "21-corrected/"), self.cur.data[self.part][0])
        self.cur.put(self.cur_key, corrected)
        self.assertEqual(self.invoke(), 0)
        corrected = self.receipt()
        self.assertGreater(corrected["projection"]["cur_revision"], first["projection"]["cur_revision"])
        self.assertEqual(corrected["projection"]["lens_revision"], first["projection"]["lens_revision"])

    def test_crash_after_commit_retries_the_same_request(self):
        def lost_response(cmd, payload):
            self.cli(cmd, payload)
            raise TimeoutError("lost response")
        self.assertEqual(self.invoke(lost_response), 1)
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.payloads[0], self.payloads[1])

    def test_partial_or_cross_bucket_delivery_cannot_replace_evidence(self):
        self.assertEqual(self.invoke(), 0)
        receipt = self.receipt()
        broken = copy.deepcopy(self.cur_manifest)
        broken["additionalInfo"]["rowCount"] += 1
        self.cur.put(self.cur_key, broken)
        self.assertEqual(self.invoke(), 1)
        self.assertEqual(self.receipt(), receipt)
        broken["dataFiles"] = ["s3://another-bucket/" + self.part]
        self.cur.put(self.cur_key, broken)
        self.assertEqual(self.invoke(), 1)
        self.assertEqual(len(self.payloads), 1)

    def test_partial_lens_and_premature_cur_are_pending(self):
        self.assertEqual(self.invoke(today=fixture.DAY), 0)
        self.cur.stamp -= dt.timedelta(days=1)
        self.cur.put(self.cur_key, self.cur_manifest)
        self.assertEqual(self.invoke(), 0)
        self.cur.stamp += dt.timedelta(days=1)
        self.cur.put(self.cur_key, self.cur_manifest)
        self.lens.data = {k: v for k, v in self.lens.data.items() if "ExpandedPrefixes" not in k}
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.payloads, [])

    def test_active_app_with_missing_or_divergent_counters_stays_sponsored(self):
        self.db.execute("UPDATE app_usage_hourly SET bytes_out=17")
        self.db.commit()
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.receipt()["sample"]["comparison"], "observed_bytes_differ")
        self.db.execute("DELETE FROM app_usage_hourly")
        self.db.commit()
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.receipt()["sample"]["comparison"], "no_access_log_hours")
        self.db.execute("UPDATE apps SET archived=1")
        self.db.commit()
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.receipt()["sample"]["comparison"], "no_active_app_with_nonzero_covered_traffic")


if __name__ == "__main__":
    unittest.main()
