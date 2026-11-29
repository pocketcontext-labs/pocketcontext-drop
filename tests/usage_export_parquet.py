# /// script
# requires-python = ">=3.11"
# dependencies = ["pyarrow==21.0.0"]
# ///
"""Exercise the daily projector on synthetic native, Snappy-compressed Parquet parts."""
import datetime as dt
import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

import pyarrow as pa
import pyarrow.parquet as pq


spec = importlib.util.spec_from_file_location("usage_export", Path(__file__).parents[1] / "scripts/usage_export.py")
projector = importlib.util.module_from_spec(spec)
spec.loader.exec_module(projector)

SMALL = "d-0123456789abcde"
LARGE = "d-abcdefghijklmno"
ACCOUNT = "111122223333"
REGION = "eu-north-1"
DAY = "2026-11-20"
BUCKET = "replica-fixture"
DEST = "report-fixture"
CONFIG = "replica-usage"
EXPORT = "arn:aws:bcm-data-exports:us-east-1:999999999999:export/fixture"


class ParquetProjection(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.args = SimpleNamespace(root=root, account=ACCOUNT, region=REGION, bucket=BUCKET, day=DAY,
                                    lens_config=CONFIG, cur_export_arn=EXPORT, lens_revision=1, cur_revision=2,
                                    lens=root / "lens.json", expanded=root / "expanded.json", cur=root / "cur.json")
        self.lens(False, [("", "BytesDownloaded", 20)])
        self.lens(True, [(SMALL, "BytesDownloaded", 1), (SMALL, "BytesUploaded", 2),
                         (LARGE, "BytesDownloaded", 15), (LARGE, "BytesUploaded", 20),
                         ("d-ccccccccccccccc", "BytesDownloaded", 1)])
        self.cur()

    def lens(self, expanded, metrics):
        kind = "StorageLensExpandedPrefixes" if expanded else "StorageLens"
        key = f"reports/{kind}/{ACCOUNT}/{CONFIG}/V_1/reports/dt={DAY}/fixture.par"
        path = self.args.root / DEST / key
        path.parent.mkdir(parents=True, exist_ok=True)
        rows = [dict(version_number="1.0", configuration_id=CONFIG, report_date=DAY,
                     aws_account_number=ACCOUNT, aws_region=REGION, storage_class="ALL",
                     record_type="PREFIX" if expanded else "BUCKET",
                     record_value=prefix + "%2F" if expanded else BUCKET,
                     bucket_name=BUCKET, metric_name=name, metric_value=amount)
                for prefix, name, amount in metrics]
        pq.write_table(pa.Table.from_pylist(rows), path, compression="snappy")
        part = dict(key=key, size=path.stat().st_size, md5Checksum=hashlib.md5(path.read_bytes()).hexdigest())
        manifest = dict(sourceAccountId=ACCOUNT, configId=CONFIG, destinationBucket="arn:aws:s3:::" + DEST,
                        reportDate=DAY, reportFormat="Parquet", reportVersion="V_1", reportFiles=[part])
        (self.args.expanded if expanded else self.args.lens).write_text(json.dumps(manifest))

    def cur(self, include_small=True, rounding=False):
        arn = f"arn:aws:s3:{REGION}:{ACCOUNT}:prefix/{BUCKET}/"
        def row(resource, usage, cost, split=False):
            return dict(line_item_line_item_type="Usage", line_item_usage_account_id=ACCOUNT,
                        line_item_usage_start_date=dt.datetime.fromisoformat(DAY), line_item_product_code="AmazonS3",
                        line_item_operation="S3Prefix" if split else "StandardStorage",
                        line_item_resource_id=resource, line_item_currency_code="USD", line_item_usage_type=usage,
                        split_line_item_parent_resource_id=BUCKET if split else None,
                        split_line_item_split_cost=cost if split else None, line_item_unblended_cost=0.0 if split else cost)
        storage = "EUN1-TimedStorage-ByteHrs"
        requests = "EUN1-Requests-SIA-Tier2"
        rows = [row(BUCKET, storage, 0.8), row(arn + LARGE, storage, 0.6, True),
                row(BUCKET, storage, 0.1, True), row(BUCKET, requests, 0.000001),
                row(arn + LARGE, requests, 0.000001, True), row(BUCKET, "EUN1-DataTransfer-Out-Bytes", 0.4),
                row(BUCKET, "EUN1-S3G-DataTransfer-Out-Bytes", 15), row("other", "EUN1-DataTransfer-Out-Bytes", 10)]
        if include_small:
            rows.append(row(arn + SMALL, storage, 0.1, True))
        if rounding:
            rows = [row(BUCKET, storage, 0.0000000012),
                    row(arn + LARGE, storage, 0.0000000006, True),
                    row(arn + SMALL, storage, 0.0000000006, True)]
        uri = f"s3://{DEST}/cur/part.snappy.parquet"
        path = self.args.root / DEST / "cur/part.snappy.parquet"
        path.parent.mkdir(parents=True, exist_ok=True)
        pq.write_table(pa.Table.from_pylist(rows), path, compression="snappy")
        manifest = dict(executionId="fixture", exportArn=EXPORT, columns=[{"name": k} for k in projector.CUR_COLUMNS],
                        dataFiles=[uri], additionalInfo=dict(rowCount=len(rows)))
        self.args.cur.write_text(json.dumps(manifest))

    def test_explicit_costs_and_bucket_denominator(self):
        bundle = projector.project(self.args)
        self.assertEqual(bundle["bucket_downloaded"], 20)
        self.assertEqual(bundle["eligible_egress_nanousd"], 400_000_000)
        self.assertEqual(len(bundle["lens"]), 2)
        self.assertIn(dict(prefix=SMALL, uploaded=2, downloaded=1), bundle["lens"])
        self.assertIn(dict(prefix=SMALL, storage_nanousd=100_000_000, tier1_nanousd=0, tier2_nanousd=0), bundle["cur"])
        self.assertIn(dict(prefix=LARGE, storage_nanousd=600_000_000, tier1_nanousd=0, tier2_nanousd=1000), bundle["cur"])
        self.assertIn("(unattributed)", [row["prefix"] for row in bundle["cur"]])

    def test_split_rounding_preserves_bucket_total(self):
        self.cur(rounding=True)
        manifest = json.loads(self.args.cur.read_text())
        rows, _ = projector.cur_costs(self.args, manifest)
        self.assertEqual([r["storage_nanousd"] for r in rows], [1, 0])

    def test_missing_charged_prefix(self):
        self.cur(include_small=False)
        with self.assertRaisesRegex(ValueError, "split totals"):
            projector.project(self.args)

    def test_mutated_lens_object(self):
        manifest = json.loads(self.args.lens.read_text())
        (self.args.root / DEST / manifest["reportFiles"][0]["key"]).write_bytes(b"partial")
        with self.assertRaisesRegex(ValueError, "differs from manifest"):
            projector.project(self.args)

    def test_manifest_scope_and_completeness(self):
        manifest = json.loads(self.args.cur.read_text())
        for change in ({"additionalInfo": {"rowCount": 500}}, {"dataFiles": manifest["dataFiles"] * 2},
                       {"exportArn": "wrong"}, {"columns": []}):
            with self.subTest(change=change):
                self.args.cur.write_text(json.dumps(manifest | change))
                with self.assertRaises(ValueError):
                    projector.project(self.args)


if __name__ == "__main__":
    unittest.main()
