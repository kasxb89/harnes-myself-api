# media-platform-refund

Finite operator CLI for an explicitly authorized platform return of an original
paid reservation. It preserves the provider's unknown state and does not claim a
supplier rejection. It never submits generation requests.

Build target: `./cmd/media-platform-refund`.

The command opens only explicitly selected, existing database connections with
`gorm.Open`. It does **not** call `model.InitDB`, `AutoMigrate`, common initialization,
API startup, task polling, or any old reconciliation/release control. The normal
API release must install the model schema and permanent funding-close guards
before a real apply. This command contains no schema-preparation mode.

## Explicit connection selection

- `MEDIA_PLATFORM_REFUND_DSN`: original primary database connection.
- `--dialect sqlite|mysql|postgres`: required, without a default database.
- `--log-dialect same`: explicitly asserts that the real usage/error log database
  is the primary database. Both model handles are the same, with one connection;
  the model reuses the primary transaction for its log-evidence read.
- Otherwise `--log-dialect sqlite|mysql|postgres` and
  `MEDIA_PLATFORM_REFUND_LOG_DSN` must identify the actual separate log database.
  An absent or inaccessible log source must never be treated as zero consumption.

SQLite must already exist as an absolute, regular file. Inspect/status/cache use
SQLite `mode=ro`; apply uses `mode=rw`, never create. PostgreSQL inspect/status set
`default_transaction_read_only=on`; MySQL sets `SESSION TRANSACTION READ ONLY`.
The model inspection itself is read-only. No DSN is printed.

## Frozen operation

All modes require an explicit canonical UUID `--operation-id`, exact `--user-id`,
and sorted unique `--task-ids`. There are no built-in production IDs.

1. `--mode inspect --authorization-sha256 SHA --manifest /absolute/new.json`
   calls `model.InspectMediaPlatformRefund`. It writes the safe inspection once
   with `O_EXCL` and mode `0600`; an existing file is never replaced. Stdout
   reports its exact SHA256 and operation identity, not private task/token data.
   The model must prove the original error and zero actual consume/refund records
   before explicitly freezing zero user/channel usage reversals.
2. Review and preserve that file unchanged. It contains canonical JSON without a
   trailing newline. The supplied authorization digest represents the separately
   retained human authorization; the CLI does not invent or issue authorization.
3. `--mode apply --apply-exact-platform-manifest --authorization-sha256 SHA
   --manifest /absolute/frozen.json --manifest-sha256 SHA` requires the same
   explicit operation, user and task identities. It rejects non-regular files,
   symlinks, permissions other than `0600`, changed bytes, unknown JSON fields,
   duplicate/noncanonical JSON, missing accounting values and non-paid entries.
   It calls only `model.ApplyMediaPlatformRefund` for financial changes.
4. `--mode status` uses `model.ListMediaPlatformRefunds` for the same explicit
   user/task/operation selection. It accepts no manifest or apply flag.
5. After all entries committed, `--mode invalidate-cache
   --invalidate-exact-platform-cache --authorization-sha256 SHA
   --manifest /absolute/frozen.json --manifest-sha256 SHA` uses the same exact
   user/task/operation selection. This separate phase never calls Apply. It first
   uses `VerifyMediaPlatformRefundReceipts` in a read-only database session to
   prove every frozen receipt, zero funding/task quota, the permanent closing
   receipt and original negative cash/source event, and zero allocations.

`inspection.inputs[].manifest_sha256` must be empty in the frozen file. Apply
fills the exact canonical **file** SHA in memory before calling the model; the
file is never edited. This avoids a self-referential manifest hash while binding
each committed model input and receipt to the same exact artifact.

Each entry is atomic through the model API; the whole list is not one atomic
transaction. On an error, stdout reports completed receipts and the failed task
before the command exits unsuccessfully. Query status first. Only the identical
frozen manifest may resume; matching prior inputs return the original receipt
without a second credit. Never create a replacement operation to recover a lost
response.

Apply never connects to Redis and always reports `cache_invalidation_pending:
true`. A committed DB receipt does not prove cache invalidation. The separate
cache phase requires explicit `MEDIA_PLATFORM_REFUND_REDIS_URL` and the current
original runtime `CRYPTO_SECRET`; if the runtime did not define it, supply its
original `SESSION_SECRET` fallback. Missing secrets fail. No process-random
default, new secret, implicit Redis environment fallback, or `common.Init` is
used. Secrets, Redis address and credential values are never printed.

`MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256` is also required, as lowercase
SHA256 independently frozen by the production owner from the original runtime
secret and bound to that runtime's source, container identity and environment
digest. The selected secret must match it in constant time before any Redis
action. Do not derive this expected value from an unverified replacement secret.
This separate cache descriptor does not change the financial manifest or human
authorization. Redis key absence alone cannot establish that the correct HMAC
secret was supplied.

Only after all receipts qualify, the cache phase checks the original token key
digests, connects with finite Redis timeouts and no retries, deletes exactly
`user:<selected user ID>` with an observable error, and calls the existing
`InvalidateUserTokensCache` helper for that user's token fences and cache keys.
It verifies the selected user's cache and original funded token cache keys are
absent and those token fences exist before reporting completion. A read racing
to repopulate the user cache can cause a conservative pending result; retry only
the same cache phase. This phase never changes a SID, refresh token, AuthVersion,
user status, provider result or database balance. It does not scan Redis or clear
other users. Runtime in-memory cache coordination remains the production owner's
responsibility.

## Model interface binding

- `InspectMediaPlatformRefund(ctx, userID, taskDBIDs, authorizationSHA, operationID)`
  returns `MediaPlatformRefundInspection` with safe `Inputs` and `Evidence`.
- `ApplyMediaPlatformRefund(ctx, MediaPlatformRefundInput)` owns identity, original
  allocation/cash, token/accounting, authorization, log-evidence, permanent close,
  and replay validation in its transaction.
- `ListMediaPlatformRefunds(ctx, userID, taskDBIDs, operationID)` reads receipts.
- `VerifyMediaPlatformRefundReceipts(ctx, inputs)` proves committed financial
  closure through read-only model queries before any cache action.
- `GetTokenById(id)` reads each of the bounded original token identities in
  memory, with an explicit owner check; it does not depend on InitDB's private
  column initialization. Global model reads inherit the command deadline, and
  an explicitly shared log source retains the exact same context-bound handle.
  `InvalidateUserTokensCache(userID)` performs normal cache fences.

The CLI never constructs a provider proof, changes provider status, recomputes
cash using current FX, manually updates wallet SQL, creates gifts, or fills an
unknown accounting value with zero.
