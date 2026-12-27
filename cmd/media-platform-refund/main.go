// media-platform-refund is a finite operator command. It never initializes the
// API, migrates a schema, starts background workers, or contacts a supplier.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const maxManifestBytes = 1 << 20
const maxManifestEntries = 32

const usage = `media-platform-refund --mode inspect|apply|status|invalidate-cache
  --dialect sqlite|mysql|postgres --log-dialect same|sqlite|mysql|postgres
  --user-id ID --task-ids SORTED,UNIQUE,DBIDS --operation-id CANONICAL-UUID

inspect additionally requires --authorization-sha256 SHA --manifest /absolute/new.json
apply additionally requires --authorization-sha256 SHA --manifest /absolute/frozen.json
  --manifest-sha256 SHA --apply-exact-platform-manifest
status does not accept a manifest or an apply flag.
invalidate-cache requires the exact apply manifest, authorization and file SHA,
  plus --invalidate-exact-platform-cache (never the apply flag).

Explicit connection environment: MEDIA_PLATFORM_REFUND_DSN.
A separate log database also requires MEDIA_PLATFORM_REFUND_LOG_DSN.
Only invalidate-cache accepts MEDIA_PLATFORM_REFUND_REDIS_URL; it also requires
the original runtime CRYPTO_SECRET, or its original SESSION_SECRET fallback,
and independently frozen MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256.
No DSN, token key, task body, migrations, API initialization or supplier calls
are printed or performed. Apply commits each entry separately and reports its
receipts; a partial operation is recovered only with the same frozen manifest.
`

type options struct {
	mode, dialect, logDialect string
	manifestPath              string
	manifestSHA               string
	authorizationSHA          string
	operationID               string
	userID                    int
	taskIDs                   []int64
	apply                     bool
	invalidateCache           bool
	timeout                   time.Duration
}

