package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

type platformRefundFixture struct {
	db           *gorm.DB
	input        MediaPlatformRefundInput
	old          Task
	walletBefore int
	tokenBefore  int
}

func newPlatformRefundFixture(t *testing.T, quota int) platformRefundFixture {
	t.Helper()
	dialect := os.Getenv("TEST_MEDIA_PLATFORM_REFUND_DIALECT")
	if dialect == "" {
		dialect = "sqlite"
	}
	var driver gorm.Dialector
	switch dialect {
	case "sqlite":
		driver = sqlite.Open(filepath.Join(t.TempDir(), "synthetic-platform-refund.db") + "?_pragma=busy_timeout(30000)&_txlock=immediate")
	case "mysql":
		require.Contains(t, os.Getenv("TEST_MYSQL_DSN"), "test_")
		driver = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
	case "postgres":
		require.Contains(t, os.Getenv("TEST_POSTGRES_DSN"), "test_")
		driver = postgres.New(postgres.Config{DSN: os.Getenv("TEST_POSTGRES_DSN"), PreferSimpleProtocol: true})
	default:
		t.Fatalf("unexpected disposable dialect %q", dialect)
	}
	db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: fmt.Sprintf("mpr_%d_", time.Now().UnixNano())}, Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	oldDB, oldLog, oldType, oldRedis, oldBatch := DB, LOG_DB, common.MainDatabaseType(), common.RedisEnabled, common.BatchUpdateEnabled
	DB, LOG_DB, common.RedisEnabled, common.BatchUpdateEnabled = db, db, false, false
	common.SetMainDatabaseType(common.DatabaseType(dialect))
	models := append([]any{&User{}, &Token{}, &Channel{}, &Task{}, &H3Account{}, &H3Admission{}, &Log{}}, WalletFundingModels()...)
	require.NoError(t, db.AutoMigrate(models...))
	require.NoError(t, db.AutoMigrate(models...))
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(8)
	t.Cleanup(func() {
		for i := len(models) - 1; i >= 0; i-- {
			require.NoError(t, db.Migrator().DropTable(models[i]))
		}
		require.NoError(t, sqlDB.Close())
		DB, LOG_DB = oldDB, oldLog
		common.SetMainDatabaseType(oldType)
		common.RedisEnabled, common.BatchUpdateEnabled = oldRedis, oldBatch
	})
	user := createWalletFundingUser(t, 0)
	cash := decimal.RequireFromString("80.5")
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return CreditWalletFundingWithTx(tx, user.Id, 1000, WalletFundingPaid, "synthetic-paid-discount", &cash)
	}))
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return CreditWalletFundingWithTx(tx, user.Id, 200, WalletFundingGift, "synthetic-existing-gift", nil)
	}))
	token := Token{UserId: user.Id, Key: "synthetic-owned-api-token", RemainQuota: 5000, UsedQuota: 0}
	require.NoError(t, db.Create(&token).Error)
	channel := Channel{Name: "synthetic-H3", UsedQuota: 70}
	require.NoError(t, db.Create(&channel).Error)
	req := "synthetic-original-media-request"
	require.NoError(t, PrepareWalletFundingRequest(user.Id, req, "relay", "MiniMax-H3", channel.Id))
	funding, err := ApplyWalletFundingTarget(user.Id, req, "relay", quota, true)
	require.NoError(t, err)
	require.NoError(t, db.Model(&token).Updates(map[string]any{"remain_quota": 5000 - quota, "used_quota": quota}).Error)
	require.NoError(t, db.Model(&User{}).Where("id = ?", user.Id).Update("used_quota", 50).Error)
	task := Task{TaskID: "task_synthetic_platform_undelivered", UserId: user.Id, Platform: "35", ChannelId: channel.Id, Status: TaskStatusUnknown, Quota: quota, Properties: Properties{OriginModelName: "MiniMax-H3", UpstreamModelName: "MiniMax-H3", Input: "original reference bytes remain retained"}, PrivateData: TaskPrivateData{BillingSource: "wallet", FundingRequestId: req, TokenId: token.Id, H3AdmissionID: "task_synthetic_platform_undelivered", Key: "synthetic-original-provider-key", Execution: &TaskExecutionSnapshot{RequestID: req}}, Data: common.RawMessage(`{}`)}
	require.NoError(t, db.Create(&task).Error)
	require.NoError(t, db.Create(&H3Account{ID: "synthetic-provider-account", ChannelID: channel.Id, Limit: 4, Occupied: 1}).Error)
	require.NoError(t, db.Create(&H3Admission{ID: task.TaskID, TaskDBID: task.ID, ChannelID: channel.Id, AccountID: "synthetic-provider-account", State: H3Unknown, BillingState: "reserved", SendingAt: 1}).Error)
	require.NoError(t, db.Create(&Log{UserId: user.Id, ChannelId: channel.Id, TokenId: token.Id, RequestId: req, ModelName: "MiniMax-H3", Type: LogTypeError, Other: `{"task_id":"task_synthetic_platform_undelivered","error_code":"fail_to_fetch_task","status_code":"400"}`}).Error)
	var fr WalletFundingRequest
	require.NoError(t, db.Where("user_id = ? AND request_id = ?", user.Id, req).First(&fr).Error)
	var allocations []WalletFundingAllocation
	require.NoError(t, db.Where("funding_request_id = ? AND quota > 0", fr.ID).Find(&allocations).Error)
	frozen := make([]MediaPlatformRefundAllocation, 0, len(allocations))
	for _, a := range allocations {
		var l WalletFundingLot
		require.NoError(t, db.First(&l, a.LotID).Error)
		frozen = append(frozen, MediaPlatformRefundAllocation{a.ID, l.ID, a.Quota, a.CashCNY, l.Source, l.CashKnown})
	}
	digest, err := MediaPlatformRefundAllocationsSHA256(frozen)
	require.NoError(t, err)
	identity, err := MediaPlatformRefundTaskIdentitySHA256(&task)
	require.NoError(t, err)
	keyHash := sha256.Sum256([]byte(token.Key))
	zero, tokenRefund := int64(0), int64(quota)
	input := MediaPlatformRefundInput{TaskDBID: task.ID, TaskID: task.TaskID, UserID: user.Id, TokenID: token.Id, ChannelID: channel.Id, FundingRequestID: req, Purpose: "relay", AuthorizationSHA256: strings.Repeat("a", 64), ManifestSHA256: strings.Repeat("b", 64), ExpectedTaskIdentitySHA256: identity, ExpectedTokenKeySHA256: hex.EncodeToString(keyHash[:]), ExpectedAllocationsSHA256: digest, ExpectedQuota: quota, ExpectedPaidQuota: funding.Total.PaidQuota, ExpectedGiftQuota: funding.Total.GiftQuota, ExpectedCashCNY: funding.Total.CashRevenueCNY.String(), ExpectedOriginalFundingEventID: fr.LastEventID, Accounting: MediaPlatformRefundAccounting{&tokenRefund, &tokenRefund, &zero, &zero}}
	input.OperationID = "95f3c7aa-0302-436b-92eb-be3ff4617c2f"
	evidence, err := mediaPlatformRefundLogEvidence(t.Context(), &task)
	require.NoError(t, err)
	input.ExpectedLogEvidenceSHA256, err = mediaPlatformRefundHash(evidence)
	require.NoError(t, err)
	return platformRefundFixture{db: db, input: input, old: task, walletBefore: 1200 - quota, tokenBefore: 5000 - quota}
}

