# Daily S3 usage export inputs

Drop can import daily provider cost evidence before enabling customer settlement. For each UTC day, use immutable local copies of three complete Parquet deliveries.

- The standard S3 Storage Lens report provides the bucket-wide download total. The expanded prefixes report supplies the matching app prefixes and both activity metrics. Use the same Advanced dashboard, account, region and date for both. Enable activity metrics and the expanded prefixes export. [AWS export schemas](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage_lens_understanding_metrics_export_schema.html) · [AWS manifest examples](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage_lens_whatis_metrics_export_manifest.html)
- Use a CUR 2.0 Data Exports execution with whole-day coverage, resource IDs, S3 split cost allocation at prefix depth one, USD billing, bucket lines and prefix lines. Keep the complete execution, including unassigned prefixes. Select every column in `CUR_COLUMNS` in the script. Preserve all rows for these measures. The local manifest and its files must come from one execution. Prefer create-new report delivery or record exact S3 VersionIds when copying an overwritten delivery. The CUR manifest supplies row counts and execution identity. It provides no object checksum. [AWS CUR manifest](https://docs.aws.amazon.com/cur/latest/userguide/dataexports-manifest.html) · [AWS split allocation example](https://docs.aws.amazon.com/cur/latest/userguide/example-split-cost-allocation-data-s3.html)
- Mirror each manifest-listed object under `reports/BUCKET/KEY`. The files on disk retain their native Parquet compression. Supply the expected dashboard ID and the configured payer export ARN. Each source revision is a positive monotonically increasing integer assigned to a verified delivery. Keep the same revision when replaying it. A replacement of either the standard or expanded report advances the Lens revision. Preserve the original manifests and source revision mapping for audit.

Run from the repository, substituting the verified identities, date and revisions.

```sh
uv run --script scripts/usage_export.py \
  --root reports --lens standard-manifest.json --expanded expanded-manifest.json \
  --cur Manifest.json --account "$USAGE_ACCOUNT" --bucket "$REPLICA_BUCKET" \
  --region "$BUCKET_REGION" --day "$UTC_DAY" --lens-config "$DASHBOARD_ID" \
  --cur-export-arn "$PAYER_EXPORT_ARN" --lens-revision "$LENS_REV" \
  --cur-revision "$CUR_REV" > daily.json
```

Pass the resulting JSON object as the `input` of the admin operation `usage.import_daily`. Importing records AWS nanodollars and activity bytes. An app missing either Lens activity metric receives no Lens row. An app missing a CUR split row has no CUR coverage. Both cases leave its grants awaiting evidence. Cost categories absent for a reported prefix become zero after reconciling the category totals for the bucket. Unknown split usage types, signed expenses and mismatched totals stop projection for review.

Storage charges and Tier 1/2 requests use the prefix's split cost. The sum of split costs including unattributed rows must match the bucket's ordinary charge per category, rounded to nanodollars. For egress the projector accepts ordinary bucket-attributed, USD `DataTransfer-Out-Bytes` usage, including a region code. Glacier transition transfers, inter-region lines and other resources stay out of that pool. Drop assigns each covered prefix its share using its downloads divided by all bucket downloads. Unidentified traffic and fractional nanodollars stay with the bucket. [AWS usage type reference](https://docs.aws.amazon.com/AmazonS3/latest/userguide/aws-usage-report-understand.html)

Inspect a small active app in both real deliveries before retiring earlier metering. Synthetic fixtures check field names, Snappy Parquet decoding, source checks, row counts, prefix splits, cost reconciliation and egress eligibility. Run them with `uv run --script tests/usage_export_parquet.py`. A fixture pass establishes no production export coverage.

## Stockholm monitoring baseline

On 29 November 2026 the workload account had five per-app S3 request-metrics configurations and no Storage Lens dashboard in Stockholm. For 1–28 November, Cost Explorer estimated USD 0 for Stockholm CloudWatch metric monitoring, with approximately 0.25 metric-months across the account. This figure includes other account activity. The small app checked in the version inventory had ten versions totaling 199,965 bytes. Its coverage in the two billing exports still needs verification. Compare complete periods again after both reports arrive, including Lens Advanced, export storage, report requests and any query charges.
