package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const clientToolErrorValidBody = `{"tool":"generate_video","code":"DURATION_NOT_SUPPORTED","stage":"preflight"}`

func TestClientToolErrorStrictParser(t *testing.T) {
	_, err := model.ParseClientToolError([]byte(clientToolErrorValidBody))
	require.NoError(t, err)
	for _, invalid := range []string{
		`null`, `[]`, `{}`, `{"tool":"generate_video","stage":"preflight"}`,
		strings.Replace(clientToolErrorValidBody, `"tool":`, `"Tool":`, 1),
		strings.Replace(clientToolErrorValidBody, `"tool":`, `"tool":null,"tool":`, 1),
		strings.Replace(clientToolErrorValidBody, `"tool":`, `"tool":"generate_image","tool":`, 1),
		strings.Replace(clientToolErrorValidBody, `"tool":`, `"t\u006fol":"generate_image","tool":`, 1),
		strings.Replace(clientToolErrorValidBody, `"generate_video"`, `"run_shell"`, 1),
		strings.Replace(clientToolErrorValidBody, `"DURATION_NOT_SUPPORTED"`, `"raw private error"`, 1),
		strings.Replace(clientToolErrorValidBody, `"preflight"`, `"query"`, 1),
		strings.Replace(clientToolErrorValidBody, `"preflight"`, `false`, 1),
		strings.TrimSuffix(clientToolErrorValidBody, `}`) + `,"model":null}`,
		strings.TrimSuffix(clientToolErrorValidBody, `}`) + `,"model":""}`,
		strings.TrimSuffix(clientToolErrorValidBody, `}`) + `,"model":"sk-private" ,"prompt":"private"}`,
		strings.TrimSuffix(clientToolErrorValidBody, `}`) + `,"request_id":"eyJhbGci.private.jwt"}`,
		strings.TrimSuffix(clientToolErrorValidBody, `}`) + `,"task_id":"sk-private"}`,
		clientToolErrorValidBody + `{}`, clientToolErrorValidBody + ` true`,
		strings.Repeat(" ", model.MaxClientToolErrorBodyBytes) + clientToolErrorValidBody,
		string([]byte{'{', '"', 0xff, '"', ':', '1', '}'}),
	} {
		_, err := model.ParseClientToolError([]byte(invalid))
		require.ErrorIs(t, err, model.ErrInvalidClientToolError)
	}
	for _, pair := range []struct{ code, stage string }{
		{"AUDIO_NOT_SUPPORTED", "preflight"}, {"SHOT_DURATION_UNSUPPORTED", "preflight"},
		{"MODEL_NOT_AVAILABLE", "preflight"}, {"INVALID_ARGUMENT", "preflight"},
		{"CREATIVE_VIDEO_INTENT_UNAVAILABLE", "preflight"},
		{"CREATIVE_SUBMISSION_UNKNOWN", "submit"}, {"TRANSPORT_TIMEOUT", "submit"},
		{"TRANSPORT_TIMEOUT", "query"}, {"QUEUE_WAIT_TIMEOUT", "query"},
		{"TASK_FAILED", "query"}, {"LOCAL_SAVE_FAILED", "local-save"},
	} {
		input, err := model.ParseClientToolError([]byte(fmt.Sprintf(`{"tool":"generate_image_project","code":%q,"stage":%q}`, pair.code, pair.stage)))
		require.NoError(t, err)
		assert.Equal(t, pair.code, input.Code)
	}
}

func TestClientToolErrorAuthenticationAndSafeStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	owner, legacyToken := setupAccessTokenAudit(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Ability{}, &model.Task{}))
	require.NoError(t, model.DB.Model(owner).Updates(map[string]any{"role": common.RoleCommonUser, "quota": 456789}).Error)
	owner.Role = common.RoleCommonUser
	_, jwt := createAccessTokenTestSession(t, owner.Id, "client-error-login")
	router := gin.New()
	router.POST("/api/client-errors", middleware.UserAuth(), ReportClientToolError)
	router.GET("/api/client-errors", middleware.AdminAuth(), ListClientToolErrors)
	response := accessTokenRequest(router, http.MethodPost, "/api/client-errors", jwt, "", clientToolErrorValidBody)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"source":"client"`)
	assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	var saved model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeClientError).First(&saved).Error)
	assert.Equal(t, owner.Id, saved.UserId)
	assert.Equal(t, owner.Username, saved.Username)
	assert.InDelta(t, time.Now().Unix(), saved.CreatedAt, 2)
	assert.Empty(t, saved.Ip)
	assert.NotEmpty(t, saved.RequestId, "the log event gets its own server identity; client correlation remains omitted")
	assert.Empty(t, saved.TokenName)
	assert.Empty(t, saved.UpstreamRequestId)
	assert.Zero(t, saved.ChannelId)
	assert.Zero(t, saved.TokenId)
	assert.Zero(t, saved.Quota)
	assert.Zero(t, saved.PromptTokens)
	assert.Zero(t, saved.CompletionTokens)
	assert.NotContains(t, saved.Other, "192.0.2")
	assert.NotContains(t, saved.Other, "Bearer")
	assert.NotContains(t, saved.Other, "prompt")
	for _, credentials := range []string{"", legacyToken} {
		if credentials == "" {
			request := httptest.NewRequest(http.MethodPost, "/api/client-errors", strings.NewReader(clientToolErrorValidBody))
			request.Header.Set("Content-Type", "application/json")
			response = httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assert.Equal(t, http.StatusUnauthorized, response.Code)
		} else {
			response = accessTokenRequest(router, http.MethodPost, "/api/client-errors", credentials, "", clientToolErrorValidBody)
			assert.Equal(t, http.StatusForbidden, response.Code, "personal access tokens cannot impersonate desktop login telemetry")
		}
	}
	response = accessTokenRequest(router, http.MethodGet, "/api/client-errors", jwt, "", "")
	assert.Equal(t, http.StatusForbidden, response.Code)
	for _, field := range []string{"user_id", "username", "received_at", "source", "prompt", "image", "path", "stack", "error", "token", "timestamp"} {
		body := strings.TrimSuffix(clientToolErrorValidBody, `}`) + fmt.Sprintf(`,%q:"sensitive-not-stored"}`, field)
		response = accessTokenRequest(router, http.MethodPost, "/api/client-errors", jwt, "", body)
		assert.Equal(t, http.StatusBadRequest, response.Code, field)
		assert.NotContains(t, response.Body.String(), "sensitive-not-stored")
	}
	for _, body := range []string{clientToolErrorValidBody + ` {}`, strings.Replace(clientToolErrorValidBody, `"stage":`, `"stage":"query","stage":`, 1)} {
		response = accessTokenRequest(router, http.MethodPost, "/api/client-errors", jwt, "", body)
		assert.Equal(t, http.StatusBadRequest, response.Code)
	}
	response = accessTokenRequest(router, http.MethodPost, "/api/client-errors", jwt, "", strings.Repeat("x", 2049))
	assert.Equal(t, http.StatusRequestEntityTooLarge, response.Code)
	request := httptest.NewRequest(http.MethodPost, "/api/client-errors", strings.NewReader(clientToolErrorValidBody))
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	assert.Equal(t, http.StatusUnsupportedMediaType, response.Code)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Add("Content-Type", "application/json")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	assert.Equal(t, http.StatusUnsupportedMediaType, response.Code)

	for _, headers := range []struct{ contentType, encoding string }{
		{"application/json", "gzip"}, {"application/json; charset=latin-1", ""}, {"application/json; boundary=private", ""},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/client-errors", strings.NewReader(clientToolErrorValidBody))
		request.Header.Set("Authorization", "Bearer "+jwt)
		request.Header.Set("Content-Type", headers.contentType)
		if headers.encoding != "" {
			request.Header.Set("Content-Encoding", headers.encoding)
		}
		response = httptest.NewRecorder()
		router.ServeHTTP(response, request)
		assert.Equal(t, http.StatusUnsupportedMediaType, response.Code)
	}
	admin := model.User{Username: "client-error-admin", AffCode: "client-error-admin", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&admin).Error)
	_, adminJWT := createAccessTokenTestSession(t, admin.Id, "client-error-admin-login")
	response = accessTokenRequest(router, http.MethodGet, "/api/client-errors", adminJWT, "", "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"total":1`)
	assert.Contains(t, response.Body.String(), `"tool":"generate_video"`)
	for _, path := range []string{
		"?code=%", "?code=INVALID_ARGUMENT;stage=preflight", "?p=0", "?p=abc", "?page_size=101", "?page_size=-1", "?page_size=0", "?page=1", "?ps=20",
		"?p=1&p=2", "?code=private", "?stage=private", "?source=server", "?username=", "?unknown=private",
		"?start_timestamp=1&end_timestamp=9999999999", "?start_timestamp=invalid", "?end_timestamp=-1",
		"?start_timestamp=0", "?username=%0A", "?model=%00", "?end_timestamp=1&start_timestamp=2",
	} {
		response = accessTokenRequest(router, http.MethodGet, "/api/client-errors"+path, adminJWT, "", "")
		assert.Equal(t, http.StatusBadRequest, response.Code, path)
	}
	var count int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("type = ?", model.LogTypeClientError).Count(&count).Error)
	assert.EqualValues(t, 1, count, "rejected inputs and unauthorized calls never produce client error records")
	var after model.User
	require.NoError(t, model.DB.First(&after, owner.Id).Error)
	assert.Equal(t, 456789, after.Quota)
	revoked, err := model.RevokeUserSession(owner.Id, "client-error-login", "logout")
	require.NoError(t, err)
	require.True(t, revoked)
	response = accessTokenRequest(router, http.MethodPost, "/api/client-errors", jwt, "", clientToolErrorValidBody)
	assert.Equal(t, http.StatusUnauthorized, response.Code)
}

