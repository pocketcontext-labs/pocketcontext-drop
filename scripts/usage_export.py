# /// script
# requires-python = ">=3.11"
# dependencies = ["pyarrow==21.0.0"]
# ///
"""Project immutable local copies of AWS report deliveries into usage.import_daily."""
import argparse
import datetime as dt
import hashlib
import json
import re
import sys
from collections import defaultdict
from decimal import Decimal, ROUND_HALF_EVEN
from pathlib import Path
from urllib.parse import unquote, urlsplit

import pyarrow.parquet as pq


LENS_COLUMNS = "configuration_id report_date aws_account_number aws_region storage_class record_type record_value bucket_name metric_name metric_value".split()
CUR_COLUMNS = "line_item_line_item_type line_item_usage_account_id line_item_usage_start_date line_item_product_code line_item_operation line_item_resource_id line_item_currency_code line_item_usage_type split_line_item_parent_resource_id split_line_item_split_cost line_item_unblended_cost".split()
APP_PREFIX = re.compile(r"d-[a-z0-9]{15}")


def local_object(root, bucket, key):
    if not re.fullmatch(r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]", bucket) or any(part in ("", ".", "..") for part in key.split("/")):
        raise ValueError("Invalid report object path")
    path = (root / bucket / key).resolve()
    if not key or not path.is_relative_to((root / bucket).resolve()) or not (root / bucket).resolve().is_relative_to(root.resolve()):
        raise ValueError("Invalid report object path")
    return path


def parquet_rows(path, columns):
    report = pq.ParquetFile(path)
    if not set(columns) <= set(report.schema_arrow.names):
        raise ValueError(f"Incomplete report schema in {path.name}")
    for batch in report.iter_batches(columns=columns):
        yield from batch.to_pylist()


def lens_metrics(args, manifest, expanded):
    if manifest["sourceAccountId"] != args.account or manifest["reportDate"] != args.day or manifest["reportFormat"] != "Parquet":
        raise ValueError("Unexpected Lens account, day or report format")
    delivery = "StorageLensExpandedPrefixes" if expanded else "StorageLens"
    source = manifest["destinationBucket"].removeprefix("arn:aws:s3:::")
    metrics = {}
    seen = set()
    for part in manifest["reportFiles"]:
        key = part["key"]
        expected = f'/{delivery}/{args.account}/{manifest["configId"]}/V_1/reports/dt={args.day}/'
        if key in seen or expected not in "/" + key or manifest["reportVersion"] != "V_1":
            raise ValueError("Wrong or repeated Lens delivery part")
        seen.add(key)
        path = local_object(args.root, source, key)
        with path.open("rb") as f:
            checksum = hashlib.file_digest(f, "md5").hexdigest()
        if path.stat().st_size != part["size"] or checksum != part["md5Checksum"]:
            raise ValueError("Lens part differs from manifest")
        for row in parquet_rows(path, LENS_COLUMNS):
            if row["configuration_id"] != manifest["configId"] or row["report_date"] != args.day:
                raise ValueError("Lens part differs from manifest identity")
            if (row["bucket_name"], row["aws_account_number"], row["aws_region"]) != (args.bucket, args.account, args.region):
                continue
            expected_type = "PREFIX" if expanded else "BUCKET"
            metric = row["metric_name"]
            if row["record_type"] != expected_type or metric not in ("BytesDownloaded", "BytesUploaded"):
                continue
            prefix = unquote(row["record_value"]).removesuffix("/") if expanded else ""
            if expanded and not APP_PREFIX.fullmatch(prefix):
                continue
            k = (prefix, metric, row["storage_class"])
            value = row["metric_value"]
            if k in metrics or not isinstance(value, int) or value < 0:
                raise ValueError("Duplicate or invalid Lens metric")
            metrics[k] = value
    if not seen:
        raise ValueError("Missing Lens parts")
    # Prefer an explicit aggregate if present. Otherwise sum disjoint storage classes.
    by_class = defaultdict(dict)
    for (prefix, metric, storage_class), amount in metrics.items():
        by_class[prefix, metric][storage_class] = amount
    return {k: v.get("ALL", sum(v.values())) for k, v in by_class.items()}


def usd(value):
    if value is None:
        raise ValueError("Missing provider cost")
    cost = Decimal(str(value))
    if not cost.is_finite() or cost < 0:
        raise ValueError("Signed adjustments require separate reconciliation")
    return cost


def nanodollars(value):
    return int((value * 10**9).to_integral_value(rounding=ROUND_HALF_EVEN))


def cost_category(usage):
    if re.fullmatch(r"(?:[A-Z]+[0-9]+-)?Requests-(?:[A-Z0-9]+-)?Tier[12]", usage):
        return "tier1_nanousd" if usage.endswith("Tier1") else "tier2_nanousd"
    if re.fullmatch(r"(?:[A-Z0-9]+-)?TimedStorage(?:-[A-Za-z0-9-]+)?", usage):
        return "storage_nanousd"
    return None


