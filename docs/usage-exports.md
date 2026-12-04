# Daily S3 usage export inputs (Retired in v0.23.0)

AWS CUR and S3 Storage Lens daily-export projection (`daily_report_import.py`, `usage_export.py`, and `usage.import_daily`) were retired in Drop 0.23.0.

S3 requests, egress (`bytes_out`), and replica storage (`current_bytes + noncurrent_bytes`) are now settled directly once per UTC day from S3 server access logs and daily S3 Inventory (see [ops.md](ops.md#private-beta-credits) and [data-model.md](data-model.md#credits)).