func TestClientToolErrorDatabaseMatrix(t *testing.T) {
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("CLIENT_ERRORS_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("local client error database DSN is not configured")
			}
			for _, mode := range []string{"fresh", "upgrade"} {
				t.Run(mode, func(t *testing.T) {
					db, _ := newAuditTestDatabase(t, kind, dsn)
					logDB, _ := newAuditTestDatabase(t, kind, dsn)
					typ := common.DatabaseTypeSQLite
					versionSQL := "SELECT sqlite_version()"
					if kind == "mysql" {
						typ, versionSQL = common.DatabaseTypeMySQL, "SELECT VERSION()"
					} else if kind == "postgres" {
						typ, versionSQL = common.DatabaseTypePostgreSQL, "SELECT VERSION()"
					}
					useLogExportDatabases(t, db, logDB, typ, typ)
					var version string
					require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
					t.Logf("database version: %s", version)
					// User/Ability/Task/Log are released models; the feature adds
					// only a Log type, without a new table, column or migration.
					require.NoError(t, db.AutoMigrate(&model.User{}, &model.Ability{}, &model.Task{}))
					require.NoError(t, logDB.AutoMigrate(&model.Log{}))
					alice := model.User{Username: "client-error-alice", AffCode: "client-error-alice", Quota: 123456}
					bob := model.User{Username: "client-error-bob", AffCode: "client-error-bob", Quota: 654321}
					require.NoError(t, db.Create(&alice).Error)
					require.NoError(t, db.Create(&bob).Error)
					require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "MiniMax-H3", ChannelId: 9, Enabled: false}).Error)
					aliceRequest, bobRequest := "20261022150000123456789AbCdEf0123456789", common.NewRequestId()
					now := common.GetTimestamp()
					original := []model.Log{
						{UserId: alice.Id, Username: alice.Username, CreatedAt: now, Type: model.LogTypeConsume, Quota: 100, ModelName: "MiniMax-H3", RequestId: aliceRequest},
						{UserId: bob.Id, Username: bob.Username, CreatedAt: now, Type: model.LogTypeError, Content: "upstream-private", RequestId: bobRequest},
					}
					require.NoError(t, logDB.Create(&original).Error)
					aliceTask, bobTask := "task_AbCdEf0123456789AbCdEf0123456789", model.GenerateTaskID()
					require.NoError(t, db.Create(&model.Task{UserId: alice.Id, TaskID: aliceTask}).Error)
					require.NoError(t, db.Create(&model.Task{UserId: bob.Id, TaskID: bobTask}).Error)
					if mode == "upgrade" {
						for range 2 {
							require.NoError(t, db.AutoMigrate(&model.User{}, &model.Ability{}, &model.Task{}))
							require.NoError(t, logDB.AutoMigrate(&model.Log{}))
						}
					}
					input := model.ClientToolErrorInput{Tool: "generate_video", Code: "TRANSPORT_TIMEOUT", Stage: "query", Model: "MiniMax-H3"}
					entry, err := model.RecordClientToolError(alice.Id, input)
					require.NoError(t, err)
					assert.Equal(t, alice.Id, entry.UserID)
					assert.Equal(t, "client", entry.Source)
					// Even genuine identifiers belonging to this user must never be accepted.
					for _, field := range []struct{ key, value string }{
						{"request_id", aliceRequest}, {"request_id", bobRequest},
						{"task_id", aliceTask}, {"task_id", bobTask},
					} {
						body := strings.TrimSuffix(clientToolErrorValidBody, "}") + fmt.Sprintf(`,%q:%q}`, field.key, field.value)
						_, err := model.ParseClientToolError([]byte(body))
						require.ErrorIs(t, err, model.ErrInvalidClientToolError)
					}
					for _, invalidModel := range []string{"sk-sensitive-secret", "minimax-h3"} {
						invalid := input
						invalid.Model = invalidModel
						_, err := model.RecordClientToolError(alice.Id, invalid)
						require.ErrorIs(t, err, model.ErrInvalidClientToolError)
					}
					filter := model.ClientToolErrorFilter{Start: now - 60, End: now + 60, Username: alice.Username, Model: "MiniMax-H3", Code: "TRANSPORT_TIMEOUT", Stage: "query"}
					items, total, err := model.ListClientToolErrors(filter, 0, 10)
					require.NoError(t, err)
					assert.EqualValues(t, 1, total)
					require.Len(t, items, 1)
					assert.Equal(t, *entry, items[0])
					filter.Model = "minimax-h3"
					_, total, err = model.ListClientToolErrors(filter, 0, 10)
					require.NoError(t, err)
					assert.Zero(t, total, "model filter must preserve exact case on every log database")
					filter.Model = "MiniMax-H3"
					filter.Stage = "submit"
					items, total, err = model.ListClientToolErrors(filter, 0, 10)
					require.NoError(t, err)
					assert.Zero(t, total)
					assert.Empty(t, items)
					filter.Stage, filter.Username = "query", bob.Username
					_, total, err = model.ListClientToolErrors(filter, 0, 10)
					require.NoError(t, err)
					assert.Zero(t, total)
					filter.Username = alice.Username
					_, total, err = model.ListClientToolErrors(filter, 1, 1)
					require.NoError(t, err)
					assert.EqualValues(t, 1, total)
					var records []model.Log
					require.NoError(t, logDB.Order("id").Find(&records).Error)
					require.Len(t, records, 3)
					stats, err := model.SumUsedQuota(model.LogTypeConsume, now-60, now+60, "", "", "", 0, "")
					require.NoError(t, err)
					assert.Equal(t, 100, stats.Quota)
					assert.Equal(t, 1, stats.Rpm)
					assert.Equal(t, original, records[:2], "existing API logs remain byte-for-byte unchanged")
					assert.Zero(t, records[2].Quota)
					assert.Zero(t, records[2].TokenId)
					assert.Zero(t, records[2].ChannelId)
					apiErrors, apiErrorCount, err := model.GetAllLogs(model.LogFilter{Type: model.LogTypeError}, 0, 10)
					require.NoError(t, err)
					assert.EqualValues(t, 1, apiErrorCount)
					require.Len(t, apiErrors, 1)
					assert.Equal(t, bobRequest, apiErrors[0].RequestId)

					for _, legacyType := range []int{model.LogTypeUnknown, model.LogTypeClientError} {
						filter := model.LogFilter{Type: legacyType}
						wantAll, wantOwn := int64(2), int64(1)
						if legacyType == model.LogTypeClientError {
							wantAll, wantOwn = 0, 0
						}
						_, allCount, err := model.GetAllLogs(filter, 0, 100)
						require.NoError(t, err)
						assert.Equal(t, wantAll, allCount)
						_, ownCount, err := model.GetUserLogs(alice.Id, filter, 0, 100)
						require.NoError(t, err)
						assert.Equal(t, wantOwn, ownCount)
						var exportedAll, exportedOwn int64
						require.NoError(t, model.StreamAllLogs(context.Background(), filter, common.RoleRootUser, func(row *model.Log) error {
							assert.NotEqual(t, model.LogTypeClientError, row.Type)
							exportedAll++
							return nil
						}))
						require.NoError(t, model.StreamUserLogs(context.Background(), alice.Id, filter, func(row *model.Log) error {
							assert.NotEqual(t, model.LogTypeClientError, row.Type)
							exportedOwn++
							return nil
						}))
						assert.Equal(t, wantAll, exportedAll)
						assert.Equal(t, wantOwn, exportedOwn)
					}
					tokenLogs, err := model.GetLogByTokenId(0)
					require.NoError(t, err)
					assert.Len(t, tokenLogs, 2)
					var savedAlice, savedBob model.User
					require.NoError(t, db.First(&savedAlice, alice.Id).Error)
					require.NoError(t, db.First(&savedBob, bob.Id).Error)
					assert.Equal(t, alice.Quota, savedAlice.Quota)
					assert.Equal(t, bob.Quota, savedBob.Quota)
				})
			}
		})
	}
}