// The manifest contains the model's safe inspection, never a private Task or
// Token. Input.ManifestSHA256 is deliberately empty on disk: apply fills the
// exact immutable file hash only in memory, avoiding a self-referential hash.
type refundManifest struct {
	SchemaVersion       int                                  `json:"schema_version"`
	OperationID         string                               `json:"operation_id"`
	AuthorizationSHA256 string                               `json:"authorization_sha256"`
	UserID              int                                  `json:"user_id"`
	TaskDBIDs           []int64                              `json:"task_db_ids"`
	Inspection          *model.MediaPlatformRefundInspection `json:"inspection"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseOptions(args []string) (options, error) {
	var o options
	var ids string
	fs := flag.NewFlagSet("media-platform-refund", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.mode, "mode", "", "inspect, apply, status or invalidate-cache")
	fs.StringVar(&o.dialect, "dialect", "", "explicit main database dialect")
	fs.StringVar(&o.logDialect, "log-dialect", "", "same, or the explicit log database dialect")
	fs.StringVar(&o.manifestPath, "manifest", "", "absolute write-once private manifest path")
	fs.StringVar(&o.manifestSHA, "manifest-sha256", "", "exact canonical manifest file SHA256")
	fs.StringVar(&o.authorizationSHA, "authorization-sha256", "", "frozen human authorization SHA256")
	fs.StringVar(&o.operationID, "operation-id", "", "explicit canonical UUID shared by this operation")
	fs.IntVar(&o.userID, "user-id", 0, "exact original user ID")
	fs.StringVar(&ids, "task-ids", "", "explicit sorted unique original task DB IDs")
	fs.BoolVar(&o.apply, "apply-exact-platform-manifest", false, "required only for apply")
	fs.BoolVar(&o.invalidateCache, "invalidate-exact-platform-cache", false, "required only for the separate cache phase")
	fs.DurationVar(&o.timeout, "timeout", time.Minute, "bounded operation deadline (maximum 3m)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, flag.ErrHelp
		}
		return o, errors.New("invalid command flags")
	}
	if fs.NArg() != 0 || o.userID <= 0 || o.timeout <= 0 || o.timeout > 3*time.Minute {
		return o, errors.New("explicit user, bounded timeout and named flags are required")
	}
	if !slices.Contains([]string{"inspect", "apply", "status", "invalidate-cache"}, o.mode) {
		return o, errors.New("mode must explicitly be inspect, apply, status or invalidate-cache")
	}
	if !slices.Contains([]string{"sqlite", "mysql", "postgres"}, o.dialect) || !slices.Contains([]string{"same", "sqlite", "mysql", "postgres"}, o.logDialect) {
		return o, errors.New("explicit main and log database dialects are required")
	}
	operation, err := uuid.Parse(o.operationID)
	if err != nil || operation == uuid.Nil || operation.String() != o.operationID {
		return o, errors.New("operation-id must be an explicit canonical UUID")
	}
	for value := range strings.SplitSeq(ids, ",") {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
			return o, errors.New("task-ids must contain canonical positive decimal DB IDs")
		}
		o.taskIDs = append(o.taskIDs, id)
	}
	if len(o.taskIDs) == 0 || len(o.taskIDs) > maxManifestEntries || !slices.IsSorted(o.taskIDs) || len(slices.Compact(slices.Clone(o.taskIDs))) != len(o.taskIDs) {
		return o, errors.New("task-ids must be bounded, sorted and unique")
	}
	if (o.mode == "apply") != o.apply {
		return o, errors.New("apply requires both mode=apply and --apply-exact-platform-manifest")
	}
	if (o.mode == "invalidate-cache") != o.invalidateCache {
		return o, errors.New("cache invalidation requires both its explicit mode and --invalidate-exact-platform-cache")
	}
	if o.mode == "status" {
		if o.manifestPath != "" || o.manifestSHA != "" || o.authorizationSHA != "" {
			return o, errors.New("status accepts only exact user, task and operation identities")
		}
		return o, nil
	}
	if !filepath.IsAbs(o.manifestPath) || !validSHA256(o.authorizationSHA) {
		return o, errors.New("an absolute private manifest path and authorization-sha256 are required")
	}
	if o.mode != "inspect" && !validSHA256(o.manifestSHA) || o.mode == "inspect" && o.manifestSHA != "" {
		return o, errors.New("apply and cache invalidation require the exact manifest-sha256")
	}
	return o, nil
}

func validSHA256(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == value
}

func validateManifest(m *refundManifest, o options) error {
	if m == nil || m.SchemaVersion != 1 || m.OperationID != o.operationID || m.AuthorizationSHA256 != o.authorizationSHA || m.UserID != o.userID || !slices.Equal(m.TaskDBIDs, o.taskIDs) || m.Inspection == nil || len(m.Inspection.Inputs) != len(o.taskIDs) || len(m.Inspection.Evidence) != len(o.taskIDs) {
		return errors.New("manifest does not match the explicitly selected operation")
	}
	for i, input := range m.Inspection.Inputs {
		a := input.Accounting
		if input.TaskDBID != o.taskIDs[i] || input.UserID != o.userID || input.OperationID != o.operationID || input.AuthorizationSHA256 != o.authorizationSHA || input.ManifestSHA256 != "" || input.Purpose != "relay" || input.TaskID == "" || input.FundingRequestID == "" || input.TokenID <= 0 || input.ChannelID <= 0 || input.ExpectedQuota <= 0 || input.ExpectedQuota > common.MaxWalletQuota || input.ExpectedOriginalFundingEventID <= 0 ||
			!validSHA256(input.ExpectedTaskIdentitySHA256) || !validSHA256(input.ExpectedTokenKeySHA256) || !validSHA256(input.ExpectedAllocationsSHA256) || !validSHA256(input.ExpectedLogEvidenceSHA256) ||
			input.ExpectedPaidQuota != int64(input.ExpectedQuota) || input.ExpectedGiftQuota != 0 || input.ExpectedUnknownQuota != 0 ||
			a.TokenRemainQuotaRefund == nil || a.TokenUsedQuotaReversal == nil || a.UserUsedQuotaReversal == nil || a.ChannelUsedQuotaReversal == nil ||
			*a.TokenRemainQuotaRefund != int64(input.ExpectedQuota) || *a.TokenUsedQuotaReversal != int64(input.ExpectedQuota) || *a.UserUsedQuotaReversal != 0 || *a.ChannelUsedQuotaReversal != 0 {
			return errors.New("manifest must retain exact paid funding identities and explicitly verified accounting")
		}
		cash, err := decimal.NewFromString(input.ExpectedCashCNY)
		if err != nil || !cash.IsPositive() || cash.String() != input.ExpectedCashCNY {
			return errors.New("manifest cash must be an explicit canonical known positive CNY amount")
		}
		evidence := m.Inspection.Evidence[i]
		originalError := evidence.OriginalHTTPStatus == 400 && evidence.OriginalCreateObservationSHA256 == "" ||
			evidence.OriginalHTTPStatus == 402 && validSHA256(evidence.OriginalCreateObservationSHA256) && evidence.ExecutionRequestID == evidence.FundingRequestID
		if evidence.TaskDBID != input.TaskDBID || evidence.TaskID != input.TaskID || evidence.FundingRequestID != input.FundingRequestID || evidence.ExecutionRequestID == "" || evidence.OriginalErrorLogID <= 0 || evidence.OriginalErrorCode != "fail_to_fetch_task" || !originalError || evidence.ConsumeLogCount != 0 || evidence.RefundLogCount != 0 {
			return errors.New("manifest must retain the exact original error and verified zero consume/refund evidence")
		}
		encoded, err := common.Marshal(evidence)
		if err != nil {
			return errors.New("manifest accounting evidence could not be encoded")
		}
		sum := sha256.Sum256(encoded)
		if hex.EncodeToString(sum[:]) != input.ExpectedLogEvidenceSHA256 {
			return errors.New("manifest accounting evidence digest does not match the frozen model input")
		}
	}
	return nil
}

func decodeManifest(data []byte, o options) (*refundManifest, error) {
	if len(data) == 0 || len(data) > maxManifestBytes {
		return nil, errors.New("manifest size is invalid")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != o.manifestSHA {
		return nil, errors.New("exact manifest file SHA256 does not match")
	}
	var m refundManifest
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return nil, errors.New("manifest JSON is invalid or contains unsupported fields")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("manifest must contain exactly one object")
	}
	canonical, err := common.Marshal(m)
	if err != nil || !bytes.Equal(canonical, data) {
		return nil, errors.New("manifest must retain exact canonical bytes without extra whitespace or duplicate fields")
	}
	if err := validateManifest(&m, o); err != nil {
		return nil, err
	}
	return &m, nil
}

func readPrivateManifest(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm() != 0600 || before.Size() <= 0 || before.Size() > maxManifestBytes {
		return nil, errors.New("manifest must be an existing regular private 0600 file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("manifest could not be opened")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm() != 0600 {
		return nil, errors.New("manifest identity changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	after, statErr := f.Stat()
	if err != nil || statErr != nil || len(data) > maxManifestBytes || int64(len(data)) != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || after.Mode().Perm() != 0600 {
		return nil, errors.New("manifest changed while reading")
	}
	return data, nil
}

func writePrivateManifest(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("inspect requires a new private manifest path; an existing file is never replaced")
	}
	// Keep any failed, exclusive output as evidence. It cannot pass the exact
	// SHA/canonical checks and must never be silently replaced on a later run.
	if _, err := f.Write(data); err != nil {
		f.Close()
		return errors.New("private manifest write failed")
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return errors.New("private manifest sync failed")
	}
	if err := f.Close(); err != nil {
		return errors.New("private manifest close failed")
	}
	return nil
}

// This is an additional exact-set check of the model's read-only verification
// result. The model, not this projection, proves funding/event/allocation closure.
func qualifyCacheReceipts(inputs []model.MediaPlatformRefundInput, receipts []model.MediaPlatformRefund) error {
	if len(inputs) == 0 || len(inputs) != len(receipts) {
		return errors.New("cache phase requires every exact original refund receipt")
	}
	seen := make(map[int64]bool, len(inputs))
	for i, input := range inputs {
		r := receipts[i]
		encoded, err := common.Marshal(input)
		if err != nil {
			return errors.New("cache phase input could not be encoded")
		}
		sum := sha256.Sum256(encoded)
		if seen[input.TaskDBID] || !validSHA256(input.ManifestSHA256) || r.ID <= 0 || r.FundingRequestRowID <= 0 || r.RefundEventID <= 0 ||
			r.TaskDBID != input.TaskDBID || r.TaskID != input.TaskID || r.UserID != input.UserID || r.TokenID != input.TokenID || r.ChannelID != input.ChannelID ||
			r.OperationID != input.OperationID || r.AuthorizationSHA256 != input.AuthorizationSHA256 || r.ManifestSHA256 != input.ManifestSHA256 || r.InputSHA256 != hex.EncodeToString(sum[:]) ||
			r.FundingRequestID != input.FundingRequestID || r.Purpose != input.Purpose || r.Resolution != model.MediaPlatformUndeliveredRefunded || r.ProviderStatusAtRefund != model.TaskStatusUnknown ||
			r.OriginalTaskIdentitySHA256 != input.ExpectedTaskIdentitySHA256 || r.OriginalTokenKeySHA256 != input.ExpectedTokenKeySHA256 || r.OriginalAllocationsSHA256 != input.ExpectedAllocationsSHA256 || r.OriginalLogEvidenceSHA256 != input.ExpectedLogEvidenceSHA256 ||
			r.OriginalQuota != int64(input.ExpectedQuota) || r.OriginalPaidQuota != input.ExpectedPaidQuota || r.OriginalGiftQuota != input.ExpectedGiftQuota || r.OriginalUnknownQuota != input.ExpectedUnknownQuota || r.OriginalCashCNY != input.ExpectedCashCNY || r.OriginalFundingEventID != input.ExpectedOriginalFundingEventID ||
			input.Accounting.TokenRemainQuotaRefund == nil || input.Accounting.TokenUsedQuotaReversal == nil || input.Accounting.UserUsedQuotaReversal == nil || input.Accounting.ChannelUsedQuotaReversal == nil ||
			r.TokenRemainQuotaRefund != *input.Accounting.TokenRemainQuotaRefund || r.TokenUsedQuotaReversal != *input.Accounting.TokenUsedQuotaReversal || r.UserUsedQuotaReversal != *input.Accounting.UserUsedQuotaReversal || r.ChannelUsedQuotaReversal != *input.Accounting.ChannelUsedQuotaReversal {
			return errors.New("cache phase receipt does not match the exact frozen operation")
		}
		seen[input.TaskDBID] = true
	}
	return nil
}

// Only values explicitly provided from the original runtime are accepted. Never
// use common's process-random defaults or run common.Init for a cache operation.
func cacheConnectionOptions(rawURL, cryptoSecret, sessionSecret, expectedSHA string) (*redis.Options, string, error) {
	secret := cryptoSecret
	if secret == "" {
		secret = sessionSecret
		if secret == "random_string" {
			secret = ""
		}
	}
	if rawURL == "" || secret == "" || !validSHA256(expectedSHA) {
		return nil, "", errors.New("cache phase requires an explicit Redis URL, original runtime secret and independently frozen secret SHA256")
	}
	expected, _ := hex.DecodeString(expectedSHA)
	actual := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(actual[:], expected) != 1 {
		return nil, "", errors.New("cache phase runtime secret does not match its independently frozen SHA256")
	}
	opt, err := redis.ParseURL(rawURL)
	if err != nil {
		return nil, "", errors.New("explicit Redis connection configuration is invalid")
	}
	opt.DialTimeout, opt.ReadTimeout, opt.WriteTimeout, opt.PoolTimeout = 3*time.Second, 3*time.Second, 3*time.Second, 3*time.Second
	opt.MaxRetries, opt.PoolSize, opt.MinIdleConns = -1, 1, 0
	return opt, secret, nil
}

func invalidateCommittedCaches(ctx context.Context, inputs []model.MediaPlatformRefundInput, receipts []model.MediaPlatformRefund) error {
	if err := qualifyCacheReceipts(inputs, receipts); err != nil {
		return err
	}
	// Read credential material only through the model and retain it in memory.
	// Its SHA must still be the exact key frozen by the original inspection.
	expected := make(map[int]string)
	for _, input := range inputs {
		if prior, ok := expected[input.TokenID]; ok && prior != input.ExpectedTokenKeySHA256 {
			return errors.New("cache phase token identities conflict")
		}
		expected[input.TokenID] = input.ExpectedTokenKeySHA256
	}
	tokenIDs := make([]int, 0, len(expected))
	for id := range expected {
		tokenIDs = append(tokenIDs, id)
	}
	slices.Sort(tokenIDs)
	tokens := make([]model.Token, 0, len(tokenIDs))
	for _, id := range tokenIDs {
		token, err := model.GetTokenById(id)
		if err != nil || token == nil || token.Id != id || token.UserId != inputs[0].UserID {
			return errors.New("cache phase could not verify the exact original token identities")
		}
		tokens = append(tokens, *token)
	}
	for _, token := range tokens {
		sum := sha256.Sum256([]byte(token.Key))
		if token.Key == "" || expected[token.Id] != hex.EncodeToString(sum[:]) {
			return errors.New("cache phase original token identity changed")
		}
	}
	opt, secret, err := cacheConnectionOptions(os.Getenv("MEDIA_PLATFORM_REFUND_REDIS_URL"), os.Getenv("CRYPTO_SECRET"), os.Getenv("SESSION_SECRET"), os.Getenv("MEDIA_PLATFORM_REFUND_EXPECTED_CRYPTO_SHA256"))
	if err != nil {
		return err
	}
	client := redis.NewClient(opt)
	defer client.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClose()
	if err := client.Ping(ctx).Err(); err != nil {
		return errors.New("explicit Redis connection could not be verified; cache invalidation remains pending")
	}
	previousSecret := common.CryptoSecret
	common.CryptoSecret, common.RDB, common.RedisEnabled = secret, client, true
	common.DebugEnabled = false
	defer func() { common.CryptoSecret, common.RDB, common.RedisEnabled = previousSecret, nil, false }()
	// The normal wallet helper discards errors. Use its exact one-user DEL with
	// an observable result, then use the normal token invalidation/fence helper.
	userKey := fmt.Sprintf("user:%d", inputs[0].UserID)
	if err := client.Del(ctx, userKey).Err(); err != nil {
		return errors.New("original user cache invalidation failed; cache invalidation remains pending")
	}
	if err := model.InvalidateUserTokensCache(inputs[0].UserID); err != nil {
		return errors.New("original user token cache invalidation failed; cache invalidation remains pending")
	}
	keys := []string{userKey}
	fences := make([]string, 0, len(tokens))
	for _, token := range tokens {
		key := "token:" + common.GenerateHMAC(token.Key)
		keys = append(keys, key)
		fences = append(fences, "token:fence:{"+key+"}")
	}
	remaining, err := client.Exists(ctx, keys...).Result()
	if err != nil || remaining != 0 {
		return errors.New("original user or token cache absence was not verified; cache invalidation remains pending")
	}
	fenced, err := client.Exists(ctx, fences...).Result()
	if err != nil || fenced != int64(len(fences)) || ctx.Err() != nil {
		return errors.New("original token cache fences were not verified; cache invalidation remains pending")
	}
	return nil
}

func openDatabase(ctx context.Context, dialect, dsn string, readOnly bool) (*gorm.DB, func(), error) {
	if dsn == "" {
		return nil, nil, errors.New("an explicit database DSN environment variable is required")
	}
	var driver gorm.Dialector
	switch dialect {
	case "sqlite":
		u, err := url.Parse(dsn)
		if err != nil || u.Host != "" || u.Scheme != "" && u.Scheme != "file" || !filepath.IsAbs(u.Path) {
			return nil, nil, errors.New("SQLite DSN must identify an existing absolute local file")
		}
		info, err := os.Lstat(u.Path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, nil, errors.New("SQLite database must already exist as a regular file")
		}
		query := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(30000)"}}
		if !readOnly {
			query.Set("mode", "rw")
			query.Set("_txlock", "immediate")
		}
		driver = sqlite.Open((&url.URL{Scheme: "file", Path: u.Path, RawQuery: query.Encode()}).String())
	case "mysql":
		driver = mysql.Open(dsn)
	case "postgres":
		driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
	default:
		return nil, nil, errors.New("unsupported database dialect")
	}
	db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, nil, errors.New("database connection initialization failed")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, errors.New("database connection is unavailable")
	}
	closeDB := func() { _ = sqlDB.Close() }
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	if readOnly {
		statement := ""
		if dialect == "postgres" {
			statement = "SET default_transaction_read_only = on"
		} else if dialect == "mysql" {
			statement = "SET SESSION TRANSACTION READ ONLY"
		}
		if statement != "" && db.WithContext(ctx).Exec(statement).Error != nil {
			closeDB()
			return nil, nil, errors.New("database read-only session could not be established")
		}
	}
	return db, closeDB, nil
}

func run(args []string, out io.Writer) error {
	o, err := parseOptions(args)
	if errors.Is(err, flag.ErrHelp) {
		_, err = io.WriteString(out, usage)
		return err
	}
	if err != nil {
		return err
	}
	var manifest *refundManifest
	if o.mode == "apply" || o.mode == "invalidate-cache" {
		data, err := readPrivateManifest(o.manifestPath)
		if err != nil {
			return err
		}
		manifest, err = decodeManifest(data, o)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()
	db, closeDB, err := openDatabase(ctx, o.dialect, os.Getenv("MEDIA_PLATFORM_REFUND_DSN"), o.mode != "apply")
	if err != nil {
		return err
	}
	defer closeDB()
	db = db.WithContext(ctx)
	logDB, logDialect := db, o.dialect
	if o.logDialect != "same" {
		var closeLogDB func()
		logDB, closeLogDB, err = openDatabase(ctx, o.logDialect, os.Getenv("MEDIA_PLATFORM_REFUND_LOG_DSN"), true)
		if err != nil {
			return err
		}
		defer closeLogDB()
		logDB = logDB.WithContext(ctx)
		logDialect = o.logDialect
	}
	// For an explicitly shared database, the model must reuse its transaction
	// for log evidence too. One connection makes that requirement observable;
	// increasing the pool must never conceal a global-LOG_DB self-deadlock.
	common.SetDatabaseTypes(common.DatabaseType(o.dialect), common.DatabaseType(logDialect))
	common.RedisEnabled = false
	model.DB, model.LOG_DB = db, logDB
	encode := json.NewEncoder(out)
	if o.mode == "status" {
		receipts, err := model.ListMediaPlatformRefunds(ctx, o.userID, o.taskIDs, o.operationID)
		if err != nil {
			return safeModelError(err)
		}
		return encode.Encode(map[string]any{"mode": "status", "database_read_only": true, "operation_id": o.operationID, "receipts": receipts, "cache_state": "not_checked"})
	}
	if o.mode == "inspect" {
		inspection, err := model.InspectMediaPlatformRefund(ctx, o.userID, o.taskIDs, o.authorizationSHA, o.operationID)
		if err != nil {
			return safeModelError(err)
		}
		manifest = &refundManifest{SchemaVersion: 1, OperationID: o.operationID, AuthorizationSHA256: o.authorizationSHA, UserID: o.userID, TaskDBIDs: o.taskIDs, Inspection: inspection}
		if err := validateManifest(manifest, o); err != nil {
			return err
		}
		data, err := common.Marshal(manifest)
		if err != nil || len(data) > maxManifestBytes {
			return errors.New("safe inspection could not be encoded within the manifest bound")
		}
		if err := writePrivateManifest(o.manifestPath, data); err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		return encode.Encode(map[string]any{"mode": "inspect", "database_read_only": true, "manifest": o.manifestPath, "manifest_sha256": hex.EncodeToString(sum[:]), "authorization_sha256": o.authorizationSHA, "operation_id": o.operationID, "task_db_ids": o.taskIDs})
	}
	if o.mode == "invalidate-cache" {
		inputs := slices.Clone(manifest.Inspection.Inputs)
		for i := range inputs {
			inputs[i].ManifestSHA256 = o.manifestSHA
		}
		receipts, err := model.VerifyMediaPlatformRefundReceipts(ctx, inputs)
		if err != nil {
			return safeModelError(err)
		}
		if err := invalidateCommittedCaches(ctx, inputs, receipts); err != nil {
			return err
		}
		return encode.Encode(map[string]any{"mode": "invalidate-cache", "database_read_only": true, "operation_id": o.operationID, "manifest_sha256": o.manifestSHA, "task_db_ids": o.taskIDs, "cache_invalidation_pending": false, "original_user_and_token_cache_absence_verified": true})
	}
	type appliedEntry struct {
		TaskDBID int64                     `json:"task_db_id"`
		Applied  bool                      `json:"applied"`
		Receipt  model.MediaPlatformRefund `json:"receipt"`
	}
	results := make([]appliedEntry, 0, len(manifest.Inspection.Inputs))
	for _, input := range manifest.Inspection.Inputs {
		input.ManifestSHA256 = o.manifestSHA
		result, applyErr := model.ApplyMediaPlatformRefund(ctx, input)
		if applyErr != nil {
			if err := encode.Encode(map[string]any{"mode": "apply", "complete": false, "operation_id": o.operationID, "manifest_sha256": o.manifestSHA, "failed_task_db_id": input.TaskDBID, "results": results, "cache_invalidation_pending": true}); err != nil {
				return errors.New("apply stopped and its partial result could not be written; use status")
			}
			return safeModelError(applyErr)
		}
		if result == nil {
			return errors.New("apply returned no receipt; use status before any further action")
		}
		results = append(results, appliedEntry{TaskDBID: input.TaskDBID, Applied: result.Applied, Receipt: result.Receipt})
	}
	// This command deliberately has no Redis connection or API-process cache.
	// A DB receipt is not a claim that the running gateway's caches were purged.
	return encode.Encode(map[string]any{"mode": "apply", "complete": true, "operation_id": o.operationID, "manifest_sha256": o.manifestSHA, "results": results, "cache_invalidation_pending": true})
}

func safeModelError(err error) error {
	switch {
	case errors.Is(err, model.ErrMediaPlatformRefundConflict):
		return errors.New("original funding or authorization evidence changed; operation stopped")
	case errors.Is(err, model.ErrMediaPlatformRefundClosed):
		return errors.New("original funding is already permanently closed; inspect its receipt")
	case errors.Is(err, gorm.ErrRecordNotFound):
		return errors.New("an exact original record was not found")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return errors.New("operation deadline or cancellation reached; use status")
	default:
		return errors.New("model operation failed; use the exact operation status before retrying")
	}
}
