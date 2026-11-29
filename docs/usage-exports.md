# Daily S3 usage export inputs

Local grants authorize S3 during the private beta. Drop covers platform-funded days, including when provider evidence arrives later. Provider-backed settlement requires an explicit effective date and verified inputs. For each UTC day, use immutable local copies of three complete Parquet deliveries.

- The standard S3 Storage Lens report provides the bucket-wide download total. The expanded prefixes report supplies the matching app prefixes and both activity metrics. Use the same Advanced dashboard, account, region and date for both. Enable activity metrics and the expanded prefixes export. [AWS export schemas](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage_lens_understanding_metrics_export_schema.html) · [AWS manifest examples](https://docs.aws.amazon.com/AmazonS3/latest/userguide/storage_lens_whatis_metrics_export_manifest.html)
- Use a CUR 2.0 Data Exports execution with whole-day coverage, resource IDs, S3 split cost allocation at prefix depth one, USD billing, bucket lines and prefix lines. Keep the complete execution, including unassigned prefixes. Select every column in `CUR_COLUMNS` in the script. Preserve all rows for these measures. The local manifest and its files must come from one execution. Prefer create-new report delivery or record exact S3 VersionIds when copying an overwritten delivery. The CUR manifest supplies row counts and execution identity. It provides no object checksum. [AWS CUR manifest](https://docs.aws.amazon.com/cur/latest/userguide/dataexports-manifest.html) · [AWS split allocation example](https://docs.aws.amazon.com/cur/latest/userguide/example-split-cost-allocation-data-s3.html)
- Mirror each manifest-listed object under `reports/BUCKET/KEY`. The files on disk retain their native Parquet compression. Supply the expected dashboard ID and the configured payer export ARN. Each source revision is a positive monotonically increasing integer assigned to a verified delivery. Keep the same revision when replaying it. A replacement of either the standard or expanded report advances the Lens revision. Preserve the original manifests and source revision mapping for audit.

## Automated beta imports

The Stockholm writer runs `daily_report_import.py` twice an hour. It checks for a closed UTC day with both Lens manifests and a subsequent CUR delivery for the matching billing month. The worker submits the projection through the local admin operation `usage.import_daily`. Subsequent deliveries can revise the evidence for an earlier day.

The daily receipt in `/var/lib/drop-daily-import/YYYY-MM-DD.json` records the provider manifests, CUR execution, projection and a comparison for a small active app. Review the app prefix, AWS costs, transferred bytes and available Drop access-log hours before signing off. A missing comparison or a difference stays pending. Importing evidence and recording a match both leave beta days platform-funded. Enrollment and settlement are separate administrative operations.

## Manual projection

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

## Provider-backed enrollment and daily signoff

1. Use an isolated staging account for the first verified provider day. Import a completed UTC day twice. Inspect a small active app by its `d-<app-id>` prefix in both source deliveries, compare its PUT/GET activity to known traffic, verify bucket/prefix CUR totals, and confirm that the second import reports `changed: false`. Record the manifests, checksums, delivery times, costs of monitoring, and the exact prefix tested. A missing source keeps the rollout at this step.
2. Verify the node uses durable grants for every S3 exchange, including ambiguous writes, and proves closure after restart. Set `DROP_USAGE_EXPORT_START_DAY` to the earliest eligible UTC date. Enroll each verified app with a future first day. The enrollment retains the app's owner. Existing apps can use different enrollment dates. With an authenticated admin CLI and the reviewed arguments in `enroll.json`, run `drop op usage.enroll_daily - < enroll.json`.

   ```json
   {"app":"<bare-app-id>","first_day":"2026-12-01"}
   ```

3. After the UTC day completes, project and import both verified deliveries with `drop op usage.import_daily - < daily.json`. Confirm delivery completeness with the payer before signing off. For the applicable app and provider revisions run `drop op usage.settle_daily - < signoff.json`. Supply the bare app ID from enrollment.

   ```json
   {"app":"<bare-app-id>","day":"2026-12-01","final_lens_revision":1,"final_cur_revision":2}
   ```

4. Compare the response's cumulative customer debit, signed delta and any shortfall to the account ledger. Check all three grants have distinct IDs and inspect the still-encumbered portion after closure. In staging, replay the exact signoff, send a corrected source revision, deliver an old access log and exercise at least one retention-only day after the last request. Retain the per-app monitoring filters until the small-app comparison passes. Preserve grants, ledger entries and historical mixed-day evidence for corrections.

The first customer debit uses the immutable grant's price and owner. A later signoff changes the cumulative debit by a single delta. After collateral is discharged, an upward revision can consume only the remaining terminal grant commitment and currently uncommitted balance. A shortfall is recorded for review. Funding the wallet later and replaying the same revision leaves the debit unchanged. A downward revision refunds the excess. An expired grant without its terminal node receipt continues to encumber the balance.

An app's day with a late legacy access log enters manual reconciliation. Before applying a legacy debit the collector reverses any daily export debit for that day once. If a known grant request crosses midnight, both the grant's UTC day and the provider's UTC day enter review. Refunds restore collateral still within a held retention period. Prior discharges stay recorded. Unassigned AWS costs remain visible in the export and exception records.

`retentionDays` is the number of future days funded when a write is admitted. AWS may continue charging for objects or old versions after that horizon. A retention-only grant covers storage within its funded window. Without funded coverage, `usage.settle_daily` returns `no_funded_grant` and records the app, day and source revisions for review. The original provider expense remains visible. With the control-plane retention policy enabled, a renewal reserves collateral for the next seven UTC billing days. The daily exporter still sets the actual customer debit. See [central retention and grace](hosting.md#central-replica-retention).