def cur_costs(args, manifest):
    costs = defaultdict(lambda: defaultdict(Decimal))
    eligible_egress = Decimal(0)
    prefix_arn = f"arn:aws:s3:{args.region}:{args.account}:prefix/{args.bucket}/"
    if args.cur_export_arn != manifest["exportArn"]:
        raise ValueError("Unexpected CUR export ARN")
    if not set(CUR_COLUMNS) <= {c["name"] for c in manifest["columns"]}:
        raise ValueError("Incomplete CUR manifest columns")
    parent_totals = defaultdict(Decimal)
    split_totals = defaultdict(Decimal)
    files = manifest["dataFiles"]
    if not files or len(set(files)) != len(files) or not manifest["executionId"]:
        raise ValueError("Invalid CUR delivery manifest")
    count = 0
    for uri in files:
        loc = urlsplit(uri)
        if loc.scheme != "s3" or not loc.netloc or loc.query or loc.fragment:
            raise ValueError("Invalid CUR delivery URI")
        path = local_object(args.root, loc.netloc, loc.path.removeprefix("/"))
        for row in parquet_rows(path, CUR_COLUMNS):
            count += 1
            stamp = row["line_item_usage_start_date"]
            if isinstance(stamp, dt.datetime) and stamp.tzinfo is not None:
                stamp = stamp.astimezone(dt.timezone.utc)
            if str(stamp)[:10] != args.day or row["line_item_usage_account_id"] != args.account or row["line_item_product_code"] != "AmazonS3":
                continue
            resource = row["line_item_resource_id"]
            usage = row["line_item_usage_type"] or ""
            if row["line_item_operation"] == "S3Prefix" and row["split_line_item_parent_resource_id"] == args.bucket:
                if row["line_item_currency_code"] != "USD":
                    raise ValueError("Expected CUR costs in USD")
                if resource == args.bucket:
                    prefix = "(unattributed)"
                elif resource and resource.startswith(prefix_arn):
                    prefix = resource.removeprefix(prefix_arn).removesuffix("/")
                    if not prefix or "/" in prefix:
                        raise ValueError("Expected exactly one published prefix level")
                else:
                    raise ValueError("Unexpected prefix ARN")
                category = cost_category(usage)
                if not category:
                    raise ValueError(f"Unclassified S3 prefix usage type: {usage}")
                amount = usd(row["split_line_item_split_cost"])
                costs[prefix][category] += amount
                split_totals[category] += amount
            elif resource == args.bucket:
                category = cost_category(usage)
                egress = re.fullmatch(r"(?:[A-Z]+[0-9]+-)?DataTransfer-Out-Bytes", usage)
                if not (category or egress):
                    continue
                if row["line_item_line_item_type"] != "Usage" or row["line_item_currency_code"] != "USD":
                    raise ValueError("Non-usage adjustment or non-USD bucket cost requires review")
                amount = usd(row["line_item_unblended_cost"])
                if category:
                    parent_totals[category] += amount
                else:
                    eligible_egress += amount
    if any(nanodollars(total) != nanodollars(split_totals[k]) for k, total in parent_totals.items()) or any(k not in parent_totals for k in split_totals):
        raise ValueError("Bucket charges and CUR prefix split totals disagree")
    if count != manifest["additionalInfo"]["rowCount"] or not costs:
        raise ValueError("Incomplete CUR delivery or no prefix split costs for the bucket and day")
    projection = [{"prefix": prefix} for prefix in sorted(costs)]
    for category in ("storage_nanousd", "tier1_nanousd", "tier2_nanousd"):
        # Allocate fractional nanodollars once, preserving the provider bucket total.
        scaled = [costs[row["prefix"]][category] * 10**9 for row in projection]
        whole = [int(amount) for amount in scaled]
        remaining = nanodollars(parent_totals[category]) - sum(whole)
        order = sorted(range(len(whole)), key=lambda i: whole[i] - scaled[i])
        for i in order[:remaining]:
            whole[i] += 1
        for row, amount in zip(projection, whole, strict=True):
            row[category] = amount
    return projection, nanodollars(eligible_egress)


def project(args):
    if min(args.cur_revision, args.lens_revision) < 1 or dt.date.fromisoformat(args.day).isoformat() != args.day:
        raise ValueError("Expected positive source revisions and canonical UTC day")
    standard, expanded, cur = [json.loads(path.read_text()) for path in (args.lens, args.expanded, args.cur)]
    if standard["configId"] != args.lens_config or expanded["configId"] != args.lens_config:
        raise ValueError("Lens manifests refer to different dashboards")
    bucket = lens_metrics(args, standard, False)
    traffic = lens_metrics(args, expanded, True)
    denominator = bucket.get(("", "BytesDownloaded"))
    if denominator is None:
        raise ValueError("Missing bucket-wide download metric")
    apps = sorted({p for p, _ in traffic})
    # An absent activity metric is unknown. Leave that prefix unallocated.
    rows = [{"prefix": p, "uploaded": traffic[p, "BytesUploaded"], "downloaded": traffic[p, "BytesDownloaded"]}
            for p in apps if (p, "BytesUploaded") in traffic and (p, "BytesDownloaded") in traffic]
    if sum(r["downloaded"] for r in rows) > denominator:
        raise ValueError("Prefix download totals exceed bucket total")
    costs, egress = cur_costs(args, cur)
    return dict(day=args.day, bucket=args.bucket, cur_revision=args.cur_revision, lens_revision=args.lens_revision,
                lens=rows, cur=costs, bucket_downloaded=denominator, eligible_egress_nanousd=egress)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("root", "lens", "expanded", "cur"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("account", "bucket", "region", "day", "lens-config", "cur-export-arn"):
        parser.add_argument("--" + name, required=True)
    for name in ("lens-revision", "cur-revision"):
        parser.add_argument("--" + name, type=int, required=True)
    args = parser.parse_args()
    try:
        print(json.dumps(project(args), sort_keys=True))
    except (ValueError, KeyError, OSError, ArithmeticError) as exc:
        sys.exit(str(exc))
