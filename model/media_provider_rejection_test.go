package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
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
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

const noFundsBody = `{"code":"quota_not_enough","message":"账户余额不足. 请充值后重试.","data":null}`
const noRouteBody = `{"error":{"code":"pinned_channel_unavailable","type":"pinned_channel_unavailable","message":"指定渠道已下架或不适用当前模型 foo-1, 本次未生成未扣费, 请重新选择渠道","reason":"graylisted","transient":true,"param":null}}`
const noBalanceBody = `{"error":{"code":"insufficient_funds","type":"insufficient_funds","message":"wallet balance insufficient for video seedance-2-0 (本次需预留约 ⚡1.20)"}}`

func TestProviderDeclineEvidence(t *testing.T) {
	require.False(t, isConfirmedCreateRefusal("ycapi", MediaImage, 402, noBalanceBody))
	require.True(t, isConfirmedCreateRefusal("ycapi", MediaImage, 402, strings.Replace(noBalanceBody, "for video ", "for image ", 1)))
	for _, c := range []struct {
		k      string
		status int
		body   string
		good   bool
	}{
		{"toapis-image", 403, noFundsBody, true},
		{"ycapi", 402, noBalanceBody, true},
		{"ycapi", 422, noRouteBody, true},
		{"ycapi", 422, strings.Replace(noRouteBody, `,"reason":"graylisted","transient":true,"param":null`, "", 1), true},
		{"ycapi", 422, strings.Replace(noRouteBody, "graylisted", "accepted", 1), false},
		{"ycapi", 422, strings.Replace(noRouteBody, `"param":null`, `"param":null,"result":"yes"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"error"`, `"error":{"id":"accepted"},"error"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"message"`, `"m\u0065ssage":"queued","message"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, `"message"`, `"status":"accepted","message"`, 1), false},
		{"ycapi", 402, strings.Replace(noBalanceBody, "1.20", "-200", 1), false},
		{"ycapi", 402, noBalanceBody + "{}", false},
		{"ycapi", 402, noBalanceBody + "\x00", false},
		{"ycapi", 500, noBalanceBody, false},
		{"ycapi", 402, noRouteBody, false},
		{"toapis-image", 403, strings.Replace(noFundsBody, "null", `{"task_id":"abc"}`, 1), false},
		{"toapis-image", 403, strings.Replace(noFundsBody, "账户余额不足", "queued", 1), false},
		{"toapis-image", 403, strings.Replace(noFundsBody, `"data"`, `"data":1,"data"`, 1), false},
		{"toapis-image", 403, noFundsBody + strings.Repeat(" ", 4096), false},
		{"toapis-image", 202, noFundsBody, false},
		{"codebloom-image", 403, noFundsBody, false},
	} {
		require.Equal(t, c.good, isConfirmedCreateRefusal(c.k, MediaVideo, c.status, c.body), c.body)
	}
}
func TestProviderDeclineTaskBound(t *testing.T) {
	p := TaskPluginSnapshot{Key: "toapis-image", Version: "1.2.2", SourceHash: ToAPIsImageRejectionSourceHash, Generation: 7, APIVersion: 1}
	task := Task{Platform: "toapis-image", TaskID: "task_original", PrivateData: TaskPrivateData{Key: "synthetic", TokenId: 9, MediaKind: MediaImage, MediaAdmissionID: "task_original", RouteDigest: "r", BillingSource: "wallet", FundingRequestId: "original", Execution: &TaskExecutionSnapshot{RequestID: "original", TaskPlugin: &p}}, Properties: Properties{UpstreamModelName: "image"}}
	h := sha256.Sum256([]byte(noFundsBody))
	evidence := MediaCreateRejection{TaskID: task.TaskID, TokenID: 9, FundingSource: "wallet", FundingRequestID: "original", RequestID: "original", RouteDigest: "r", PluginVersion: p.Version, PluginGeneration: p.Generation, PluginSourceHash: p.SourceHash, AccountIdentityDigest: mediaIdentityDigest(task.PrivateData.Key, MediaImage), UpstreamModel: "image", SchemaVersion: 2, Method: "POST", URL: "https://toapis.cn/v1/images/generations", HTTPStatus: 403, Body: noFundsBody, BodySHA256: hex.EncodeToString(h[:])}
	require.True(t, validMediaCreateRejection(&task, &evidence))
	for _, mutate := range []func(*MediaCreateRejection){
		func(m *MediaCreateRejection) { m.Method = "GET" }, func(m *MediaCreateRejection) { m.HTTPStatus = 500 }, func(m *MediaCreateRejection) { m.URL += "?q=1" }, func(m *MediaCreateRejection) { m.PluginGeneration++ }, func(m *MediaCreateRejection) { m.RequestID = "wrong" }, func(m *MediaCreateRejection) { m.PluginSourceHash = "wrong" }, func(m *MediaCreateRejection) { m.TokenID++ }, func(m *MediaCreateRejection) { m.AccountIdentityDigest = "other" }, func(m *MediaCreateRejection) { m.BodySHA256 = "" }, func(m *MediaCreateRejection) { m.SchemaVersion = 1 },
	} {
		m := evidence
		mutate(&m)
		require.False(t, validMediaCreateRejection(&task, &m))
	}
	for _, mutate := range []func(*Task){
		func(m *Task) { m.PrivateData.UpstreamTaskID = "accepted" }, func(m *Task) { m.PrivateData.ResultDiscarded = true }, func(m *Task) { m.Data = []byte(`{"image":"ok"}`) }, func(m *Task) { m.PrivateData.ResultURL = "result" }, func(m *Task) { m.PrivateData.MediaKind = MediaVideo }, func(m *Task) { m.PrivateData.Key = "swapped" },
	} {
		m := task
		mutate(&m)
		require.False(t, validMediaCreateRejection(&m, &evidence))
	}
	// Each immutable YC producer remains bound to its own source. A new
	// parameter manifest must not make definite refusals silently unknown.
	for _, tc := range []struct {
		version, source string
		valid           bool
	}{
		{"1.0.5", YCAPIRejectionSourceHash, true},
		{"1.0.7", YCAPIParameterRejectionSourceHash, true},
		{"1.0.8", YCAPIThreeParameterRejectionSourceHash, true},
		{"1.0.9", YCAPISixParameterRejectionSourceHash, true},
		{"1.0.10", YCAPIFiveImageRejectionSourceHash, true},
		{"1.0.10", YCAPISixParameterRejectionSourceHash, false},
		{"1.0.11", YCAPIFiveImageRejectionSourceHash, false},
		{"1.0.9", YCAPIFiveImageRejectionSourceHash, false},
		{"1.0.9", YCAPIThreeParameterRejectionSourceHash, false},
		{"1.0.8", YCAPISixParameterRejectionSourceHash, false},
		{"1.0.9", strings.Repeat("0", 64), false},
		{"1.0.8", YCAPIParameterRejectionSourceHash, false},
		{"1.0.7", YCAPIThreeParameterRejectionSourceHash, false},
		{"1.0.8", strings.Repeat("0", 64), false},
		{"1.0.6", YCAPIParameterRejectionSourceHash, false},
		{"1.0.7", YCAPIRejectionSourceHash, false},
		{"1.0.5", YCAPIParameterRejectionSourceHash, false},
		{"1.0.7", strings.Repeat("0", 64), false},
	} {
		t.Run("ycapi-"+tc.version+"-"+tc.source[:8], func(t *testing.T) {
			producer := TaskPluginSnapshot{Key: "ycapi", Version: tc.version, SourceHash: tc.source, Generation: 7, APIVersion: 1}
			original := task
			original.Platform = "ycapi"
			original.PrivateData.MediaKind = MediaVideo
			original.Properties.UpstreamModelName = "seedance-2-0"
			original.PrivateData.Execution = &TaskExecutionSnapshot{RequestID: "original", TaskPlugin: &producer}
			proof := evidence
			proof.UpstreamModel = original.Properties.UpstreamModelName
			proof.URL, proof.HTTPStatus, proof.Body = "https://ycapi.token6688.com/api/v1/model-runtime/invoke", 402, noBalanceBody
			proof.PluginVersion, proof.PluginSourceHash = tc.version, tc.source
			proof.AccountIdentityDigest = mediaIdentityDigest(original.PrivateData.Key, MediaVideo)
			h := sha256.Sum256([]byte(proof.Body))
			proof.BodySHA256 = hex.EncodeToString(h[:])
			require.Equal(t, tc.valid, validMediaCreateRejection(&original, &proof))
			original.PrivateData.UpstreamTaskID = "already-accepted-original"
			require.False(t, validMediaCreateRejection(&original, &proof))
		})
	}
}

// This is a fresh persisted-state contract, not a supplier request or a
// historical-task refund. Run the identical cases with the existing
// TEST_MEDIA_CAPACITY_DIALECT (or TEST_WALLET_FUNDING_DIALECT) and test DSNs.
func TestProviderDeclineOriginalFundingDatabase(t *testing.T) {
	kind := os.Getenv("TEST_MEDIA_CAPACITY_DIALECT")
	if kind == "" {
		kind = os.Getenv("TEST_WALLET_FUNDING_DIALECT")
	}
	if kind == "" {
		kind = "sqlite"
	}
	var driver gorm.Dialector
	switch kind {
	case "sqlite":
		// One connection keeps this completely new SQLite database in memory.
		driver = sqlite.Open(":memory:")
	case "mysql":
		require.NotEmpty(t, os.Getenv("TEST_MYSQL_DSN"))
		driver = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
	case "postgres":
		require.NotEmpty(t, os.Getenv("TEST_POSTGRES_DSN"))
		driver = postgres.New(postgres.Config{DSN: os.Getenv("TEST_POSTGRES_DSN"), PreferSimpleProtocol: true})
	default:
		t.Fatalf("unsupported dialect %s", kind)
	}
	db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: fmt.Sprintf("pr_%d_", time.Now().UnixNano())}, Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldLog, oldType, oldLogType := DB, LOG_DB, common.MainDatabaseType(), common.LogDatabaseType()
	oldRedis, oldBatch := common.RedisEnabled, common.BatchUpdateEnabled
	DB, LOG_DB, common.RedisEnabled, common.BatchUpdateEnabled = db, db, false, false
	common.SetDatabaseTypes(common.DatabaseType(kind), common.DatabaseType(kind))
	initCol()
	models := append([]any{&User{}, &Token{}, &Task{}, &Option{}, &MediaPool{}, &MediaAdmission{}, &MediaHistoricalReconciliation{}}, WalletFundingModels()...)
	t.Cleanup(func() {
		defer func() {
			DB, LOG_DB, common.RedisEnabled, common.BatchUpdateEnabled = oldDB, oldLog, oldRedis, oldBatch
			common.SetDatabaseTypes(oldType, oldLogType)
			initCol()
			assert.NoError(t, sqlDB.Close())
		}()
		for i := len(models) - 1; i >= 0; i-- {
			assert.NoError(t, db.Migrator().DropTable(models[i]))
		}
	})
	require.NoError(t, db.AutoMigrate(models...))
	require.NoError(t, MigrateMediaAdmission(db))
	query := "SELECT version()"
	if kind == "sqlite" {
		query = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, db.Raw(query).Scan(&version).Error)
	t.Logf("provider decline original funding database: %s %s", kind, version)

	// Hash every physical column in every migrated table. In particular, do
	// not omit capacity_released_at or any existing cash/attribution fields.
	snapshot := func(t *testing.T) map[string]string {
		t.Helper()
		hashes := make(map[string]string, len(models))
		for _, entity := range models {
			statement := &gorm.Statement{DB: db}
			require.NoError(t, statement.Parse(entity))
			require.NotEmpty(t, statement.Schema.PrimaryFields)
			rows := make([]map[string]any, 0)
			query := db.Model(entity).Unscoped().Select("*")
			for _, field := range statement.Schema.PrimaryFields {
				query = query.Order(clause.OrderByColumn{Column: clause.Column{Name: field.DBName}})
			}
			require.NoError(t, query.Find(&rows).Error)
			raw, err := common.Marshal(rows)
			require.NoError(t, err)
			h := sha256.Sum256(raw)
			hashes[statement.Schema.Table] = hex.EncodeToString(h[:])
		}
		return hashes
	}

	for _, scenario := range []string{"exact", "already-accepted", "wrong-funding-reservation", "wrong-token-reservation-rolls-back-wallet"} {
		t.Run(scenario, func(t *testing.T) {
			const balance, quota = 100, 12
			ctx := context.Background()
			requestID := "synthetic-decline-" + common.GetRandomString(16)
			user := createWalletFundingUser(t, 0)
			cash := decimal.NewFromInt(20)
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
				if err := InitializeUserWalletFundingWithTx(tx, &user, WalletFundingGift); err != nil {
					return err
				}
				return CreditWalletFundingWithTx(tx, user.Id, balance, WalletFundingPaid, requestID+"-paid", &cash)
			}))
			token := Token{UserId: user.Id, Key: requestID + "-token", Name: "synthetic-only", RemainQuota: balance}
			require.NoError(t, db.Create(&token).Error)
			require.NoError(t, PrepareWalletFundingRequest(user.Id, requestID, "relay", "ycapi-seedance-2-0-official", 9))
			funding, err := ApplyWalletFundingTarget(user.Id, requestID, "relay", quota, true)
			require.NoError(t, err)
			require.True(t, funding.Applied)
			require.Equal(t, quota, funding.AppliedDelta)
			require.NoError(t, DecreaseTokenQuota(token.Id, token.Key, quota))

			// The task/admission rows represent one fresh, already fenced POST.
			// They carry no provider receipt or output; no HTTP is performed.
			account := requestID + "-account"
			producer := TaskPluginSnapshot{Key: "ycapi", Version: "1.0.7", SourceHash: YCAPIParameterRejectionSourceHash, Generation: 7, APIVersion: 1}
			task := Task{Platform: "ycapi", TaskID: requestID + "-task", UserId: user.Id, ChannelId: 9, Status: TaskStatusUnknown, Progress: "0%", Quota: quota,
				Properties:  Properties{OriginModelName: "ycapi-seedance-2-0-official", UpstreamModelName: "seedance-2-0"},
				PrivateData: TaskPrivateData{Key: account, TokenId: token.Id, MediaKind: MediaVideo, MediaAdmissionID: requestID + "-task", RouteDigest: requestID + "-route", BillingSource: "wallet", FundingRequestId: requestID, Execution: &TaskExecutionSnapshot{RequestID: requestID, TaskPlugin: &producer}}}
			if scenario == "already-accepted" {
				task.PrivateData.UpstreamTaskID = requestID + "-accepted-receipt"
			}
			require.NoError(t, db.Create(&task).Error)
			pool := MediaPool{ID: requestID + "-pool", IdentityDigest: mediaIdentityDigest(account, MediaVideo), MediaKind: MediaVideo, Occupied: 1, Reconciled: true}
			require.NoError(t, db.Create(&pool).Error)
			sendingAt := time.Now().Unix()
			admission := MediaAdmission{ID: task.TaskID, TaskDBID: task.ID, PoolID: pool.ID, ChannelID: task.ChannelId, State: MediaSending, BillingState: "reserved", SendingAt: sendingAt, CreatedAt: sendingAt, UpdatedAt: sendingAt}
			require.NoError(t, db.Create(&admission).Error)
			bodyHash := sha256.Sum256([]byte(noBalanceBody))
			proof := MediaCreateRejection{SchemaVersion: 2, TaskID: task.TaskID, RequestID: requestID, RouteDigest: task.PrivateData.RouteDigest,
				PluginVersion: producer.Version, PluginSourceHash: producer.SourceHash, PluginGeneration: producer.Generation,
				UpstreamModel: task.Properties.UpstreamModelName, URL: "https://ycapi.token6688.com/api/v1/model-runtime/invoke", Method: "POST", HTTPStatus: 402,
				Body: noBalanceBody, BodySHA256: hex.EncodeToString(bodyHash[:]), OriginalQuota: quota,
				FundingSource: "wallet", FundingRequestID: requestID, FundingReserved: quota, TokenID: token.Id, TokenReserved: quota}
			switch scenario {
			case "wrong-funding-reservation":
				proof.FundingReserved, proof.TokenReserved = quota-1, quota-1
			case "wrong-token-reservation-rolls-back-wallet":
				// Refund applies the wallet target first, then checks this
				// mismatch. The transaction must roll back that partial credit.
				proof.TokenReserved = quota - 1
			}
			reserved := snapshot(t)
			if scenario == "already-accepted" {
				require.ErrorIs(t, SaveMediaCreateRejection(ctx, &task, proof), ErrMediaAdmissionUnavailable)
				require.ErrorIs(t, RefundMediaCreateRejection(ctx, &task), ErrMediaAdmissionUnavailable)
				require.Equal(t, reserved, snapshot(t), "an accepted receipt cannot release any original funding or capacity")
				return
			}
			require.NoError(t, SaveMediaCreateRejection(ctx, &task, proof))
			pending := snapshot(t)
			require.NoError(t, SaveMediaCreateRejection(ctx, &task, proof))
			require.Equal(t, pending, snapshot(t), "the same original refusal must not create a second proof")
			reason, err := MediaConfirmedCreateRejectionReason(ctx, &task)
			require.NoError(t, err)
			require.Empty(t, reason, "saving proof is not a committed refund receipt")
			var stillReserved User
			require.NoError(t, db.First(&stillReserved, user.Id).Error)
			require.Equal(t, balance-quota, stillReserved.Quota)
			if scenario != "exact" {
				require.ErrorIs(t, RefundMediaCreateRejection(ctx, &task), ErrMediaAdmissionUnavailable)
				require.Equal(t, pending, snapshot(t), "a mismatched original reservation must roll back all tables")
				return
			}
			require.NoError(t, RefundMediaCreateRejection(ctx, &task))
			refunded := snapshot(t)
			require.NoError(t, RefundMediaCreateRejection(ctx, &task))
			require.Equal(t, refunded, snapshot(t), "a second recovery must not credit any table twice")
			reason, err = MediaConfirmedCreateRejectionReason(ctx, &task)
			require.NoError(t, err)
			require.Equal(t, "upstream_create_rejected", reason)

			var savedTask Task
			var savedToken Token
			var savedUser User
			var savedPool MediaPool
			var savedAdmission MediaAdmission
			var savedFunding WalletFundingRequest
			var paidLot WalletFundingLot
			require.NoError(t, db.First(&savedTask, task.ID).Error)
			require.NoError(t, db.First(&savedToken, token.Id).Error)
			require.NoError(t, db.First(&savedUser, user.Id).Error)
			require.NoError(t, db.Where("id = ?", pool.ID).First(&savedPool).Error)
			require.NoError(t, db.Where("id = ?", task.TaskID).First(&savedAdmission).Error)
			require.NoError(t, db.Where("user_id = ? AND request_id = ? AND purpose = ?", user.Id, requestID, "relay").First(&savedFunding).Error)
			require.NoError(t, db.Where("user_id = ? AND source_key = ?", user.Id, requestID+"-paid").First(&paidLot).Error)
			require.Equal(t, balance, savedUser.Quota)
			require.Equal(t, balance, savedToken.RemainQuota)
			require.Zero(t, savedToken.UsedQuota)
			require.Equal(t, TaskStatus(TaskStatusFailure), savedTask.Status)
			require.Zero(t, savedTask.Quota)
			require.Equal(t, task.PrivateData, savedTask.PrivateData, "original provenance and request identity remain intact")
			require.Empty(t, savedTask.PrivateData.UpstreamTaskID)
			require.Equal(t, MediaReleased, savedAdmission.State)
			require.Equal(t, "refunded", savedAdmission.BillingState)
			require.Equal(t, sendingAt, savedAdmission.SendingAt)
			require.Positive(t, savedAdmission.CapacityReleasedAt)
			require.Zero(t, savedPool.Occupied)
			require.Zero(t, savedFunding.Quota)
			require.False(t, savedFunding.LegacyBaselineImported)
			require.Equal(t, int64(balance), paidLot.OriginalQuota)
			require.Equal(t, int64(balance), paidLot.RemainingQuota)
			require.Equal(t, cash.String(), paidLot.OriginalCashCNY)
			require.Equal(t, cash.String(), paidLot.RemainingCashCNY)
			var retained MediaCreateRejection
			require.True(t, decodeMediaCreateRejection(savedAdmission.CreateRejection, &retained))
			require.Equal(t, quota, retained.OriginalQuota)
			require.Equal(t, quota, retained.FundingReserved)
			require.Equal(t, proof.BodySHA256, retained.BodySHA256)
			var events []WalletFundingEvent
			require.NoError(t, db.Where("user_id = ? AND request_id = ? AND purpose = ?", user.Id, requestID, "relay").Order("id").Find(&events).Error)
			require.Len(t, events, 2, "one original debit and one original refund")
			require.Equal(t, int64(quota), events[0].DeltaQuota)
			require.Equal(t, int64(-quota), events[1].DeltaQuota)
		})
	}
}