func platformRefund402Observation(task *Task) *H3CreateObservation {
	task.PrivateData.RouteDigest = strings.Repeat("d", 64)
	task.PrivateData.H3IdentityDigest = h3CredentialDigest(task.PrivateData.Key)
	task.PrivateData.Execution.TaskPlugin = &TaskPluginSnapshot{Key: "hailuo", Version: "synthetic-frozen-original", SourceHash: strings.Repeat("e", 64), APIVersion: 1, Generation: 21}
	return &H3CreateObservation{SchemaVersion: 1, TaskID: task.TaskID, RequestID: task.PrivateData.Execution.RequestID,
		ChannelID: task.ChannelId, RouteDigest: task.PrivateData.RouteDigest, CredentialDigest: task.PrivateData.H3IdentityDigest,
		PluginVersion: task.PrivateData.Execution.TaskPlugin.Version, PluginSourceHash: task.PrivateData.Execution.TaskPlugin.SourceHash, PluginGeneration: 21,
		URL: "https://metaso.cn/api/minimax/v2/video_generation", Method: "POST", HTTPStatus: 402, ReceivedAt: 2,
		BodyBytes: 173, BodySHA256: strings.Repeat("f", 64), BodyComplete: true, ProviderRequestID: "f84db327-0768-4160-a226-c4b6ad0c9489"}
}

