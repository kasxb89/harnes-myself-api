package model

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestStartupMigrationRegistersMediaPlatformRefundWithoutBusinessWrites(t *testing.T) {
	// A fresh disposable file tests the real startup list, rather than a
	// hand-picked schema helper that could mask a missing registration.
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "fresh-startup.db")+"?_pragma=busy_timeout(30000)&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	oldDB, oldLogDB := DB, LOG_DB
	oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldRedis, oldBatch := common.RedisEnabled, common.BatchUpdateEnabled
	oldLegacyRetireAt := legacyAccessTokenRetireAt.Load()
	DB, LOG_DB = db, db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled, common.BatchUpdateEnabled = false, false
	t.Cleanup(func() {
		DB, LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RedisEnabled, common.BatchUpdateEnabled = oldRedis, oldBatch
		legacyAccessTokenRetireAt.Store(oldLegacyRetireAt)
		require.NoError(t, sqlDB.Close())
	})

	assertSchema := func() {
		t.Helper()
		require.True(t, db.Migrator().HasTable(&MediaPlatformRefund{}))
		require.True(t, db.Migrator().HasColumn(&WalletFundingRequest{}, "platform_refund_receipt_id"))
		indexes, err := db.Migrator().GetIndexes(&MediaPlatformRefund{})
		require.NoError(t, err)
		unique := map[string]bool{}
		for _, index := range indexes {
			if yes, known := index.Unique(); known && yes {
				unique[strings.Join(index.Columns(), ",")] = true
			}
		}
		require.Equal(t, map[string]bool{"task_db_id": true, "task_id": true, "funding_request_row_id": true}, unique)
		columns, err := db.Migrator().ColumnTypes(&WalletFundingRequest{})
		require.NoError(t, err)
		for _, column := range columns {
			if column.Name() != "platform_refund_receipt_id" {
				continue
			}
			nullable, known := column.Nullable()
			require.True(t, known)
			require.False(t, nullable)
			value, known := column.DefaultValue()
			require.True(t, known)
			require.Equal(t, "0", value)
			return
		}
		t.Fatal("startup closing column is missing")
	}
	count := func(value any) int64 {
		t.Helper()
		var n int64
		require.NoError(t, db.Model(value).Count(&n).Error)
		return n
	}
	businessModels := []any{&User{}, &Token{}, &UserSession{}, &WalletFundingLot{}, &WalletFundingRequest{}, &WalletFundingAllocation{}, &WalletFundingEvent{}, &MediaPlatformRefund{}}
	require.NoError(t, migrateDB())
	assertSchema()
	for _, value := range businessModels {
		require.Zero(t, count(value), "fresh schema migration must not create business records")
	}

	user := User{Username: "schema-sentinel", Password: "synthetic-hash", Status: common.UserStatusEnabled, AuthVersion: 7}
	require.NoError(t, db.Create(&user).Error)
	token := Token{UserId: user.Id, Key: "synthetic-schema-token", Name: "sentinel", RemainQuota: 1000, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	session := UserSession{SID: "synthetic-schema-existing-sid", UserID: user.Id, Version: 3, UserAuthVersion: user.AuthVersion,
		Status: "active", RefreshHash: strings.Repeat("b", 64), PreviousRefreshHash: strings.Repeat("c", 64), PreviousValidUntil: 123,
		LoginMethod: "synthetic-password", CreatedAt: 100, LastActiveAt: 110, ExpiresAt: 9999999999}
	require.NoError(t, db.Create(&session).Error)
	var beforeUser User
	var beforeToken Token
	var beforeSession UserSession
	require.NoError(t, db.First(&beforeUser, user.Id).Error)
	require.NoError(t, db.First(&beforeToken, token.Id).Error)
	require.NoError(t, db.First(&beforeSession, "sid = ?", session.SID).Error)
	beforeCounts := make([]int64, len(businessModels))
	for i, value := range businessModels {
		beforeCounts[i] = count(value)
	}

	require.NoError(t, migrateDB())
	assertSchema()
	for i, value := range businessModels {
		require.Equal(t, beforeCounts[i], count(value), "repeated startup migration must not create business records")
	}
	var afterUser User
	var afterToken Token
	var afterSession UserSession
	require.NoError(t, db.First(&afterUser, user.Id).Error)
	require.NoError(t, db.First(&afterToken, token.Id).Error)
	require.NoError(t, db.First(&afterSession, "sid = ?", session.SID).Error)
	require.Equal(t, beforeUser, afterUser)
	require.Equal(t, beforeToken, afterToken)
	require.Equal(t, beforeSession, afterSession)
}