func TestClientToolErrorStorageFailureIsSafe(t *testing.T) {
	setupAccessTokenAudit(t)
	var databaseOutput bytes.Buffer
	verboseLogger := logger.New(log.New(&databaseOutput, "", 0), logger.Config{LogLevel: logger.Info})
	model.LOG_DB = model.LOG_DB.Session(&gorm.Session{Logger: verboseLogger})
	require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:create").Register("client-error-test-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "logs" {
			tx.AddError(errors.New("sensitive-database-connection-password"))
		}
	}))
	t.Cleanup(func() { _ = model.LOG_DB.Callback().Create().Remove("client-error-test-failure") })
	router := gin.New()
	router.POST("/api/client-errors", func(c *gin.Context) { c.Set("id", 1) }, ReportClientToolError)
	router.GET("/api/client-errors", ListClientToolErrors)
	response := accessTokenRequest(router, http.MethodPost, "/api/client-errors", "", "", clientToolErrorValidBody)
	assert.Equal(t, http.StatusInternalServerError, response.Code)
	assert.NotContains(t, response.Body.String(), "sensitive")
	assert.NotContains(t, response.Body.String(), "password")
	assert.Contains(t, response.Body.String(), "Failed to save")
	assert.Empty(t, databaseOutput.String(), "even a verbose GORM logger must not print raw storage failures or input")
	// A canceled log database fails identically, with no raw driver error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	model.LOG_DB = model.LOG_DB.WithContext(ctx)
	_, err := model.RecordClientToolError(1, model.ClientToolErrorInput{Tool: "generate_video", Code: "INVALID_ARGUMENT", Stage: "preflight"})
	assert.ErrorIs(t, err, model.ErrClientToolErrorStorage)
	response = accessTokenRequest(router, http.MethodGet, "/api/client-errors", "", "", "")
	assert.Equal(t, http.StatusInternalServerError, response.Code)
	assert.NotContains(t, response.Body.String(), "sensitive")
	assert.NotContains(t, response.Body.String(), "canceled")
}