func makePlatformRefund402Fixture(t *testing.T, f platformRefundFixture) platformRefundFixture {
	t.Helper()
	f.old.PrivateData.H3CreateObservation = platformRefund402Observation(&f.old)
	require.NoError(t, f.db.Model(&Task{}).Where("id = ?", f.old.ID).Update("private_data", f.old.PrivateData).Error)
	require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Updates(map[string]any{
		"other":               `{"task_id":"` + f.old.TaskID + `","error_code":"fail_to_fetch_task","status_code":"402"}`,
		"upstream_request_id": f.old.PrivateData.H3CreateObservation.ProviderRequestID,
	}).Error)
	inspection, err := InspectMediaPlatformRefund(t.Context(), f.input.UserID, []int64{f.old.ID}, f.input.AuthorizationSHA256, f.input.OperationID)
	require.NoError(t, err)
	require.Len(t, inspection.Inputs, 1)
	manifestSHA := f.input.ManifestSHA256
	f.input = inspection.Inputs[0]
	f.input.ManifestSHA256 = manifestSHA
	return f
}

func TestMediaPlatformRefund402ObservationBoundary(t *testing.T) {
	base := func() (Task, Log) {
		task := Task{TaskID: "task_synthetic_402", Platform: "35", ChannelId: 21, Properties: Properties{OriginModelName: "MiniMax-H3", UpstreamModelName: "MiniMax-H3"}, PrivateData: TaskPrivateData{
			Key: "synthetic-original-402-key", H3AdmissionID: "task_synthetic_402", BillingSource: "wallet", FundingRequestId: "synthetic-original-402-request",
			Execution: &TaskExecutionSnapshot{RequestID: "synthetic-original-402-request"}}, Data: common.RawMessage(`{}`)}
		task.PrivateData.H3CreateObservation = platformRefund402Observation(&task)
		return task, Log{UpstreamRequestId: task.PrivateData.H3CreateObservation.ProviderRequestID}
	}
	task, log := base()
	digest, err := mediaPlatformRefund402ObservationSHA(&task, &log)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{64}$`, digest)
	assert.Empty(t, task.PrivateData.H3CreateObservation.ErrorType, "historical missing provider type must remain missing")
	for _, tc := range []struct {
		name   string
		mutate func(*Task, *Log)
	}{
		{"missing observation", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation = nil }},
		{"403 is not eligible", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.HTTPStatus = 403 }},
		{"incomplete body", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.BodyComplete = false }},
		{"empty body", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.BodyBytes = 0 }},
		{"oversized body", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.BodyBytes = 4097 }},
		{"wrong original request", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.RequestID = "different-request" }},
		{"wrong funded request", func(t *Task, _ *Log) { t.PrivateData.FundingRequestId = "different-funding" }},
		{"wrong channel", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.ChannelID++ }},
		{"wrong route", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.RouteDigest = strings.Repeat("a", 64) }},
		{"wrong credential", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.CredentialDigest = strings.Repeat("a", 64) }},
		{"wrong plugin", func(t *Task, _ *Log) { t.PrivateData.H3CreateObservation.PluginGeneration++ }},
		{"wrong provider correlation", func(_ *Task, l *Log) { l.UpstreamRequestId = "f07ceaf3-640b-434f-b62c-499b85d952c7" }},
		{"missing provider correlation", func(_ *Task, l *Log) { l.UpstreamRequestId = "" }},
		{"provider ID must be UUID", func(t *Task, l *Log) {
			t.PrivateData.H3CreateObservation.ProviderRequestID, l.UpstreamRequestId = "not-a-uuid", "not-a-uuid"
		}},
		{"typed refusal uses normal recovery", func(t *Task, _ *Log) {
			t.PrivateData.H3CreateObservation.ErrorType = "insufficient_balance_error"
			t.PrivateData.H3CreateObservation.ErrorHTTPCode = 402
		}},
		{"accepted task ID", func(t *Task, _ *Log) { t.PrivateData.UpstreamTaskID = "accepted-original" }},
		{"result already exists", func(t *Task, _ *Log) { t.PrivateData.ResultURL = "https://invalid.example/original.mp4" }},
		{"contradictory response payload", func(t *Task, _ *Log) { t.Data = common.RawMessage(`{"id":"accepted-original"}`) }},
		{"contradictory plugin payload", func(t *Task, _ *Log) { t.PrivateData.PluginState = common.RawMessage(`{"id":"accepted-original"}`) }},
		{"charged error is not zero usage", func(_ *Task, l *Log) { l.Quota = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, log := base()
			tc.mutate(&task, &log)
			_, err := mediaPlatformRefund402ObservationSHA(&task, &log)
			assert.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
		})
	}
}

func TestMediaPlatformRefundDatabase(t *testing.T) {
	t.Run("historical_untyped_402_paid_return_preserves_unknown_and_original_evidence", func(t *testing.T) {
		f := makePlatformRefund402Fixture(t, newPlatformRefundFixture(t, 300))
		originalPrivate, err := common.Marshal(f.old.PrivateData)
		require.NoError(t, err)
		inspection, err := InspectMediaPlatformRefund(t.Context(), f.input.UserID, []int64{f.old.ID}, f.input.AuthorizationSHA256, f.input.OperationID)
		require.NoError(t, err)
		require.Len(t, inspection.Evidence, 1)
		assert.Equal(t, 402, inspection.Evidence[0].OriginalHTTPStatus)
		assert.Regexp(t, `^[0-9a-f]{64}$`, inspection.Evidence[0].OriginalCreateObservationSHA256)
		raw, err := common.Marshal(inspection)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), f.old.PrivateData.Key)
		assert.NotContains(t, string(raw), f.old.PrivateData.H3CreateObservation.ProviderRequestID)
		result, err := ApplyMediaPlatformRefund(t.Context(), f.input)
		require.NoError(t, err)
		require.True(t, result.Applied)
		assert.Equal(t, MediaPlatformUndeliveredRefunded, result.Receipt.Resolution)
		assert.Equal(t, string(TaskStatusUnknown), result.Receipt.ProviderStatusAtRefund)
		var task Task
		require.NoError(t, f.db.First(&task, f.old.ID).Error)
		assert.EqualValues(t, TaskStatusUnknown, task.Status)
		assert.Zero(t, task.Quota)
		retainedPrivate, err := common.Marshal(task.PrivateData)
		require.NoError(t, err)
		assert.Equal(t, originalPrivate, retainedPrivate)
		var user User
		require.NoError(t, f.db.First(&user, f.input.UserID).Error)
		assert.Equal(t, 1200, user.Quota)
		assert.Equal(t, 50, user.UsedQuota)
		verified, err := VerifyMediaPlatformRefundReceipts(t.Context(), []MediaPlatformRefundInput{f.input})
		require.NoError(t, err)
		require.Len(t, verified, 1)
		again, err := ApplyMediaPlatformRefund(t.Context(), f.input)
		require.NoError(t, err)
		assert.False(t, again.Applied)
		assert.Equal(t, result.Receipt.ID, again.Receipt.ID)
		stale := f.old
		stale.Progress = "40%"
		_, err = UpdateH3TaskWithStatus(t.Context(), &stale, TaskStatusUnknown, false)
		require.NoError(t, err)
		require.NoError(t, f.db.First(&task, f.old.ID).Error)
		assert.Zero(t, task.Quota, "a late original snapshot must not reinstate the reservation")
		_, err = ApplyWalletFundingTarget(f.input.UserID, f.input.FundingRequestID, "relay", 1, true)
		assert.ErrorIs(t, err, ErrMediaPlatformRefundClosed)
	})
	t.Run("historical_402_mixed_gift_is_not_paid_return_eligibility", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 1100)
		f.old.PrivateData.H3CreateObservation = platformRefund402Observation(&f.old)
		require.NoError(t, f.db.Model(&Task{}).Where("id = ?", f.old.ID).Update("private_data", f.old.PrivateData).Error)
		require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Updates(map[string]any{
			"other":               `{"task_id":"` + f.old.TaskID + `","error_code":"fail_to_fetch_task","status_code":402}`,
			"upstream_request_id": f.old.PrivateData.H3CreateObservation.ProviderRequestID,
		}).Error)
		_, err := InspectMediaPlatformRefund(t.Context(), f.input.UserID, []int64{f.old.ID}, f.input.AuthorizationSHA256, f.input.OperationID)
		require.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
		identity, err := MediaPlatformRefundTaskIdentitySHA256(&f.old)
		require.NoError(t, err)
		evidence, err := mediaPlatformRefundLogEvidence(t.Context(), &f.old)
		require.NoError(t, err)
		f.input.ExpectedTaskIdentitySHA256 = identity
		f.input.ExpectedLogEvidenceSHA256, err = mediaPlatformRefundHash(evidence)
		require.NoError(t, err)
		_, err = ApplyMediaPlatformRefund(t.Context(), f.input)
		require.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
		var n int64
		require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&n).Error)
		assert.Zero(t, n)
	})
	t.Run("historical_402_ineligible_accounting_remains_unmodified", func(t *testing.T) {
		for _, kind := range []string{"403", "missing-observation", "wrong-provider", "consume", "refund", "charged-error", "contradictory-error"} {
			t.Run(kind, func(t *testing.T) {
				f := makePlatformRefund402Fixture(t, newPlatformRefundFixture(t, 300))
				switch kind {
				case "403":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("other", `{"task_id":"`+f.old.TaskID+`","error_code":"fail_to_fetch_task","status_code":403}`).Error)
				case "missing-observation":
					f.old.PrivateData.H3CreateObservation = nil
					require.NoError(t, f.db.Model(&Task{}).Where("id = ?", f.old.ID).Update("private_data", f.old.PrivateData).Error)
				case "wrong-provider":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("upstream_request_id", "fd2a3002-6d6c-4c3e-9a97-6dd1e26caf91").Error)
				case "consume", "refund":
					typ := LogTypeConsume
					if kind == "refund" {
						typ = LogTypeRefund
					}
					require.NoError(t, f.db.Create(&Log{UserId: f.input.UserID, RequestId: f.input.FundingRequestID, Type: typ, Quota: 1}).Error)
				case "charged-error":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("quota", 1).Error)
				case "contradictory-error":
					require.NoError(t, f.db.Create(&Log{UserId: f.input.UserID, ChannelId: f.old.ChannelId, TokenId: f.input.TokenID, RequestId: f.input.FundingRequestID, ModelName: "MiniMax-H3", Type: LogTypeError,
						Other: `{"task_id":"` + f.old.TaskID + `","error_code":"different_error","status_code":503}`}).Error)
				}
				_, err := InspectMediaPlatformRefund(t.Context(), f.input.UserID, []int64{f.old.ID}, f.input.AuthorizationSHA256, f.input.OperationID)
				require.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
				_, err = ApplyMediaPlatformRefund(t.Context(), f.input)
				require.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
				var n int64
				require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&n).Error)
				assert.Zero(t, n)
				var user User
				require.NoError(t, f.db.First(&user, f.input.UserID).Error)
				assert.Equal(t, f.walletBefore, user.Quota)
			})
		}
	})
	t.Run("historical_402_same_manifest_concurrent_returns_once", func(t *testing.T) {
		f := makePlatformRefund402Fixture(t, newPlatformRefundFixture(t, 300))
		var wg sync.WaitGroup
		results, errs := make(chan *MediaPlatformRefundResult, 8), make(chan error, 8)
		for range 8 {
			wg.Go(func() { r, err := ApplyMediaPlatformRefund(t.Context(), f.input); results <- r; errs <- err })
		}
		wg.Wait()
		close(results)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		applied := 0
		for result := range results {
			if result.Applied {
				applied++
			}
		}
		assert.Equal(t, 1, applied)
		var n int64
		require.NoError(t, f.db.Model(&WalletFundingEvent{}).Where("purpose = ?", "relay").Count(&n).Error)
		assert.EqualValues(t, 2, n)
	})
	t.Run("readonly_inspection_same_log_pool_one_then_exact_apply", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 300)
		conn, err := f.db.DB()
		require.NoError(t, err)
		conn.SetMaxOpenConns(1)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		inspection, err := InspectMediaPlatformRefund(ctx, f.input.UserID, []int64{f.old.ID}, f.input.AuthorizationSHA256, f.input.OperationID)
		require.NoError(t, err)
		require.Len(t, inspection.Inputs, 1)
		require.Len(t, inspection.Evidence, 1)
		assert.Empty(t, inspection.Inputs[0].ManifestSHA256)
		expected := f.input
		expected.ManifestSHA256 = ""
		assert.Equal(t, expected, inspection.Inputs[0])
		var n int64
		require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&n).Error)
		assert.Zero(t, n)
		raw, err := common.Marshal(inspection)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "synthetic-owned-api-token")
		assert.NotContains(t, string(raw), "synthetic-original-provider-key")
		inspection.Inputs[0].ManifestSHA256 = f.input.ManifestSHA256
		result, err := ApplyMediaPlatformRefund(ctx, inspection.Inputs[0])
		require.NoError(t, err)
		require.True(t, result.Applied)
		status, err := ListMediaPlatformRefunds(ctx, f.input.UserID, []int64{f.old.ID}, f.input.OperationID)
		require.NoError(t, err)
		require.Len(t, status, 1)
		assert.Equal(t, result.Receipt.ID, status[0].ID)
		verified, err := VerifyMediaPlatformRefundReceipts(ctx, inspection.Inputs)
		require.NoError(t, err)
		require.Len(t, verified, 1)
		wrong := append([]MediaPlatformRefundInput(nil), inspection.Inputs...)
		wrong[0].ManifestSHA256 = strings.Repeat("c", 64)
		_, err = VerifyMediaPlatformRefundReceipts(ctx, wrong)
		assert.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
		require.NoError(t, f.db.Model(&WalletFundingRequest{}).Where("id = ?", verified[0].FundingRequestRowID).Update("platform_refund_receipt_id", 0).Error)
		_, err = VerifyMediaPlatformRefundReceipts(ctx, inspection.Inputs)
		assert.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
	})
	t.Run("accounting_unknown_or_later_consume_log_refuses_without_side_effect", func(t *testing.T) {
		for _, kind := range []string{"missing-error", "consume", "refund", "wrong-request", "wrong-token", "wrong-status", "log-digest"} {
			t.Run(kind, func(t *testing.T) {
				f := newPlatformRefundFixture(t, 300)
				switch kind {
				case "missing-error":
					require.NoError(t, f.db.Where("type = ?", LogTypeError).Delete(&Log{}).Error)
				case "consume", "refund":
					typ := LogTypeConsume
					if kind == "refund" {
						typ = LogTypeRefund
					}
					require.NoError(t, f.db.Create(&Log{UserId: f.input.UserID, Type: typ, RequestId: "other-original-request", Other: `{"task_id":"` + f.old.TaskID + `"}`}).Error)
				case "wrong-request":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("request_id", "wrong-local-request").Error)
				case "wrong-token":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("token_id", 999).Error)
				case "wrong-status":
					require.NoError(t, f.db.Model(&Log{}).Where("type = ?", LogTypeError).Update("other", `{"task_id":"`+f.old.TaskID+`","error_code":"fail_to_fetch_task","status_code":503}`).Error)
				case "log-digest":
					f.input.ExpectedLogEvidenceSHA256 = strings.Repeat("c", 64)
				}
				_, err := ApplyMediaPlatformRefund(t.Context(), f.input)
				require.Error(t, err)
				var n int64
				require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&n).Error)
				assert.Zero(t, n)
			})
		}
	})
	t.Run("original_cash_discount_and_gift_sources_replay_and_no_recharge", func(t *testing.T) {
		for _, quota := range []int{300, 1100} {
			t.Run(fmt.Sprint(quota), func(t *testing.T) {
				f := newPlatformRefundFixture(t, quota)
				originalPrivate, _ := common.Marshal(f.old.PrivateData)
				result, err := ApplyMediaPlatformRefund(t.Context(), f.input)
				require.NoError(t, err)
				require.True(t, result.Applied)
				assert.Equal(t, MediaPlatformUndeliveredRefunded, result.Receipt.Resolution)
				assert.Equal(t, f.input.ExpectedCashCNY, result.Receipt.OriginalCashCNY)
				var task Task
				require.NoError(t, f.db.First(&task, f.old.ID).Error)
				assert.Zero(t, task.Quota)
				assert.EqualValues(t, TaskStatusUnknown, task.Status)
				assert.Equal(t, f.old.Data, task.Data)
				afterPrivate, _ := common.Marshal(task.PrivateData)
				assert.Equal(t, originalPrivate, afterPrivate)
				var user User
				require.NoError(t, f.db.First(&user, f.input.UserID).Error)
				assert.Equal(t, 1200, user.Quota)
				assert.Equal(t, 50, user.UsedQuota)
				var token Token
				require.NoError(t, f.db.First(&token, f.input.TokenID).Error)
				assert.Equal(t, 5000, token.RemainQuota)
				assert.Zero(t, token.UsedQuota)
				var channel Channel
				require.NoError(t, f.db.First(&channel, f.input.ChannelID).Error)
				assert.EqualValues(t, 70, channel.UsedQuota)
				var admission H3Admission
				require.NoError(t, f.db.First(&admission, "id = ?", f.old.TaskID).Error)
				assert.Equal(t, H3Unknown, admission.State)
				assert.Equal(t, "reserved", admission.BillingState)
				again, err := ApplyMediaPlatformRefund(t.Context(), f.input)
				require.NoError(t, err)
				assert.False(t, again.Applied)
				assert.Equal(t, result.Receipt.ID, again.Receipt.ID)
				different := f.input
				different.ManifestSHA256 = strings.Repeat("d", 64)
				_, err = ApplyMediaPlatformRefund(t.Context(), different)
				assert.ErrorIs(t, err, ErrMediaPlatformRefundConflict)
				var events []WalletFundingEvent
				require.NoError(t, f.db.Where("purpose = ?", "relay").Order("id ASC").Find(&events).Error)
				require.Len(t, events, 2)
				assert.EqualValues(t, -quota, events[1].DeltaQuota)
				assert.Equal(t, "0", decimal.RequireFromString(events[0].KnownCashRevenueCNY).Add(decimal.RequireFromString(events[1].KnownCashRevenueCNY)).String())
				_, err = ApplyWalletFundingTarget(f.input.UserID, f.input.FundingRequestID, "relay", 1, true)
				assert.ErrorIs(t, err, ErrMediaPlatformRefundClosed)
			})
		}
	})
	t.Run("closure_receipt_remains_authoritative_after_log_retention_or_provider_progress", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 300)
		first, err := ApplyMediaPlatformRefund(t.Context(), f.input)
		require.NoError(t, err)
		require.NoError(t, f.db.Where("type = ?", LogTypeError).Delete(&Log{}).Error)
		progress := f.old
		progress.Status = TaskStatusSuccess
		progress.PrivateData.UpstreamTaskID = "synthetic-late-original-provider-id"
		_, err = UpdateH3TaskWithStatus(t.Context(), &progress, TaskStatusUnknown, false)
		require.NoError(t, err)
		again, err := ApplyMediaPlatformRefund(t.Context(), f.input)
		require.NoError(t, err)
		assert.False(t, again.Applied)
		assert.Equal(t, first.Receipt.ID, again.Receipt.ID)
		var current Task
		require.NoError(t, f.db.First(&current, f.old.ID).Error)
		assert.Zero(t, current.Quota)
		assert.EqualValues(t, TaskStatusSuccess, current.Status)
	})
	t.Run("unclosed_original_task_writers_remain_compatible", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 300)
		stale := f.old
		stale.Progress = "40%"
		require.NoError(t, stale.Update())
		stale.Quota = 350
		require.NoError(t, stale.UpdateQuota())
		var current Task
		require.NoError(t, f.db.First(&current, stale.ID).Error)
		assert.Equal(t, 350, current.Quota)
		stale.Quota = 300
		_, err := stale.UpdateWithStatus(TaskStatusUnknown)
		require.NoError(t, err)
		var receipts int64
		require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&receipts).Error)
		assert.Zero(t, receipts)
	})
	t.Run("all_stale_task_writers_keep_zero_quota", func(t *testing.T) {
		for _, writer := range []string{"update", "quota", "cas", "h3-cas", "complete", "reservation"} {
			t.Run(writer, func(t *testing.T) {
				f := newPlatformRefundFixture(t, 300)
				_, err := ApplyMediaPlatformRefund(t.Context(), f.input)
				require.NoError(t, err)
				stale := f.old
				switch writer {
				case "update":
					err = stale.Update()
				case "quota":
					err = stale.UpdateQuota()
				case "cas":
					_, err = stale.UpdateWithStatus(TaskStatusUnknown)
				case "h3-cas":
					_, err = UpdateH3TaskWithStatus(t.Context(), &stale, TaskStatusUnknown, false)
				case "complete":
					err = CompleteH3Submission(t.Context(), &stale, false)
				case "reservation":
					err = SaveH3BillingReservation(t.Context(), &stale)
				}
				if writer == "reservation" {
					assert.ErrorIs(t, err, ErrMediaPlatformRefundClosed)
				} else {
					require.NoError(t, err)
				}
				var current Task
				require.NoError(t, f.db.First(&current, stale.ID).Error)
				assert.Zero(t, current.Quota)
				var admission H3Admission
				require.NoError(t, f.db.First(&admission, "id = ?", stale.TaskID).Error)
				assert.Equal(t, "reserved", admission.BillingState)
			})
		}
	})
	t.Run("closed_complete_ignores_stale_snapshot_without_reactivating_provider", func(t *testing.T) {
		for _, terminal := range []bool{false, true} {
			t.Run(fmt.Sprint(terminal), func(t *testing.T) {
				f := newPlatformRefundFixture(t, 300)
				_, err := ApplyMediaPlatformRefund(t.Context(), f.input)
				require.NoError(t, err)
				if terminal {
					require.NoError(t, f.db.Model(&Task{}).Where("id = ?", f.old.ID).Update("status", TaskStatusSuccess).Error)
				}
				const callback = "platform_refund_stale_complete_writes"
				writes := 0
				require.NoError(t, f.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
					if tx.Statement.Table == f.db.NamingStrategy.TableName("Task") || tx.Statement.Table == f.db.NamingStrategy.TableName("H3Admission") {
						writes++
					}
				}))
				stale := f.old
				err = CompleteH3Submission(t.Context(), &stale, false)
				require.NoError(t, f.db.Callback().Update().Remove(callback))
				require.NoError(t, err)
				assert.Zero(t, writes)
				var current Task
				require.NoError(t, f.db.First(&current, f.old.ID).Error)
				assert.Zero(t, current.Quota)
				if terminal {
					assert.EqualValues(t, TaskStatusSuccess, current.Status)
				} else {
					assert.EqualValues(t, TaskStatusUnknown, current.Status)
				}
				var admission H3Admission
				require.NoError(t, f.db.Where("id = ?", f.old.TaskID).First(&admission).Error)
				assert.Equal(t, H3Unknown, admission.State)
				assert.Equal(t, "reserved", admission.BillingState)
			})
		}
	})
	t.Run("mismatched_frozen_input_rolls_back", func(t *testing.T) {
		for _, field := range []string{"owner", "token", "quota", "cash", "allocations", "identity", "token-key", "missing-explicit-zero"} {
			t.Run(field, func(t *testing.T) {
				f := newPlatformRefundFixture(t, 300)
				input := f.input
				switch field {
				case "owner":
					input.UserID++
				case "token":
					input.TokenID++
				case "quota":
					input.ExpectedQuota++
				case "cash":
					input.ExpectedCashCNY = "0.01"
				case "allocations":
					input.ExpectedAllocationsSHA256 = strings.Repeat("c", 64)
				case "identity":
					input.ExpectedTaskIdentitySHA256 = strings.Repeat("c", 64)
				case "token-key":
					input.ExpectedTokenKeySHA256 = strings.Repeat("c", 64)
				case "missing-explicit-zero":
					input.Accounting.UserUsedQuotaReversal = nil
				}
				_, err := ApplyMediaPlatformRefund(t.Context(), input)
				require.Error(t, err)
				var count int64
				require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&count).Error)
				assert.Zero(t, count)
				var u User
				require.NoError(t, f.db.First(&u, f.input.UserID).Error)
				assert.Equal(t, f.walletBefore, u.Quota)
			})
		}
	})
	t.Run("concurrent_same_manifest_refunds_once", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 300)
		var wg sync.WaitGroup
		results := make(chan *MediaPlatformRefundResult, 8)
		errs := make(chan error, 8)
		for range 8 {
			wg.Go(func() { r, e := ApplyMediaPlatformRefund(context.Background(), f.input); results <- r; errs <- e })
		}
		wg.Wait()
		close(results)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		applied := 0
		for r := range results {
			if r.Applied {
				applied++
			}
		}
		assert.Equal(t, 1, applied)
		var n int64
		require.NoError(t, f.db.Model(&WalletFundingEvent{}).Where("purpose = ?", "relay").Count(&n).Error)
		assert.EqualValues(t, 2, n)
	})
	t.Run("failure_before_commit_never_certifies_refund", func(t *testing.T) {
		f := newPlatformRefundFixture(t, 300)
		require.NoError(t, f.db.Callback().Update().Before("gorm:update").Register("platform_refund_synthetic_failure", func(tx *gorm.DB) {
			if tx.Statement.Table == f.db.NamingStrategy.TableName("Token") {
				tx.AddError(fmt.Errorf("synthetic token write uncertainty"))
			}
		}))
		_, err := ApplyMediaPlatformRefund(t.Context(), f.input)
		require.Error(t, err)
		require.NoError(t, f.db.Callback().Update().Remove("platform_refund_synthetic_failure"))
		var n int64
		require.NoError(t, f.db.Model(&MediaPlatformRefund{}).Count(&n).Error)
		assert.Zero(t, n)
		require.NoError(t, f.db.Model(&WalletFundingEvent{}).Where("purpose = ?", "relay").Count(&n).Error)
		assert.EqualValues(t, 1, n)
		var current Task
		require.NoError(t, f.db.First(&current, f.old.ID).Error)
		assert.EqualValues(t, TaskStatusUnknown, current.Status)
		assert.Equal(t, f.old.Quota, current.Quota)
	})
}
