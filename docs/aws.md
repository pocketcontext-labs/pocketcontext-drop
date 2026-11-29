# AWS

Drop keeps release executables in one S3 bucket and app secrets in SSM Parameter Store, and uses one KMS key for the envelope encryption of the control plane's platform credentials. Everything else (accounts, apps, release and secret metadata, nodes, the encrypted platform credentials) is in Drop's database. The code is `internal/awsx`; nothing else in the repository talks to AWS.

## Credentials

Drop never reads, stores or accepts access keys in its own configuration. The clients use the AWS SDK for Go v2 default credential chain: environment variables, then the shared config files, then the EC2 instance profile through IMDSv2. On walter-aws that is the instance profile of the role `drop-walter-aws`; on an EC2 control plane it is the instance role below, so no access key file (AX41's `/etc/drop/control-aws.env`) is needed there. No code path requires static keys, and Drop never stores AWS keys in its database. Building the clients makes no network call; the first request does.

| Variable | Meaning |
| --- | --- |
| `DROP_AWS_REGION` | Region of the bucket and parameters, for example `eu-north-1` (required). |
| `DROP_S3_BUCKET` | The release bucket (required). |
| `DROP_SSM_PREFIX` | Parameter prefix, default `/drop`. The IAM policy below assumes `/drop`. |
| `DROP_KMS_KEY_ID` | Optional: the KMS key (key ARN, alias ARN or `alias/NAME`) for new platform credentials. Decrypting needs no key id: each stored value names its key ARN. |

## Releases in S3

- A release is stored once under its content address, `releases/<sha256>` (64 lower-case hex characters). Two apps uploading the same executable share one object.
- The server uploads with `PutObject` sending `If-None-Match: *` and the `x-amz-checksum-sha256` checksum. S3 rejects a body that does not match the checksum, and answers 412 when the key exists, which Drop treats as "already stored". The server checks the declared size before sending.
- The agent downloads with `GetObject` (checksum validation on) into a temporary file, verifies size and SHA-256 itself and renames it into nibrunner's artifact store.
- Releases are never deleted in v0, so the policy grants no `s3:DeleteObject`.
- Bucket settings (made by the operator, M11): Block Public Access on, SSE-S3 default encryption, versioning on.

## Secrets in SSM

- An app secret is the parameter `<prefix>/apps/<record id>/<NAME>`, where the app id is `d-<record id>` and `NAME` matches `[A-Z][A-Z0-9_]{0,63}` (`awsx.SecretParameter`). The agent refuses a desired-state parameter that differs from this value.
- Values are standard-tier `SecureString` parameters (1 to 4096 bytes) encrypted with the account's AWS managed key `alias/aws/ssm`, so no KMS statement is needed.
- The server only writes: `PutParameter` with overwrite (each write is a new version, starting at 1) and `DeleteParameter` (all versions; a later write starts at 1 again). It records the name and the version, never the value. The server holds an `awsx.SecretWriter`, which has no read method: `serve` opens the stores (`internal/client/serve_aws.go`) and hands only the writer to the server's operations (`dropserver.UseServices`); `TestServerNeverReadsSecrets` keeps `internal/dropserver` from naming the reading side. The `secret.*` operations are in [Operations](ops.md#secrets).
- The agent only reads one exact version: `GetParameter` of `name:version` with decryption. SSM keeps the last 100 versions of a parameter.
- Errors and logs name parameters, never values.

## Platform credentials in KMS

The control plane's SMTP account and Cloudflare DNS token can be stored in its database ([Hosting](hosting.md#platform-credentials)), envelope-encrypted (`internal/awsx/kms.go`): KMS `GenerateDataKey` (`AES_256`, under `DROP_KMS_KEY_ID`) returns a data key and its wrapped copy; the value is sealed in process with AES-256-GCM (random 12-byte nonce); the plaintext data key is cleared. The database keeps the ciphertext, the wrapped key, the key ARN KMS answered with and the encryption context `{"drop:purpose": "platform-credential", "drop:credential": NAME, "drop:domain": HOST}`. Opening calls `Decrypt` with that key ARN and context and refuses an answer for another key. Encrypt is never called. Errors and logs carry the credential's name and the AWS error code only.

## Control-plane instance role

`deploy/control-plane-role.yml` is a CloudFormation template (never deployed by Drop or its tests) for a control plane on EC2: the KMS key and its alias (`DROP_KMS_KEY_ID`), an instance role and its instance profile. The role may call `kms:GenerateDataKey` and `kms:Decrypt` only with `drop:purpose` = `platform-credential`, `drop:domain` = the instance's domain and no other context keys (in both the key policy and the role policy), plus what the AX41 server user has today: release objects (put, get, list), app secrets write-only (`ssm:PutParameter`, `ssm:DeleteParameter`; no `GetParameter`), confirmed deletion of app replicas and releases, the usage logs and per-app request metrics, workspace backups and the control database's Litestream replica. Whoever can read the Litestream replica or a backup sees only ciphertext unless they may also decrypt with this key for this domain.

## IAM

`deploy/walter-aws/iam-policy.json` is the policy of the one v0 role, with `BUCKET` and `ACCOUNT` to fill in. The role trusts `ec2.amazonaws.com` and is attached to walter-aws as an instance profile.

- `s3:PutObject` and `s3:GetObject` (which also covers `HeadObject`) on `BUCKET/releases/*`.
- `s3:ListBucket` on the bucket. Without it S3 answers 403 instead of 404 for a release that does not exist, and the agent could not tell a missing object from a denied one. It is not limited by `s3:prefix`: that condition key exists only on list requests, so a missing-object check would not match it and the 403 would come back (confirm with the live test in M11). The bucket holds only releases, whose names are digests.
- `ssm:PutParameter`, `ssm:DeleteParameter` and `ssm:GetParameter` on `parameter/drop/apps/*` in `eu-north-1`.

Later the role splits into `drop-control-plane` (S3 put, SSM put and delete) and `drop-node` (S3 get, SSM get).

Before attaching the instance profile, require IMDSv2 with hop limit 1 and block guests from `169.254.169.254` (nibrunner's egress denial does not cover it), then check from a guest that IMDS cannot be reached.

## Fakes

Tests and local runs never touch AWS:

- `awsx.NewMemoryStores()` gives in-memory stores for unit tests, and `awsx.NewMemKeyService()` an in-memory fake KMS (which can be made to fail).
- `--fake-aws DIR` (`awsx.OpenFakeDir`) gives stores in plain files, so a server and an agent on one machine share them in the end-to-end test. It is refused unless the server listens on a loopback address (`awsx.CheckFakeAllowed`), or for the agent, unless its server URL is on loopback (`awsx.CheckFakeAllowedURL`), and its use is logged. Its fake KMS wraps data keys with `DIR/kms/key` and the encryption context as authenticated data, so it refuses another context like KMS; `DROP_KMS_KEY_ID` defaults to `alias/drop-local`, and a stored `dns` credential keeps its records in memory instead of calling Cloudflare.

The directory layout:

```
DIR/blobs/releases/<sha256>          a release, 0600
DIR/secrets/<sha256 of name>/name    the parameter name, for people reading the tree
DIR/secrets/<sha256 of name>/<n>     version n of the value, 0600
DIR/kms/key                          the fake KMS master key (32 random bytes, 0600, created once)
```

Directories are 0700. Keys are validated (no `.`, `..` or empty segments) and every access goes through `os.Root`, so a symlink inside `DIR` cannot lead outside it. Writes go to a temporary file that is hard-linked into place, so a blob or a secret version is either complete or absent, and two processes never both create the same one.

## Tests

`internal/awsx/conformance_test.go` defines the contract and runs against both fakes in `make test`. The same suites run against real S3 and SSM only when asked:

```sh
DROP_LIVE_AWS=1 DROP_AWS_REGION=eu-north-1 DROP_S3_BUCKET=<bucket> \
  go test -tags "$(cat build-tags.txt)" -run TestLiveAWS -v ./internal/awsx
```

The live test uses the default credential chain, leaves a few small random objects under `releases/` (the policy grants no delete) and deletes the parameters it creates under a random `/drop/apps/<id>/`. Without `DROP_LIVE_AWS=1` it is skipped.
