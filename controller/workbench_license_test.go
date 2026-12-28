package controller

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type cloudKnowledgeFixture struct {
	db         *gorm.DB
	engine     *gin.Engine
	user       model.User
	license    model.WorkbenchLicense
	session    model.WorkbenchSession
	token      model.Token
	proofToken string
	key        ed25519.PrivateKey
	scope      model.WorkbenchKnowledgeScope
}

func newCloudKnowledgeFixture(t *testing.T) *cloudKnowledgeFixture {
	t.Helper()
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "whitelist_fixed")
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL", "")
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN", "")
	db := setupManageUserTestDB(t)
	t.Setenv("LOG_SQL_DSN", "")
	previousMaster := common.IsMasterNode
	common.IsMasterNode = false
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() { common.IsMasterNode = previousMaster })
	connection, err := db.DB()
	require.NoError(t, err)
	connection.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.Channel{}, &model.Ability{}, &model.Option{}, &model.UserSubscription{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}, &model.WorkbenchModuleAccess{}, &model.XiaoshuDocument{}))
	for range 2 {
		require.NoError(t, db.AutoMigrate(&model.WorkbenchKnowledgeSpace{}, &model.WorkbenchKnowledgeVersion{}, &model.WorkbenchKnowledgeChunk{}, &model.WorkbenchKnowledgeJob{}))
	}
	previousMemory, previousBatch, previousRetry := common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes
	common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes = false, false, 3
	t.Cleanup(func() {
		common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes = previousMemory, previousBatch, previousRetry
	})
	knowledgeCached.Lock()
	knowledgeCached.values = map[string][]service.KnowledgePassage{}
	knowledgeCached.Unlock()
	phone := "+8613800000091"
	seedWorkbenchPhoneAccounts(t, db, phone)
	f := &cloudKnowledgeFixture{db: db, scope: model.WorkbenchKnowledgeScope{SubjectType: "account", SubjectID: strings.Repeat("a", 64), SceneID: "default"}}
	f.user = model.User{Username: "cloud-knowledge-user", AffCode: "cloud-knowledge-user", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1, PhoneE164: &phone, Group: "default", Quota: 10_000_000}
	require.NoError(t, db.Create(&f.user).Error)
	require.NoError(t, model.PublishUserAuthCache(f.user.Id))
	f.token = model.Token{UserId: f.user.Id, Name: "synthetic cloud knowledge", Key: strings.Repeat("Q", 48), Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: "default"}
	require.NoError(t, db.Create(&f.token).Error)
	now := time.Now().Unix()
	f.license = model.WorkbenchLicense{UserID: f.user.Id, TokenID: f.token.Id, Name: "Synthetic cloud knowledge", CodeHash: strings.Repeat("c", 64), Status: "enabled", Version: 1, ExpiresAt: now + 3600}
	require.NoError(t, db.Create(&f.license).Error)
	parent := model.UserSession{SID: "cloud-knowledge-parent", UserID: f.user.Id, Version: 1, UserAuthVersion: 1, Status: model.UserSessionStatusActive, RefreshHash: "synthetic-cloud-refresh", ExpiresAt: now + 3600}
	require.NoError(t, db.Create(&parent).Error)
	f.key = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{23}, 32))
	public := base64.StdEncoding.EncodeToString(f.key.Public().(ed25519.PublicKey))
	f.proofToken = "wca_" + strings.Repeat("q", 43)
	f.session = model.WorkbenchSession{ID: model.WorkbenchDigest(f.proofToken), UserID: f.user.Id, ParentSID: parent.SID, PublicKey: public, DeviceHash: model.WorkbenchDigest(public), UserAuthVersion: 1, LicenseID: f.license.ID, Version: 1, ExpiresAt: now + 3600}
	require.NoError(t, db.Create(&f.session).Error)
	require.NoError(t, db.Create(&model.WorkbenchModuleAccess{UserID: f.user.Id, Modules: `["wechat","wecom","douyin","xiaohongshu"]`, Revision: 1}).Error)
	f.engine = gin.New()
	RegisterWorkbenchKnowledgeRoutes(f.engine.Group("/api/wechat-service/modules"))
	service.InitHttpClient()
	t.Cleanup(func() {
		require.Eventually(t, func() bool { return len(knowledgeWorkers) == 0 }, 10*time.Second, 10*time.Millisecond, "knowledge worker must finish before isolated database closes")
	})
	return f
}

func (f *cloudKnowledgeFixture) request(t *testing.T, module, action string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := common.Marshal(body)
	require.NoError(t, err)
	proof := model.WorkbenchRequestProof{Token: f.proofToken, Method: "POST", Resource: "/modules/" + module + "/knowledge/" + action, HardwareHash: f.session.DeviceHash, Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24), BodyHash: model.WorkbenchDigest(string(encoded))}
	proof.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(f.key, []byte(proof.Payload())))
	req := httptest.NewRequest(http.MethodPost, "/api/wechat-service/modules/"+module+"/knowledge/"+action, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.proofToken)
	req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(proof.Timestamp, 10))
	req.Header.Set("X-Workbench-Nonce", proof.Nonce)
	req.Header.Set("X-Workbench-Hardware", proof.HardwareHash)
	req.Header.Set("X-Workbench-Signature", proof.Signature)
	response := httptest.NewRecorder()
	f.engine.ServeHTTP(response, req)
	return response
}

func cloudKnowledgeData(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var result struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
	require.NotNil(t, result.Data)
	return result.Data
}

func (f *cloudKnowledgeFixture) wait(t *testing.T, id, status string) model.WorkbenchKnowledgeJob {
	t.Helper()
	var job model.WorkbenchKnowledgeJob
	require.Eventually(t, func() bool { return f.db.First(&job, "id = ?", id).Error == nil && job.Status == status }, 10*time.Second, 10*time.Millisecond)
	return job
}

func TestWorkbenchCloudKnowledgeSnapshotIsolationAndRollback(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	var calls atomic.Int32
	var fail atomic.Bool
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "Bearer synthetic-sidecar", r.Header.Get("Authorization"))
		if fail.Load() {
			w.WriteHeader(503)
			return
		}
		var body struct {
			Input   []string `json:"input"`
			Purpose string   `json:"purpose"`
		}
		raw, readErr := io.ReadAll(r.Body)
		require.NoError(t, readErr)
		require.NoError(t, common.Unmarshal(raw, &body))
		rows := []gin.H{}
		for i := range body.Input {
			rows = append(rows, gin.H{"index": i, "embedding": []float64{1, 0, 0}})
		}
		data, err := common.Marshal(gin.H{"data": rows})
		assert.NoError(t, err)
		_, _ = w.Write(data)
	}))
	defer sidecar.Close()
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL", sidecar.URL+"/v1/embeddings")
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN", "synthetic-sidecar")
	search := func(scope model.WorkbenchKnowledgeScope, mode string) map[string]any {
		return cloudKnowledgeData(t, f.request(t, "wechat", "search", gin.H{"scope": scope, "query": "安装", "mode": mode, "top_k": 4}))
	}
	assert.Equal(t, false, search(f.scope, "hybrid")["matched"])
	assert.Zero(t, calls.Load(), "empty library has no query embedding charge")
	assert.Equal(t, 400, f.request(t, "wechat", "status", gin.H{}).Code)
	snapshot := func(request string, expected int, text string) map[string]any {
		return cloudKnowledgeData(t, f.request(t, "wechat", "sync", gin.H{"scope": f.scope, "request_id": request, "expected_revision": expected, "embedding_model": "", "documents": []gin.H{{"name": "manual.md", "text": text}}}))
	}
	first := snapshot("snapshot-first", 0, "# 安装\n先下载Windows安装包，再运行安装。")
	id := first["job_id"].(string)
	f.wait(t, id, "ready")
	assert.EqualValues(t, 1, calls.Load())
	duplicate := snapshot("snapshot-first", 0, "# 安装\n先下载Windows安装包，再运行安装。")
	assert.Equal(t, id, duplicate["job_id"])
	assert.EqualValues(t, 1, calls.Load())
	retained := snapshot("snapshot-retained", 1, "# 安装\n先下载Windows安装包，再运行安装。")
	f.wait(t, retained["job_id"].(string), "ready")
	assert.EqualValues(t, 1, calls.Load(), "unchanged chunk vectors are reused across a new snapshot revision")
	conflict := f.request(t, "wechat", "sync", gin.H{"scope": f.scope, "request_id": "snapshot-first", "expected_revision": 0, "documents": []gin.H{{"name": "manual.md", "text": "不同内容"}}})
	assert.Equal(t, 409, conflict.Code)
	keyword := search(f.scope, "keyword")
	assert.Equal(t, true, keyword["matched"])
	assert.EqualValues(t, 1, calls.Load(), "keyword search never requests embeddings")
	hits := keyword["excerpts"].([]any)
	require.Len(t, hits, 1)
	assert.Contains(t, hits[0].(map[string]any)["text"], "Windows")
	status := cloudKnowledgeData(t, f.request(t, "wechat", "status", gin.H{"scope": f.scope}))
	assert.EqualValues(t, 2, status["revision"])
	doc := status["documents"].([]any)[0].(map[string]any)
	assert.Equal(t, model.WorkbenchDigest("manual.md"), doc["id"])
	assert.NotEmpty(t, doc["text"])
	assert.NotEmpty(t, doc["sha256"])
	otherScene := f.scope
	otherScene.SceneID = strings.Repeat("b", 32)
	assert.Equal(t, false, search(otherScene, "keyword")["matched"])
	otherAccount := f.scope
	otherAccount.SubjectID = strings.Repeat("b", 64)
	assert.Equal(t, false, search(otherAccount, "keyword")["matched"])
	wecom := cloudKnowledgeData(t, f.request(t, "wecom", "search", gin.H{"scope": f.scope, "query": "安装", "mode": "keyword"}))
	assert.Equal(t, false, wecom["matched"])
	second := snapshot("snapshot-second", 2, "# 安装\n新版请先安装Mac版本。")
	f.wait(t, second["job_id"].(string), "ready")
	updated := search(f.scope, "keyword")
	assert.NotContains(t, fmt.Sprint(updated["excerpts"]), "Windows")
	assert.Contains(t, fmt.Sprint(updated["excerpts"]), "Mac")
	rollback := cloudKnowledgeData(t, f.request(t, "wechat", "rollback", gin.H{"scope": f.scope, "expected_revision": 3, "revision": 1}))
	assert.EqualValues(t, 1, rollback["revision"])
	fail.Store(true)
	failed := snapshot("snapshot-failed", 1, "# 安装\n尚未发布的失败版本")
	f.wait(t, failed["job_id"].(string), "failed")
	assert.Contains(t, fmt.Sprint(search(f.scope, "keyword")["excerpts"]), "Windows")
	var billed model.User
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Equal(t, f.user.Quota, billed.Quota, "private CPU sidecar never fabricates a model charge")
	assert.NotContains(t, fmt.Sprint(status), f.token.Key)
}

func TestWorkbenchCloudKnowledgeConcurrentSyncRevocationAndRestart(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	var calls atomic.Int32
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var body struct {
			Input []string `json:"input"`
		}
		assert.NoError(t, common.Unmarshal(raw, &body))
		rows := []gin.H{}
		for i := range body.Input {
			rows = append(rows, gin.H{"index": i, "embedding": []float64{1, 0}})
		}
		encoded, err := common.Marshal(gin.H{"data": rows})
		assert.NoError(t, err)
		_, _ = w.Write(encoded)
	}))
	defer sidecar.Close()
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL", sidecar.URL+"/v1/embeddings")
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN", "synthetic")
	body := gin.H{"scope": f.scope, "request_id": "concurrent-snapshot", "expected_revision": 0, "documents": []gin.H{{"name": "many.md", "text": strings.Repeat(strings.Repeat("安装步骤", 160)+"。\n", 12)}}}
	first := cloudKnowledgeData(t, f.request(t, "wechat", "sync", body))
	id := first["job_id"].(string)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("first embedding batch did not start")
	}
	responses := make([]*httptest.ResponseRecorder, 4)
	var wait sync.WaitGroup
	for i := range responses {
		wait.Add(1)
		go func() { defer wait.Done(); responses[i] = f.request(t, "wechat", "sync", body) }()
	}
	wait.Wait()
	for _, response := range responses {
		assert.Equal(t, id, cloudKnowledgeData(t, response)["job_id"])
	}
	assert.EqualValues(t, 1, calls.Load(), "concurrent identical requests have a single owner")
	require.NoError(t, f.db.Model(&model.WorkbenchModuleAccess{}).Where("user_id = ?", f.user.Id).Update("modules", `["wecom"]`).Error)
	close(release)
	job := f.wait(t, id, "failed")
	assert.Contains(t, job.Error, "授权")
	assert.EqualValues(t, 1, calls.Load(), "revoked access stops before the next paid or CPU batch")
	var space model.WorkbenchKnowledgeSpace
	require.NoError(t, f.db.First(&space, "id = ?", first["space_id"]).Error)
	assert.Zero(t, space.Revision)
	// An interrupted persisted job cannot be automatically replayed after boot.
	require.NoError(t, f.db.Model(&model.WorkbenchKnowledgeJob{}).Where("id = ?", id).Update("status", "running").Error)
	require.NoError(t, model.InterruptWorkbenchKnowledgeJobs())
	job = f.wait(t, id, "interrupted")
	assert.EqualValues(t, 8, job.Completed)
	runKnowledgeJob(id)
	assert.EqualValues(t, 1, calls.Load())
}

func TestWorkbenchCloudKnowledgeShopOwnershipAndSignedScope(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	shop := `{"id":"synthetic-shop","name":"合成店铺"}`
	require.NoError(t, model.SaveXiaoshuDocument(f.user.Id, "shop:dd", "synthetic-shop", shop))
	require.NoError(t, model.SaveXiaoshuDocument(f.user.Id, "account", "synthetic-account", `{"platformId":1,"platformShopId":"synthetic-shop","platformAccountId":"synthetic-staff","shopName":"合成店铺","accountName":"合成客服"}`))
	items := cloudKnowledgeData(t, f.request(t, "douyin", "subjects", gin.H{}))["items"].([]any)
	require.Len(t, items, 1)
	subjectID := items[0].(map[string]any)["subject_id"].(string)
	scope := model.WorkbenchKnowledgeScope{SubjectType: "shop", SubjectID: subjectID, SceneID: "default"}
	assert.EqualValues(t, 0, cloudKnowledgeData(t, f.request(t, "douyin", "status", gin.H{"scope": scope}))["revision"])
	assert.Equal(t, 400, f.request(t, "xiaohongshu", "status", gin.H{"scope": scope}).Code, "a shop association cannot cross platforms")
	other := scope
	other.SubjectID = "synthetic-shop"
	assert.Equal(t, 400, f.request(t, "douyin", "status", gin.H{"scope": other}).Code, "platform shop IDs cannot masquerade as owned shop-account IDs")
	var row model.XiaoshuDocument
	require.NoError(t, f.db.First(&row, "id = ?", subjectID).Error)
	require.NoError(t, f.db.Model(&row).Update("company_id", f.user.Id+100).Error)
	assert.Equal(t, 400, f.request(t, "douyin", "status", gin.H{"scope": scope}).Code, "an association owned by another account is never readable")
	// Binding the signature to another action must fail before any scope lookup.
	encoded, err := common.Marshal(gin.H{"scope": f.scope})
	require.NoError(t, err)
	proof := model.WorkbenchRequestProof{Token: f.proofToken, Method: "POST", Resource: "/modules/wechat/knowledge/search", HardwareHash: f.session.DeviceHash, Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24), BodyHash: model.WorkbenchDigest(string(encoded))}
	req := httptest.NewRequest("POST", "/api/wechat-service/modules/wechat/knowledge/status", bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer "+f.proofToken)
	req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(proof.Timestamp, 10))
	req.Header.Set("X-Workbench-Nonce", proof.Nonce)
	req.Header.Set("X-Workbench-Hardware", proof.HardwareHash)
	req.Header.Set("X-Workbench-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(f.key, []byte(proof.Payload()))))
	response := httptest.NewRecorder()
	f.engine.ServeHTTP(response, req)
	assert.Equal(t, 401, response.Code)
}

func TestWorkbenchCloudKnowledgePaidRelaySingleSubmission(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	const embedding = "synthetic-cloud-knowledge-embedding"
	withTieredBillingConfig(t, map[string]string{embedding: "tiered_expr"}, map[string]string{embedding: `tier("synthetic", p * 100)`})
	var attempts atomic.Int32
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		assert.Equal(t, "/v1/embeddings", r.URL.Path)
		assert.Equal(t, "Bearer synthetic-provider-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"synthetic provider failure","type":"server_error"}}`))
			return
		}
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var body struct {
			Input []string `json:"input"`
		}
		assert.NoError(t, common.Unmarshal(raw, &body))
		rows := []gin.H{}
		for i := range body.Input {
			rows = append(rows, gin.H{"object": "embedding", "index": i, "embedding": []float64{1, 0}})
		}
		data, err := common.Marshal(gin.H{"object": "list", "model": embedding, "data": rows, "usage": gin.H{"prompt_tokens": 1, "total_tokens": 1}})
		assert.NoError(t, err)
		_, _ = w.Write(data)
	}))
	defer upstream.Close()
	channel := model.Channel{Name: "synthetic cloud knowledge only", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Key: "synthetic-provider-secret", BaseURL: &upstream.URL, Models: embedding, Group: "default"}
	require.NoError(t, channel.Insert())
	body := gin.H{"scope": f.scope, "request_id": "paid-snapshot-first", "expected_revision": 0, "embedding_model": embedding, "documents": []gin.H{{"name": "manual.md", "text": "安装说明：运行安装程序。"}}}
	first := cloudKnowledgeData(t, f.request(t, "wechat", "sync", body))
	f.wait(t, first["job_id"].(string), "ready")
	var billed model.User
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Less(t, billed.Quota, f.user.Quota)
	afterFirst := billed.Quota
	assert.Equal(t, first["job_id"], cloudKnowledgeData(t, f.request(t, "wechat", "sync", body))["job_id"])
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Equal(t, afterFirst, billed.Quota)
	assert.EqualValues(t, 1, attempts.Load())
	fail.Store(true)
	response := f.request(t, "wechat", "search", gin.H{"scope": f.scope, "query": "安装", "mode": "semantic"})
	assert.Equal(t, 503, response.Code)
	assert.EqualValues(t, 2, attempts.Load(), "upstream 503 is not retried even when global RetryTimes is three")
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Equal(t, afterFirst, billed.Quota, "a failed upstream without usage adds no charge")
	auth := model.WorkbenchKnowledgeJob{LicenseID: f.license.ID, LicenseVersion: f.license.Version, SessionID: f.session.ID}
	space := model.WorkbenchKnowledgeSpace{UserID: f.user.Id, Module: "wechat", SubjectType: "account", SubjectID: f.scope.SubjectID, SceneID: "default"}
	require.NoError(t, f.db.Model(&model.WorkbenchLicense{}).Where("id = ?", f.license.ID).Update("status", "disabled").Error)
	_, err := knowledgeEmbed(context.Background(), auth, space, embedding, []string{"synthetic revoked"}, "query")
	assert.Error(t, err)
	assert.EqualValues(t, 2, attempts.Load())
}

func TestWorkbenchCloudKnowledgeTextBoundariesAndRanking(t *testing.T) {
	sources := []service.KnowledgeSource{{ID: "a", Name: "install.md", Text: "# 安装手册\n" + strings.Repeat("安装完成后打开程序。", 200) + "重要尾部XYZ"}, {ID: "b", Name: "refund.md", Text: "# 退款规则\n核对订单后再说明退款方式。"}}
	passages := service.SplitKnowledgeDocuments(sources, 1)
	require.Greater(t, len(passages), 2)
	assert.Contains(t, passages[len(passages)-2].Text, "重要尾部XYZ")
	for i := range passages {
		if passages[i].DocumentID == "a" {
			assert.Contains(t, passages[i].Text, "安装手册")
			passages[i].Vector = []float64{1, 0}
		} else {
			passages[i].Vector = []float64{0, 1}
		}
	}
	for _, mode := range []string{"keyword", "semantic", "hybrid"} {
		hits := service.SearchKnowledge(passages, "退款订单", []float64{0, 1}, mode, 4)
		require.NotEmpty(t, hits)
		assert.Equal(t, "b", hits[0].DocumentID)
	}
	_, err := service.NormalizeKnowledgeVector([]float64{math.NaN()})
	assert.Error(t, err)
	documents, err := model.NormalizeWorkbenchKnowledgeDocuments([]model.WorkbenchKnowledgeDocument{{Name: "a.md", Text: strings.Repeat("文", 200000)}})
	require.NoError(t, err)
	assert.Len(t, documents, 1)
	_, err = model.NormalizeWorkbenchKnowledgeDocuments([]model.WorkbenchKnowledgeDocument{{Name: "a.md", Text: "first"}, {Name: "A.md", Text: "second"}})
	assert.Error(t, err, "same logical document cannot appear twice")
}

// Only an explicit server-side invocation may use the private, free CPU
// endpoint. The fixture always creates an isolated SQLite database; it never
// initializes the deployment database or calls a configured relay channel.
func TestWorkbenchCloudKnowledgeRealCPUIntegration(t *testing.T) {
	if os.Getenv("WORKBENCH_TEST_REAL_CPU") != "1" {
		t.Skip("private CPU integration is opt-in")
	}
	endpoint := strings.TrimSpace(os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL"))
	secret := os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN")
	embeddingModel := strings.TrimSpace(os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_MODEL"))
	if endpoint == "" || secret == "" {
		t.Skip("private CPU service is not configured")
	}
	parsed, err := url.Parse(endpoint)
	require.NoError(t, err)
	require.True(t, parsed.Scheme == "http" && net.ParseIP(parsed.Hostname()).IsLoopback() && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "", "integration may only use the private loopback embedding service")
	healthURL := *parsed
	healthURL.Path = "/health"
	client := http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(healthURL.String())
	if err != nil {
		t.Skip("private CPU service is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Skip("private CPU service is not ready")
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	require.NoError(t, err)
	var health struct {
		Ready     bool   `json:"ready"`
		Model     string `json:"model"`
		Dimension int    `json:"dimension"`
	}
	require.NoError(t, common.Unmarshal(raw, &health))
	if !health.Ready {
		t.Skip("private CPU service is not ready")
	}
	require.Equal(t, 512, health.Dimension)
	require.Equal(t, "bge-small-zh-v1.5-int8", health.Model)
	if embeddingModel == "" {
		embeddingModel = health.Model
	}
	require.Equal(t, health.Model, embeddingModel)
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	f := newCloudKnowledgeFixture(t)
	// The shared fixture deliberately clears these values. Restore only the
	// explicit server-owned endpoint, never an endpoint supplied by an API body.
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL", endpoint)
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN", secret)
	t.Setenv("WORKBENCH_KNOWLEDGE_EMBEDDING_MODEL", embeddingModel)
	const installName, refundName = "合成安装说明.md", "合成退款规则.md"
	const initialInstall = "# 合成软件安装说明\nWindows安装步骤：先下载客户中心的安装包，再双击 setup-v1.exe，按提示完成安装。安装资料V1。"
	const updatedInstall = "# 合成软件安装说明\n新版Windows安装步骤：先解压安装包，再双击 setup-v2.exe，按提示完成安装。安装资料V2。"
	const refund = "# 合成店铺退款规则\n申请退款前请提供订单编号、购买日期和退款原因。工作人员核对订单与实际服务状态后处理；不承诺未经核实的退款金额或到账时间。"
	syncSnapshot := func(requestID string, revision int, install string) map[string]any {
		result := cloudKnowledgeData(t, f.request(t, "wechat", "sync", gin.H{"scope": f.scope, "request_id": requestID, "expected_revision": revision, "embedding_model": "", "documents": []gin.H{{"name": installName, "text": install}, {"name": refundName, "text": refund}}}))
		f.wait(t, result["job_id"].(string), "ready")
		return result
	}
	first := syncSnapshot("real-cpu-initial-snapshot", 0, initialInstall)
	status := cloudKnowledgeData(t, f.request(t, "wechat", "status", gin.H{"scope": f.scope}))
	assert.EqualValues(t, 1, status["revision"])
	assert.Equal(t, first["space_id"], status["space_id"])
	documents := status["documents"].([]any)
	require.Len(t, documents, 2)
	documentIDs := map[string]string{}
	for _, value := range documents {
		doc := value.(map[string]any)
		documentIDs[doc["name"].(string)] = doc["id"].(string)
		assert.Greater(t, doc["chunks"].(float64), 0.)
	}
	search := func(t *testing.T, mode, query, expectedSource string, revision int) map[string]any {
		result := cloudKnowledgeData(t, f.request(t, "wechat", "search", gin.H{"scope": f.scope, "query": query, "mode": mode, "top_k": 1, "rerank_enabled": false}))
		assert.Equal(t, true, result["matched"])
		assert.Equal(t, first["space_id"], result["space_id"])
		assert.EqualValues(t, revision, result["revision"])
		hits := result["excerpts"].([]any)
		require.Len(t, hits, 1)
		hit := hits[0].(map[string]any)
		assert.Equal(t, expectedSource, hit["source"])
		assert.Equal(t, documentIDs[expectedSource], hit["document_id"])
		assert.EqualValues(t, revision, hit["version"])
		assert.NotEmpty(t, hit["chunk_id"])
		if strings.Contains(fmt.Sprint(result), secret) {
			t.Fatal("private embedding credential appeared in the API response")
		}
		return hit
	}
	for _, mode := range []string{"hybrid", "semantic", "keyword"} {
		t.Run(mode, func(t *testing.T) {
			search(t, mode, "安装软件前应该下载哪个安装包，如何运行安装程序？", installName, 1)
			search(t, mode, "申请退款时应该提供什么订单信息？", refundName, 1)
		})
	}
	other := f.scope
	other.SceneID = strings.Repeat("e", 32)
	empty := cloudKnowledgeData(t, f.request(t, "wechat", "search", gin.H{"scope": other, "query": "怎么安装", "mode": "hybrid", "rerank_enabled": false}))
	assert.Equal(t, false, empty["matched"])
	assert.Empty(t, empty["excerpts"])
	syncSnapshot("real-cpu-updated-snapshot", 1, updatedInstall)
	updated := search(t, "hybrid", "下载后要怎样解压和安装软件？", installName, 2)
	assert.Contains(t, updated["text"], "setup-v2.exe")
	assert.NotContains(t, updated["text"], "setup-v1.exe")
	rolled := cloudKnowledgeData(t, f.request(t, "wechat", "rollback", gin.H{"scope": f.scope, "expected_revision": 2, "revision": 1, "request_id": "real-cpu-rollback-snapshot"}))
	assert.EqualValues(t, 1, rolled["revision"])
	retored := search(t, "hybrid", "下载安装包后运行哪个安装程序？", installName, 1)
	assert.Contains(t, retored["text"], "setup-v1.exe")
	assert.NotContains(t, retored["text"], "setup-v2.exe")
	var user model.User
	require.NoError(t, f.db.First(&user, f.user.Id).Error)
	assert.Equal(t, f.user.Quota, user.Quota)
	var channels int64
	require.NoError(t, f.db.Model(&model.Channel{}).Count(&channels).Error)
	assert.Zero(t, channels, "the isolated integration fixture has no paid model channels")
	t.Log("private CPU RAG: signed API, three retrieval modes, scope, versions, replacement and rollback passed using synthetic data")
}

func TestWorkbenchCloudKnowledgeDatabaseMatrix(t *testing.T) {
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback knowledge test database DSN is not configured")
			}
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := newAuditTestDatabase(t, kind, dsn)
					connection, err := db.DB()
					require.NoError(t, err)
					t.Cleanup(func() { _ = connection.Close() })
					typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
					useLogExportDatabases(t, db, db, typ, typ)
					require.NoError(t, db.AutoMigrate(&model.User{}, &model.WorkbenchContext{}, &model.WorkbenchPackage{}, &model.XiaoshuDocument{}))
					old := model.User{Username: "knowledge-migration-owner", AffCode: "knowledge-migration-owner", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Quota: 123456}
					if upgrade {
						require.NoError(t, db.Create(&old).Error)
					}
					models := []any{&model.WorkbenchKnowledgeSpace{}, &model.WorkbenchKnowledgeVersion{}, &model.WorkbenchKnowledgeChunk{}, &model.WorkbenchKnowledgeJob{}}
					require.NoError(t, db.AutoMigrate(models...))
					if !upgrade {
						require.NoError(t, db.Create(&old).Error)
					}
					space := model.WorkbenchKnowledgeSpace{ID: strings.Repeat("a", 64), UserID: old.Id, Module: "wechat", SubjectType: "account", SubjectID: strings.Repeat("b", 64), SceneID: "default", Revision: 1, NextRevision: 2, JobID: strings.Repeat("f", 32)}
					require.NoError(t, db.Create(&space).Error)
					text := strings.Repeat("合成知识资料。", 15000)
					docs, err := common.Marshal([]model.WorkbenchKnowledgeDocument{{ID: strings.Repeat("c", 64), Name: "manual.md", Text: text, SHA256: model.WorkbenchDigest(text)}})
					require.NoError(t, err)
					version := model.WorkbenchKnowledgeVersion{ID: strings.Repeat("d", 64), SpaceID: space.ID, Revision: 1, Status: "ready", ContentHash: model.WorkbenchDigest(string(docs)), EmbeddingModel: "synthetic-embedding", Documents: model.LongText(docs)}
					require.NoError(t, db.Create(&version).Error)
					job := model.WorkbenchKnowledgeJob{ID: space.JobID, SpaceID: space.ID, VersionID: version.ID, RequestID: strings.Repeat("0", 64), Status: "running", Completed: 1, Total: 1}
					require.NoError(t, db.Create(&job).Error)
					require.NoError(t, db.Create(&model.WorkbenchKnowledgeChunk{ID: strings.Repeat("1", 64), VersionID: version.ID, DocumentID: strings.Repeat("c", 64), Source: "manual.md", Text: "合成知识资料", Vector: "[1,0]"}).Error)
					for range 2 {
						require.NoError(t, db.AutoMigrate(models...))
					}
					var stored model.WorkbenchKnowledgeVersion
					require.NoError(t, db.First(&stored, "id = ?", version.ID).Error)
					assert.Equal(t, version.Documents, stored.Documents)
					assert.Greater(t, len(stored.Documents), 65535, "document snapshots must survive MySQL's TEXT size boundary")
					var owner model.User
					require.NoError(t, db.First(&owner, old.Id).Error)
					assert.Equal(t, old.Quota, owner.Quota)
					assert.True(t, db.Migrator().HasIndex(&model.WorkbenchKnowledgeVersion{}, "wcs_knowledge_version"))
					assert.True(t, db.Migrator().HasIndex(&model.WorkbenchKnowledgeJob{}, "wcs_knowledge_request"))
					require.NoError(t, model.InterruptWorkbenchKnowledgeJobs())
					require.NoError(t, db.First(&job, "id = ?", job.ID).Error)
					assert.Equal(t, "interrupted", job.Status)
					require.NoError(t, db.First(&space, "id = ?", space.ID).Error)
					assert.Equal(t, 1, space.Revision)
					query := "SELECT version()"
					if kind == "sqlite" {
						query = "SELECT sqlite_version()"
					}
					var actual string
					require.NoError(t, db.Raw(query).Scan(&actual).Error)
					t.Logf("knowledge database %s %s, upgrade=%t", kind, actual, upgrade)
				})
			}
		})
	}
}

func TestWorkbenchSMSActivationFlowMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "sms")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-sms-activation-pepper-not-production")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			if kind != "sqlite" && os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN") == "" {
				t.Skip("loopback DSN is not configured")
			}
			t.Setenv("TEST_TASK_DB_DIALECT", kind)
			db, _ := setupPhoneAuthRecovery(t)
			require.NoError(t, db.AutoMigrate(&model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}))
			previousID, previousSecret := common.SmsAliyunAccessKeyId, common.SmsAliyunAccessKeySecret
			previousSign, previousTemplate := common.SmsAliyunSignName, common.SmsAliyunTemplateCode
			previousBypass, previousCrypto := common.PhoneSmsDevBypass, common.CryptoSecret
			t.Cleanup(func() {
				common.SmsAliyunAccessKeyId, common.SmsAliyunAccessKeySecret = previousID, previousSecret
				common.SmsAliyunSignName, common.SmsAliyunTemplateCode = previousSign, previousTemplate
				common.PhoneSmsDevBypass, common.CryptoSecret = previousBypass, previousCrypto
			})
			common.PhoneSmsDevBypass = false
			common.SmsAliyunAccessKeyId, common.SmsAliyunAccessKeySecret = "", ""
			common.SmsAliyunSignName, common.SmsAliyunTemplateCode = "", ""
			common.CryptoSecret = "synthetic-sms-display-encryption"
			common.PhoneRegistrationBonusYuan, common.QuotaForNewUser = 0, 0
			calls := 0
			codes := map[string]string{}
			phoneCodeSender = func(phone, code string) error {
				calls++
				codes[phone] = code
				return nil
			}
			capability := func(ready bool) {
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				WorkbenchCapabilities(c)
				var value struct {
					Data struct {
						Mode   string `json:"phone_login_mode"`
						Length int    `json:"phone_code_length"`
						Ready  bool   `json:"phone_login_ready"`
					} `json:"data"`
				}
				require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &value))
				assert.Equal(t, "sms", value.Data.Mode)
				assert.Equal(t, 6, value.Data.Length)
				assert.Equal(t, ready, value.Data.Ready)
			}
			capability(false)
			assert.False(t, common.PhoneLoginReady())
			phone := "+8613800000091"
			request := phoneChallengeRequest{PhoneE164: phone, IdempotencyKey: strings.Repeat("N", 32), ContractVersion: 2}
			response, unavailable := phoneAuthRequest(t, SendPhoneLoginCode, request)
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
			assert.Equal(t, "PHONE_SMS_NOT_CONFIGURED", unavailable.Code)
			assert.Zero(t, calls)
			common.SmsAliyunAccessKeyId, common.SmsAliyunAccessKeySecret = "synthetic-key-id", "synthetic-secret"
			common.SmsAliyunSignName, common.SmsAliyunTemplateCode = "synthetic-sign", "synthetic-template"
			require.True(t, common.PhoneLoginReady())
			capability(true)
			login := func(phone, key string) phoneAuthTestResponse {
				r, challenge := phoneAuthRequest(t, SendPhoneLoginCode, phoneChallengeRequest{PhoneE164: phone, IdempotencyKey: strings.Repeat(key, 32), ContractVersion: 2})
				require.True(t, challenge.Success, r.Body.String())
				require.Len(t, codes[phone], 6)
				body := phoneLoginRequest{PhoneE164: phone, Code: codes[phone], ChallengeID: challenge.Data.ChallengeID, IdempotencyKey: strings.Repeat(key+"E", 16), ContractVersion: 2}
				r, result := phoneAuthRequest(t, PhoneLogin, body)
				require.True(t, result.Success, r.Body.String())
				assert.Empty(t, result.Data.RelayKey)
				_, replay := phoneAuthRequest(t, PhoneLogin, body)
				require.True(t, replay.Success)
				assert.Equal(t, result.Data.Session.SID, replay.Data.Session.SID)
				return result
			}
			first := login(phone, "A")
			uid := first.Data.User.ID
			identity := model.AuthSessionIdentity{UserID: uid, SessionID: first.Data.Session.SID, SessionVersion: 1, UserAuthVersion: 1}
			public, private, err := ed25519.GenerateKey(rand.Reader)
			require.NoError(t, err)
			open := func(identity model.AuthSessionIdentity, suffix string) error {
				proof := model.WorkbenchAccountSessionProof{PublicKey: base64.StdEncoding.EncodeToString(public), Timestamp: time.Now().Unix(), Nonce: strings.Repeat(suffix, 32)}
				proof.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(proof.Payload(identity))))
				_, _, _, err := model.OpenWorkbenchAccountSession(identity, proof, time.Now().Unix())
				return err
			}
			assert.ErrorIs(t, open(identity, "a"), model.ErrWorkbenchDenied, "SMS verifies the phone without activating the product")
			operator, _ := manualPhoneOperator(t, db)
			license, activation, err := model.IssueWorkbenchUserLicense(uid, 30, time.Now().Unix(), operator)
			require.NoError(t, err)
			assert.Equal(t, "pending", license.Status)
			assert.ErrorIs(t, open(identity, "b"), model.ErrWorkbenchDenied, "an issued but unredeemed code cannot unlock the workbench")
			_, err = model.RedeemWorkbenchAccount(identity, activation, time.Now().Unix())
			require.NoError(t, err)
			require.NoError(t, open(identity, "c"))
			require.NoError(t, db.Model(&model.AuthFlow{}).Where("purpose = ?", "phone_challenge").Update("created_at", time.Now().Add(-2*time.Minute)).Error)
			second := login(phone, "B")
			assert.Equal(t, uid, second.Data.User.ID)
			_, err = model.GetUserSessionCached(first.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive)
			identity.SessionID = second.Data.Session.SID
			require.NoError(t, open(identity, "d"), "activated phones can enter again without another redemption")
			require.NoError(t, db.Model(&model.WorkbenchLicense{}).Where("id = ?", license.ID).Update("expires_at", time.Now().Unix()-1).Error)
			assert.ErrorIs(t, open(identity, "e"), model.ErrWorkbenchDenied, "expired activation must return to activation")
			var grants int64
			require.NoError(t, db.Model(&model.PhoneLoginGrant{}).Count(&grants).Error)
			assert.Zero(t, grants, "SMS accounts require no fixed-code whitelist")
			_, fixed, err := model.IssueFixedPhoneLoginGrant(phone, operator)
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.AuthFlow{}).Where("purpose = ?", "phone_challenge").Update("created_at", time.Now().Add(-2*time.Minute)).Error)
			third := login(phone, "C")
			_, err = model.GetUserSessionCached(third.Data.Session.SID)
			require.NoError(t, err)
			callsBeforeFixed := calls
			// Fixed-code preparation never dispatches SMS, even while SMS is unavailable.
			common.SmsAliyunAccessKeySecret = ""
			capability(false)
			fixedKey := strings.Repeat("F", 32)
			r, challenge := phoneAuthRequest(t, PrepareWorkbenchFixedPhoneChallenge, phoneChallengeRequest{PhoneE164: phone, IdempotencyKey: fixedKey, ContractVersion: 2})
			require.True(t, challenge.Success, r.Body.String())
			assert.NotContains(t, r.Body.String(), fixed)
			_, _, err = model.ReservePhoneChallenge(phone, fixedKey, "123456", time.Now().Add(5*time.Minute))
			assert.ErrorIs(t, err, model.ErrPhoneIdempotencyConflict, "the credential kind cannot change under one challenge identity")
			r, fixedLogin := phoneAuthRequest(t, PhoneLogin, phoneLoginRequest{PhoneE164: phone, Code: fixed, ChallengeID: challenge.Data.ChallengeID, IdempotencyKey: strings.Repeat("G", 32), ContractVersion: 2})
			require.True(t, fixedLogin.Success, r.Body.String())
			assert.Equal(t, uid, fixedLogin.Data.User.ID)
			assert.Equal(t, callsBeforeFixed, calls)
			_, err = model.GetUserSessionCached(third.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive, "both phone credentials share the one-device policy")
			identity.SessionID = fixedLogin.Data.Session.SID
			var currentUser model.User
			require.NoError(t, db.First(&currentUser, uid).Error)
			identity.UserAuthVersion = currentUser.AuthVersion
			require.NoError(t, model.ValidateAuthSessionWithTx(db, identity))
			assert.ErrorIs(t, open(identity, "f"), model.ErrWorkbenchDenied, "the fixed credential cannot bypass expired activation")
			require.NoError(t, model.RevokePhoneLoginGrant(phone, operator))
			_, err = model.GetUserSessionCached(fixedLogin.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive)
			unknown := "+8613800000092"
			r, unknownChallenge := phoneAuthRequest(t, PrepareWorkbenchFixedPhoneChallenge, phoneChallengeRequest{PhoneE164: unknown, IdempotencyKey: strings.Repeat("U", 32), ContractVersion: 2})
			require.True(t, unknownChallenge.Success, r.Body.String())
			_, denied := phoneAuthRequest(t, PhoneLogin, phoneLoginRequest{PhoneE164: unknown, Code: fixed, ChallengeID: unknownChallenge.Data.ChallengeID, IdempotencyKey: strings.Repeat("V", 32), ContractVersion: 2})
			assert.False(t, denied.Success)
			var foreign int64
			require.NoError(t, db.Model(&model.User{}).Where("phone_e164 = ?", unknown).Count(&foreign).Error)
			assert.Zero(t, foreign, "an unapproved credential never creates an account")
		})
	}
}

func TestWorkbenchSoftwareCatalog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	file := filepath.Join(t.TempDir(), "software.json")
	t.Setenv("WORKBENCH_PLATFORM_SOFTWARE_FILE", "")
	router := gin.New()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		router.Handle(method, "/latest", XiaoshuPlatformSoftwareLatest)
		router.Handle(method, "/list", XiaoshuPlatformSoftwareList)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/latest?platform=xhs&arch=win", nil))
	require.Equal(t, http.StatusOK, response.Code)
	assert.Equal(t, "null", response.Body.String())
	t.Setenv("WORKBENCH_PLATFORM_SOFTWARE_FILE", file)
	win := xiaoshuPlatformSoftware{Platform: "xhs", Arch: "win", Version: "1.2.3", DownloadURL: "https://downloads.example.test/qianfan.zip",
		SHA256: strings.Repeat("a", 64), FileSize: 1024, Enabled: true, Latest: true}
	mac := win
	mac.Arch = "arm"
	disabled := win
	disabled.Platform, disabled.Enabled = "dd", false
	data, err := common.Marshal([]xiaoshuPlatformSoftware{win, mac, disabled})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, data, 0600))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, "/latest?platform=xhs&arch=win", nil))
		require.Equal(t, http.StatusOK, response.Code)
		var got xiaoshuPlatformSoftware
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &got))
		assert.Equal(t, "win", got.Arch)
		assert.Equal(t, win.DownloadURL, got.DownloadURL)
		assert.Equal(t, win.SHA256, got.SHA256)
	}
	for _, query := range []string{"platform=dd&arch=win", "platform=xhs&arch=mac-x64", "platform=meituan&arch=win"} {
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/latest?"+query, nil))
		assert.Equal(t, "null", response.Body.String())
	}
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/list", strings.NewReader(`[{"key":"arch","operation":"eq","value":"arm"}]`)))
	require.Equal(t, http.StatusOK, response.Code)
	var page struct {
		List  []xiaoshuPlatformSoftware `json:"list"`
		Total int                       `json:"total"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &page))
	require.Len(t, page.List, 1)
	assert.Equal(t, "arm", page.List[0].Arch)
	assert.Equal(t, 1, page.Total)
	// Publishing the metadata is enough: the next request sees it without restart.
	win.Version = "1.2.4"
	data, err = common.Marshal([]xiaoshuPlatformSoftware{win})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, data, 0600))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/latest?platform=xhs&arch=win", nil))
	assert.Contains(t, response.Body.String(), `"version":"1.2.4"`)
	for _, test := range []struct {
		name   string
		change func(*xiaoshuPlatformSoftware)
	}{
		{"insecure URL", func(item *xiaoshuPlatformSoftware) { item.DownloadURL = "http://downloads.example.test/pkg.zip" }},
		{"missing hash", func(item *xiaoshuPlatformSoftware) { item.SHA256 = "" }},
		{"missing size", func(item *xiaoshuPlatformSoftware) { item.FileSize = 0 }},
		{"invalid version path", func(item *xiaoshuPlatformSoftware) { item.Version = "../outside" }},
		{"unknown architecture", func(item *xiaoshuPlatformSoftware) { item.Arch = "other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := win
			test.change(&item)
			data, err := common.Marshal([]xiaoshuPlatformSoftware{item})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(file, data, 0600))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/latest?platform=xhs&arch=win", nil))
			assert.Equal(t, http.StatusServiceUnavailable, response.Code)
			assert.NotContains(t, response.Body.String(), file)
		})
	}
	for _, duplicate := range []xiaoshuPlatformSoftware{win, {Platform: win.Platform, Arch: win.Arch, Version: "1.2.5", DownloadURL: win.DownloadURL,
		SHA256: win.SHA256, FileSize: win.FileSize, Enabled: true, Latest: true}} {
		data, err = common.Marshal([]xiaoshuPlatformSoftware{win, duplicate})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(file, data, 0600))
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/latest?platform=xhs&arch=win", nil))
		assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	}
}

// Every database is newly created by the existing loopback-only fixture.
// The upgrade branch starts with retained user/token/session records.
// The immediately preceding release had account ownership but no per-session
// public key. Migration must preserve those rows without reviving old sessions.
type workbenchSessionBeforeSingleLogin struct {
	UserID          int
	ParentSID       string `gorm:"type:varchar(64)"`
	UserAuthVersion int64
	ID              string `gorm:"type:char(64);primaryKey"`
	LicenseID       int
	Version         int64
	ExpiresAt       int64
	RevokedAt       int64
}

func TestWorkbenchModulesMatrix(t *testing.T) {
	previousSecure := common.SessionCookieSecure
	common.SessionCookieSecure = true
	t.Cleanup(func() { common.SessionCookieSecure = previousSecure })
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-platform-permissions-pepper")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://console.test")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback DSN is not configured")
			}
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := newAuditTestDatabase(t, kind, dsn)
					db = db.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
					connection, err := db.DB()
					require.NoError(t, err)
					connection.SetMaxOpenConns(1)
					t.Cleanup(func() { assert.NoError(t, connection.Close()) })
					typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
					useLogExportDatabases(t, db, db, typ, typ)
					require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.UserSession{}, &model.AuthFlow{}, &model.PhoneLoginGrant{}, &model.ExternalIdentityClaim{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}, &model.AuditLog{}))
					operator, rootToken := manualPhoneOperator(t, db)
					phoneA, phoneB := "+8613800000081", "+8613800000082"
					seedWorkbenchPhoneAccounts(t, db, phoneA, phoneB)
					a := model.User{Username: "module-owner", AffCode: "module-owner", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneA, Quota: 123456}
					b := model.User{Username: "module-other", AffCode: "module-other", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneB}
					require.NoError(t, db.Create(&a).Error)
					require.NoError(t, db.Create(&b).Error)
					now := time.Now().Unix()
					license := model.WorkbenchLicense{UserID: a.Id, Name: "retained activation", CodeHash: model.WorkbenchDigest("module-legacy"), Status: "enabled", BoundAt: now, Version: 1, ExpiresAt: now + 86400}
					if upgrade {
						require.NoError(t, db.Create(&license).Error)
					}
					for range 2 {
						require.NoError(t, db.AutoMigrate(&model.WorkbenchModuleAccess{}))
						require.NoError(t, model.MigrateWorkbenchModules(db))
					}
					grant, err := model.WorkbenchModuleGrants(db, a.Id)
					require.NoError(t, err)
					if upgrade {
						assert.ElementsMatch(t, []string{"wechat", "wecom", "douyin", "taobao", "shipinhao", "kuaishou", "xiaohongshu", "pinduoduo", "jingdong", "ali1688"}, grant.Modules)
						assert.NotContains(t, grant.Modules, "boss", "upgrade preserves only the platforms available before recruitment")
					} else {
						assert.Empty(t, grant.Modules)
					}
					other, err := model.WorkbenchModuleGrants(db, b.Id)
					require.NoError(t, err)
					assert.Empty(t, other.Modules, "new accounts receive no modules")
					grant, err = model.SetWorkbenchModules(operator, a.Id, []string{"wechat", "xiaohongshu", "boss"}, grant.Revision)
					require.NoError(t, err)
					assert.NoError(t, model.RequireWorkbenchModule(db, a.Id, "wechat"))
					assert.NoError(t, model.RequireWorkbenchModule(db, a.Id, "xiaohongshu"))
					assert.NoError(t, model.RequireWorkbenchModule(db, a.Id, "boss"))
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, b.Id, "boss"), model.ErrWorkbenchModuleDenied)
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, a.Id, "wecom"), model.ErrWorkbenchModuleDenied)
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, b.Id, "wechat"), model.ErrWorkbenchModuleDenied)
					_, err = model.SetWorkbenchModules(operator, a.Id, []string{"douyin"}, grant.Revision-1)
					assert.ErrorIs(t, err, model.ErrWorkbenchModuleConflict)
					_, err = model.SetWorkbenchModules(operator, a.Id, []string{"unknown"}, grant.Revision)
					assert.Error(t, err)
					_, err = model.SetWorkbenchModules(operator, a.Id, []string{"wechat", "wechat"}, grant.Revision)
					assert.Error(t, err)
					app := gin.New()
					admin := app.Group("/modules", middleware.RootAuth())
					admin.GET("", ListWorkbenchUserModules)
					admin.POST("", middleware.SessionCookieOriginGuard(), UpdateWorkbenchUserModules)
					request := func(method, path, token, origin string, body any) *httptest.ResponseRecorder {
						data, err := common.Marshal(body)
						require.NoError(t, err)
						req := httptest.NewRequest(method, "https://console.test"+path, bytes.NewReader(data))
						req.Header.Set("Content-Type", "application/json")
						if token != "" {
							req.Header.Set("Authorization", "Bearer "+token)
						}
						if origin != "" {
							req.Header.Set("Origin", origin)
						}
						response := httptest.NewRecorder()
						app.ServeHTTP(response, req)
						return response
					}
					assert.Equal(t, http.StatusUnauthorized, request("GET", "/modules?user_ids="+strconv.Itoa(a.Id), "", "", nil).Code)
					listed := request("GET", "/modules?user_ids="+strconv.Itoa(a.Id), rootToken, "", nil)
					require.Equal(t, 200, listed.Code, listed.Body.String())
					assert.Contains(t, listed.Body.String(), "xiaohongshu")
					update := gin.H{"user_id": a.Id, "modules": []string{"wechat"}, "revision": grant.Revision}
					assert.Equal(t, 403, request("POST", "/modules", rootToken, "https://foreign.test", update).Code)
					require.Equal(t, 200, request("POST", "/modules", rootToken, "https://console.test", update).Code)
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, a.Id, "xiaohongshu"), model.ErrWorkbenchModuleDenied, "revocation takes effect on the next request")
					assert.NoError(t, model.RequireWorkbenchModule(db, a.Id, "wechat"), "unrelated module remains available")
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, a.Id, "boss"), model.ErrWorkbenchModuleDenied)
					require.NoError(t, model.MigrateWorkbenchModules(db))
					assert.ErrorIs(t, model.RequireWorkbenchModule(db, a.Id, "xiaohongshu"), model.ErrWorkbenchModuleDenied, "restart cannot re-grant revoked modules")
					var retained model.User
					require.NoError(t, db.First(&retained, a.Id).Error)
					assert.Equal(t, a.Quota, retained.Quota)
				})
			}
		})
	}
}

func TestWorkbenchModuleSignedRoutesRejectCrossPlatformAndRevokedAccess(t *testing.T) {
	secret := common.CryptoSecret
	common.CryptoSecret = "synthetic-module-display-encryption"
	t.Cleanup(func() { common.CryptoSecret = secret })
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-module-routes-pepper-not-production")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://console.test")
	db, _ := setupPhoneAuthRecovery(t)
	require.NoError(t, db.AutoMigrate(&model.WorkbenchModuleAccess{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}))
	operator, _ := manualPhoneOperator(t, db)
	phone := "+8613800000083"
	seedWorkbenchPhoneAccounts(t, db, phone)
	user := model.User{Username: "module-route-user", AffCode: "module-route-user", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phone, Quota: 123456}
	require.NoError(t, db.Create(&user).Error)
	bundle, err := service.CreateLoginSession(user.Id, "phone", "127.0.0.1", "module-fixture")
	require.NoError(t, err)
	identity := model.AuthSessionIdentity{UserID: user.Id, SessionID: bundle.Session.SID, SessionVersion: 1, UserAuthVersion: 1}
	_, code, err := model.IssueWorkbenchUserLicense(user.Id, 30, time.Now().Unix(), operator)
	require.NoError(t, err)
	_, err = model.RedeemWorkbenchAccount(identity, code, time.Now().Unix())
	require.NoError(t, err)
	assert.ErrorIs(t, model.RequireWorkbenchModule(db, user.Id, "wechat"), model.ErrWorkbenchModuleDenied, "account activation does not grant a platform")
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{71}, 32))
	claim := model.WorkbenchAccountSessionProof{PublicKey: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)), Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24)}
	claim.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(claim.Payload(identity))))
	_, _, token, err := model.OpenWorkbenchAccountSession(identity, claim, time.Now().Unix())
	require.NoError(t, err)
	_, err = model.SetWorkbenchModules(identity, user.Id, []string{"wechat"}, 0)
	assert.ErrorIs(t, err, model.ErrWorkbenchModuleDenied, "a customer cannot grant its own platform access")
	grant, err := model.SetWorkbenchModules(operator, user.Id, []string{"wechat", "xiaohongshu", "ali1688"}, 0)
	require.NoError(t, err)
	app := gin.New()
	attempts := 0
	app.GET("/fixture/platforms", func(c *gin.Context) { c.Set("xiaoshu_user_id", user.Id) }, XiaoshuGetPlatformList)
	app.GET("/api/wechat-service/modules", middleware.WorkbenchLicenseAuth("/modules", false), GetWorkbenchModules)
	app.POST("/wechat-service/modules/:module/v1/chat/completions", middleware.WorkbenchModuleRelayAuth("/v1/chat/completions"), func(c *gin.Context) {
		attempts++
		assert.Equal(t, "/v1/chat/completions", c.Request.URL.Path)
		assert.Empty(t, c.GetHeader("X-Workbench-Signature"))
		if c.Param("module") == "boss" {
			other := model.NewLogOther()
			model.RecordXiaoshuAttribution(c, other)
			assert.Equal(t, "boss", other.Snapshot()["admin_info"].(map[string]any)[model.XiaoshuProductKey])
			assert.Equal(t, "boss", other.Snapshot()["admin_info"].(map[string]any)[model.XiaoshuChannelKey])
			assert.Empty(t, c.GetHeader(model.XiaoshuShopHeader), "recruitment cannot inherit a commerce shop")
		}
		c.JSON(200, gin.H{"accepted": true})
	})
	app.POST("/wechat-service/v1/chat/completions", middleware.WorkbenchLicenseAuth("/v1/chat/completions", true), func(c *gin.Context) { attempts++; c.Status(200) })
	request := func(method, path, resource string) *httptest.ResponseRecorder {
		body := []byte(`{"model":"synthetic"}`)
		if method == "GET" {
			body = nil
		}
		proof := model.WorkbenchRequestProof{Token: token, Method: method, Resource: resource, HardwareHash: model.WorkbenchDigest(claim.PublicKey), Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24), BodyHash: model.WorkbenchDigest(string(body))}
		proof.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(proof.Payload())))
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(proof.Timestamp, 10))
		req.Header.Set("X-Workbench-Nonce", proof.Nonce)
		req.Header.Set("X-Workbench-Hardware", proof.HardwareHash)
		req.Header.Set("X-Workbench-Signature", proof.Signature)
		req.Header.Set(model.XiaoshuProductHeader, "ecommerce")
		req.Header.Set(model.XiaoshuChannelHeader, "douyin")
		req.Header.Set(model.XiaoshuShopHeader, "synthetic-commerce-shop")
		response := httptest.NewRecorder()
		app.ServeHTTP(response, req)
		return response
	}
	permission := request("GET", "/api/wechat-service/modules", "/modules")
	require.Equal(t, 200, permission.Code, permission.Body.String())
	var result struct {
		Data struct {
			Grant map[string]string `json:"grant"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(permission.Body.Bytes(), &result))
	payload, err := base64.StdEncoding.DecodeString(result.Data.Grant["payload"])
	require.NoError(t, err)
	signature, err := base64.StdEncoding.DecodeString(result.Data.Grant["signature"])
	require.NoError(t, err)
	serverKey, err := service.WorkbenchSigningKey()
	require.NoError(t, err)
	assert.True(t, ed25519.Verify(serverKey.Public().(ed25519.PublicKey), payload, signature))
	assert.Contains(t, string(payload), bundle.Session.SID)
	assert.Contains(t, string(payload), `"purpose":"modules-v1"`)
	path := func(module string) string { return "/wechat-service/modules/" + module + "/v1/chat/completions" }
	catalog := httptest.NewRecorder()
	app.ServeHTTP(catalog, httptest.NewRequest("GET", "/fixture/platforms", nil))
	assert.Contains(t, catalog.Body.String(), `"code":"1688"`)
	assert.Contains(t, catalog.Body.String(), `"code":"xiaohongshu"`)
	assert.NotContains(t, catalog.Body.String(), `"code":"douyin"`)
	resource := func(module string) string { return "/modules/" + module + "/v1/chat/completions" }
	assert.Equal(t, 200, request("POST", path("wechat"), resource("wechat")).Code)
	assert.Equal(t, 403, request("POST", path("wecom"), resource("wecom")).Code)
	assert.Equal(t, 403, request("POST", path("boss"), resource("boss")).Code, "commerce access never grants recruitment")
	assert.Equal(t, 401, request("POST", path("xiaohongshu"), resource("wechat")).Code, "signature binds the platform")
	assert.Equal(t, 403, request("POST", "/wechat-service/v1/chat/completions", "/v1/chat/completions").Code, "unscoped relay cannot bypass module checks")
	_, err = model.SetWorkbenchModules(operator, user.Id, []string{"wechat"}, grant.Revision)
	require.NoError(t, err)
	assert.Equal(t, 403, request("POST", path("xiaohongshu"), resource("xiaohongshu")).Code)
	assert.Equal(t, 200, request("POST", path("wechat"), resource("wechat")).Code)
	grant, err = model.WorkbenchModuleGrants(db, user.Id)
	require.NoError(t, err)
	grant, err = model.SetWorkbenchModules(operator, user.Id, []string{"wechat", "boss"}, grant.Revision)
	require.NoError(t, err)
	assert.Equal(t, 401, request("POST", path("boss"), resource("wechat")).Code, "commerce signatures cannot authorize recruitment")
	assert.Equal(t, 200, request("POST", path("boss"), resource("boss")).Code)
	_, err = model.SetWorkbenchModules(operator, user.Id, []string{"wechat"}, grant.Revision)
	require.NoError(t, err)
	assert.Equal(t, 403, request("POST", path("boss"), resource("boss")).Code, "recruitment revocation applies to the next signed request")
	assert.Equal(t, 3, attempts, "only authorized scoped requests reach relay; no real upstream used")
}

func TestWorkbenchUserActivationDurationMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-user-activation-pepper-not-production")
	previousSecret := common.CryptoSecret
	common.CryptoSecret = "synthetic-display-encryption-not-production"
	t.Cleanup(func() { common.CryptoSecret = previousSecret })
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			if kind != "sqlite" && os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN") == "" {
				t.Skip("loopback DSN is not configured")
			}
			t.Setenv("TEST_TASK_DB_DIALECT", kind)
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := setupPhoneAuthRecovery(t)
					require.NoError(t, db.AutoMigrate(&model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}))
					legacy := model.WorkbenchLicense{Name: "retained absolute expiry", CodeHash: model.WorkbenchDigest("legacy-user-duration"), Status: "enabled", Version: 4, ExpiresAt: time.Now().Unix() + 86400}
					if upgrade {
						require.NoError(t, db.Create(&legacy).Error)
						require.NoError(t, db.Migrator().DropColumn(&model.WorkbenchLicense{}, "code_ciphertext"))
						require.NoError(t, db.Migrator().DropColumn(&model.WorkbenchLicense{}, "duration_days"))
					}
					for range 2 {
						require.NoError(t, db.AutoMigrate(&model.WorkbenchLicense{}))
					}
					if upgrade {
						var retained model.WorkbenchLicense
						require.NoError(t, db.First(&retained, legacy.ID).Error)
						assert.Equal(t, legacy.ExpiresAt, retained.ExpiresAt)
						assert.Equal(t, legacy.Version, retained.Version)
						assert.Equal(t, legacy.CodeHash, retained.CodeHash)
						assert.Zero(t, retained.DurationDays)
						value, err := retained.ActivationCodeForDisplay()
						require.NoError(t, err)
						assert.Empty(t, value, "legacy verifiers cannot be reversed")
					}
					operator, _ := manualPhoneOperator(t, db)
					phoneA, phoneB := "+8613800000071", "+8613800000072"
					seedWorkbenchPhoneAccounts(t, db, phoneA, phoneB)
					owner := model.User{Username: "duration-owner", AffCode: "duration-owner", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneA, Quota: 123456}
					other := model.User{Username: "duration-other", AffCode: "duration-other", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneB}
					require.NoError(t, db.Create(&owner).Error)
					require.NoError(t, db.Create(&other).Error)
					now := time.Now().Unix()
					identity := func(user model.User, sid string) model.AuthSessionIdentity {
						require.NoError(t, db.Create(&model.UserSession{SID: sid, UserID: user.Id, Version: 1, UserAuthVersion: 1, Status: "active", LoginMethod: "phone", RefreshHash: sid, ExpiresAt: now + 10*86400}).Error)
						return model.AuthSessionIdentity{UserID: user.Id, SessionID: sid, SessionVersion: 1, UserAuthVersion: 1}
					}
					a, b := identity(owner, "duration-owner"), identity(other, "duration-other")
					for _, days := range []int{0, -1, 3651} {
						_, _, err := model.IssueWorkbenchUserLicense(owner.Id, days, now, operator)
						assert.Error(t, err)
					}
					license, code, err := model.IssueWorkbenchUserLicense(owner.Id, 2, now, operator)
					require.NoError(t, err)
					assert.Equal(t, "pending", license.Status)
					assert.Zero(t, license.ExpiresAt)
					assert.Equal(t, owner.Id, license.UserID)
					value, err := license.ActivationCodeForDisplay()
					require.NoError(t, err)
					assert.Equal(t, code, value)
					assert.NotContains(t, license.CodeCiphertext, code)
					encoded, err := common.Marshal(license)
					require.NoError(t, err)
					assert.NotContains(t, string(encoded), code)
					assert.NotContains(t, string(encoded), "code_ciphertext")
					copied := *license
					copied.UserID = other.Id
					_, err = copied.ActivationCodeForDisplay()
					assert.Error(t, err, "display ciphertext cannot move between accounts")
					secret := common.CryptoSecret
					common.CryptoSecret = ""
					_, _, err = model.IssueWorkbenchUserLicense(owner.Id, 7, now, operator)
					common.CryptoSecret = secret
					assert.Error(t, err, "a failed replacement must roll back")
					require.NoError(t, db.First(license, license.ID).Error)
					assert.Equal(t, "pending", license.Status)
					value, err = license.ActivationCodeForDisplay()
					require.NoError(t, err)
					assert.Equal(t, code, value, "failed replacement retains the previous code")
					key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{37}, 32))
					claim := func(at int64) model.WorkbenchAccountSessionProof {
						p := model.WorkbenchAccountSessionProof{PublicKey: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)), Timestamp: at, Nonce: common.GetRandomString(24)}
						p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(p.Payload(a))))
						return p
					}
					_, _, _, err = model.OpenWorkbenchAccountSession(a, claim(now), now)
					assert.Error(t, err, "preassigned code must not open access before redemption")
					_, err = model.RedeemWorkbenchAccount(b, code, now)
					assert.Error(t, err, "another customer cannot redeem it")
					activatedAt := now + 3600
					active, err := model.RedeemWorkbenchAccount(a, code, activatedAt)
					require.NoError(t, err)
					assert.Equal(t, activatedAt+2*86400, active.ExpiresAt)
					repeated, err := model.RedeemWorkbenchAccount(a, code, activatedAt+60)
					require.NoError(t, err)
					assert.Equal(t, active.ExpiresAt, repeated.ExpiresAt, "repeated activation cannot extend expiry")
					_, session, token, err := model.OpenWorkbenchAccountSession(a, claim(activatedAt), activatedAt)
					require.NoError(t, err)
					request := func(at int64) model.WorkbenchRequestProof {
						p := model.WorkbenchRequestProof{Token: token, Method: "GET", Resource: "/license/check", HardwareHash: session.DeviceHash, Timestamp: at, Nonce: common.GetRandomString(24), BodyHash: model.WorkbenchDigest("")}
						p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(p.Payload())))
						return p
					}
					_, _, _, err = model.AuthenticateWorkbenchAccount(request(active.ExpiresAt-1), active.ExpiresAt-1)
					require.NoError(t, err)
					_, _, _, err = model.AuthenticateWorkbenchAccount(request(active.ExpiresAt), active.ExpiresAt)
					assert.Error(t, err, "the exact expiry boundary rejects relay access")
					replacement, replacementCode, err := model.IssueWorkbenchUserLicense(owner.Id, 7, now, operator)
					require.NoError(t, err)
					assert.NotEqual(t, code, replacementCode)
					assert.Zero(t, replacement.ExpiresAt)
					_, err = model.RedeemWorkbenchAccount(a, code, now)
					assert.Error(t, err, "reset permanently invalidates the old code")
					require.NoError(t, db.First(license, license.ID).Error)
					assert.Empty(t, license.CodeCiphertext)
					require.NoError(t, db.First(session, "id = ?", session.ID).Error)
					assert.Equal(t, now, session.RevokedAt)
					require.NoError(t, model.ValidateAuthSessionWithTx(db, a), "reset retains phone login")
					require.NoError(t, db.First(&owner, owner.Id).Error)
					assert.Equal(t, 123456, owner.Quota)
				})
			}
		})
	}
}

func (workbenchSessionBeforeSingleLogin) TableName() string { return "workbench_sessions" }

func TestWorkbenchUserActivationRootProofAndDisplay(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-user-display-pepper-not-production")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://console.test")
	previous := common.CryptoSecret
	common.CryptoSecret = "synthetic-user-display-encryption-not-production"
	t.Cleanup(func() { common.CryptoSecret = previous })
	db, _ := setupPhoneAuthRecovery(t)
	require.NoError(t, db.AutoMigrate(&model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.UserAccessToken{}))
	identity, token := manualPhoneOperator(t, db)
	phone := "+8613800000073"
	seedWorkbenchPhoneAccounts(t, db, phone)
	owner := model.User{Username: "display-owner", AffCode: "display-owner", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phone}
	require.NoError(t, db.Create(&owner).Error)
	app := gin.New()
	group := app.Group("/api/wechat-service/licenses", middleware.RootAuth())
	group.GET("", ListWorkbenchLicenses)
	group.GET("/accounts", ListWorkbenchUserLicenses)
	group.POST("", middleware.SessionCookieOriginGuard(), IssueWorkbenchLicense)
	request := func(method, path, bearer, proof string, body any) *httptest.ResponseRecorder {
		encoded, err := common.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, "https://console.test/api/wechat-service/licenses"+path, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://console.test")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if proof != "" {
			req.Header.Set("X-Security-Proof", proof)
		}
		response := httptest.NewRecorder()
		app.ServeHTTP(response, req)
		return response
	}
	operation := service.WorkbenchLicenseIssueContext{UserID: owner.Id, DurationDays: 30}
	encoded, err := common.Marshal(operation)
	require.NoError(t, err)
	requirements, err := service.GetVerificationRequirements(identity, service.VerificationScopeWorkbenchLicenseIssue)
	require.NoError(t, err)
	require.Equal(t, []service.VerificationMethodOption{{Method: service.VerificationMethodSession, Available: true}}, requirements.Methods, "product code issuance uses the completed root login without a second password")
	verified, err := service.VerifySecurityInput(identity, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: encoded})
	require.NoError(t, err)
	proof := verified.ProofToken
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, "", token, "", operation).Code)
	for _, altered := range []service.WorkbenchLicenseIssueContext{{UserID: owner.Id, DurationDays: 31}, {UserID: owner.Id + 1, DurationDays: 30}} {
		assert.Equal(t, http.StatusForbidden, request(http.MethodPost, "", token, proof, altered).Code)
	}
	created := request(http.MethodPost, "", token, proof, operation)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	var issued struct {
		Data struct {
			Code string `json:"activation_code"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(created.Body.Bytes(), &issued))
	require.NotEmpty(t, issued.Data.Code)
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, "", token, proof, operation).Code, "proof is one-use")
	path := "/accounts?user_ids=" + strconv.Itoa(owner.Id)
	assert.Equal(t, http.StatusUnauthorized, request(http.MethodGet, path, "", "", nil).Code)
	for _, invalid := range []string{"", "0", "-1", "oops", strings.Repeat("1,", 200) + "1"} {
		assert.Equal(t, http.StatusBadRequest, request(http.MethodGet, "/accounts?user_ids="+invalid, token, "", nil).Code)
	}
	listed := request(http.MethodGet, path, token, "", nil)
	require.Equal(t, http.StatusOK, listed.Code)
	assert.Contains(t, listed.Body.String(), issued.Data.Code)
	assert.Contains(t, listed.Body.String(), `"duration_days":30`)
	assert.Contains(t, listed.Body.String(), `"expires_at":0`)
	assert.Contains(t, listed.Header().Get("Cache-Control"), "no-store")
	assert.NotContains(t, listed.Body.String(), "code_hash")
	assert.NotContains(t, listed.Body.String(), "code_ciphertext")
	assert.NotContains(t, request(http.MethodGet, "", token, "", nil).Body.String(), issued.Data.Code, "generic license responses omit the secret")
	patValue := model.AccessTokenPrefix + "synthetic-user-activation-pat"
	pat := model.UserAccessToken{UserId: identity.UserID, Name: "activation-display-denied", TokenHash: model.AccessTokenFingerprint(patValue)}
	require.NoError(t, pat.SetScopes([]string{"user:read"}))
	require.NoError(t, model.CreateUserAccessToken(identity.UserID, &pat, 10))
	assert.Equal(t, http.StatusForbidden, request(http.MethodGet, path, patValue, "", nil).Code)
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, "", patValue, proof, operation).Code)
	for _, role := range []int{common.RoleCommonUser, common.RoleAdminUser} {
		user := owner
		if role == common.RoleAdminUser {
			user = model.User{Username: "activation-display-admin", AffCode: "activation-display-admin", Role: role, Status: 1, AuthVersion: 1}
			require.NoError(t, db.Create(&user).Error)
		}
		require.NoError(t, model.PublishUserAuthCache(user.Id))
		bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "synthetic-display")
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, request(http.MethodGet, path, bundle.AccessToken, "", nil).Code)
		actor, err := service.ParseAccessToken(bundle.AccessToken)
		require.NoError(t, err)
		_, err = service.VerifySecurityInput(actor, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: encoded})
		assert.ErrorIs(t, err, service.ErrVerificationForbidden)
	}
	var audits []model.AuditLog
	require.NoError(t, db.Find(&audits).Error)
	require.NotEmpty(t, audits)
	encoded, err = common.Marshal(audits)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), issued.Data.Code)
	assert.NotContains(t, string(encoded), "code_ciphertext")
	operationBody, err := common.Marshal(operation)
	require.NoError(t, err)
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "false")
	legacyBody, err := common.Marshal(service.WorkbenchLicenseIssueContext{Name: "Legacy activation", TokenID: 1})
	require.NoError(t, err)
	_, err = service.VerifySecurityInput(identity, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: legacyBody})
	assert.ErrorIs(t, err, service.ErrProofMethod, "non-product issuance retains interactive verification")
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	manageBody, err := common.Marshal(service.WorkbenchLicenseManageContext{ID: 1, Action: "revoke"})
	require.NoError(t, err)
	_, err = service.VerifySecurityInput(identity, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseManage, Context: manageBody})
	assert.Error(t, err, "other administrative operations cannot use session-only verification")
	verified, err = service.VerifySecurityInput(identity, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: operationBody})
	require.NoError(t, err)
	require.NoError(t, db.Model(&model.AuthFlow{}).Where("purpose = ? AND user_id = ?", model.AuthFlowPurposeSecurityProof, identity.UserID).Update("expires_at", time.Now().Add(-time.Minute)).Error)
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, "", token, verified.ProofToken, operation).Code, "expired proofs remain unusable")
	require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", identity.SessionID).Update("expires_at", time.Now().Unix()-1).Error)
	_, err = service.VerifySecurityInput(identity, service.VerificationInput{Method: service.VerificationMethodSession, Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: operationBody})
	assert.Error(t, err, "an expired root login cannot obtain a new proof")
}

func TestWorkbenchFixedCodeDisplayMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "whitelist_fixed")
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			if kind != "sqlite" && os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN") == "" {
				t.Skip("loopback DSN is not configured")
			}
			t.Setenv("TEST_TASK_DB_DIALECT", kind)
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := setupPhoneAuthRecovery(t)
					require.NoError(t, db.AutoMigrate(&model.WorkbenchSession{}, &model.WorkbenchLicense{}, &model.WorkbenchNonce{}))
					operator, token := manualPhoneOperator(t, db)
					if upgrade {
						legacy := model.PhoneLoginGrant{PhoneE164: "+8613800000060", GrantID: "legacy-display", CodeHash: "legacy-verifier", CodeKind: model.PhoneLoginFixedCodeKind}
						require.NoError(t, db.Create(&legacy).Error)
						require.NoError(t, db.Migrator().DropColumn(&model.PhoneLoginGrant{}, "code_ciphertext"))
						for range 2 {
							require.NoError(t, db.AutoMigrate(&model.PhoneLoginGrant{}))
						}
						var retained model.PhoneLoginGrant
						require.NoError(t, db.First(&retained, "phone_e164 = ?", legacy.PhoneE164).Error)
						assert.Equal(t, legacy.CodeHash, retained.CodeHash)
						value, err := retained.FixedCodeForDisplay()
						require.NoError(t, err)
						assert.Empty(t, value, "hash-only legacy codes cannot be invented")
					}
					phone := "+8613800000061"
					grant, code, err := model.IssueFixedPhoneLoginGrant(phone, operator)
					require.NoError(t, err)
					var stored model.PhoneLoginGrant
					require.NoError(t, db.First(&stored, "phone_e164 = ?", phone).Error)
					require.NotEmpty(t, stored.CodeCiphertext)
					assert.NotContains(t, stored.CodeCiphertext, code)
					encoded, err := common.Marshal(stored)
					require.NoError(t, err)
					assert.NotContains(t, string(encoded), code)
					assert.NotContains(t, string(encoded), "code_ciphertext")
					value, err := stored.FixedCodeForDisplay()
					require.NoError(t, err)
					assert.Equal(t, code, value)
					wrong := "0" + code[1:]
					if code[0] == '0' {
						wrong = "1" + code[1:]
					}
					assert.ErrorIs(t, stored.SealFixedCode(wrong), model.ErrPhoneCodeInvalid)
					require.NoError(t, stored.SealFixedCode(code), "a verified known legacy value can be retained without resetting it")
					assert.NotEqual(t, grant.CodeCiphertext, stored.CodeCiphertext, "fresh encryption uses a fresh nonce")
					copied := *grant
					copied.PhoneE164 = "+8613800000062"
					_, err = copied.FixedCodeForDisplay()
					assert.Error(t, err, "ciphertext is bound to its exact phone")
					copied = *grant
					copied.CodeHash = "different-verifier"
					_, err = copied.FixedCodeForDisplay()
					assert.Error(t, err, "display cannot be separated from the current verifier")
					app := gin.New()
					app.GET("/api/option/phone_login_grants", middleware.RootAuth(), ListPhoneLoginGrants)
					app.POST("/api/option/phone_login_grants", middleware.RootAuth(), ManagePhoneLoginGrant)
					request := func(access string) *httptest.ResponseRecorder {
						r := httptest.NewRequest(http.MethodGet, "/api/option/phone_login_grants", nil)
						if access != "" {
							r.Header.Set("Authorization", "Bearer "+access)
						}
						response := httptest.NewRecorder()
						app.ServeHTTP(response, r)
						return response
					}
					assert.Equal(t, http.StatusUnauthorized, request("").Code)
					listed := request(token)
					require.Equal(t, http.StatusOK, listed.Code)
					assert.Contains(t, listed.Body.String(), code)
					assert.Contains(t, listed.Header().Get("Cache-Control"), "no-store")
					assert.NotContains(t, listed.Body.String(), grant.CodeCiphertext)
					assert.NotContains(t, listed.Body.String(), grant.CodeHash)
					require.NoError(t, db.AutoMigrate(&model.UserAccessToken{}))
					patValue := model.AccessTokenPrefix + "synthetic-fixed-display-pat"
					pat := model.UserAccessToken{UserId: operator.UserID, Name: "display-read-denied", TokenHash: model.AccessTokenFingerprint(patValue)}
					require.NoError(t, pat.SetScopes([]string{"option:read"}))
					require.NoError(t, model.CreateUserAccessToken(operator.UserID, &pat, 10))
					assert.Equal(t, http.StatusForbidden, request(patValue).Code)
					for _, role := range []int{common.RoleCommonUser, common.RoleAdminUser} {
						user := model.User{Username: fmt.Sprintf("display-role-%d", role), AffCode: fmt.Sprintf("display-role-%d", role), Role: role, Status: common.UserStatusEnabled, AuthVersion: 1}
						if role == common.RoleCommonUser {
							user.PhoneE164 = &phone
						}
						require.NoError(t, db.Create(&user).Error)
						require.NoError(t, model.PublishUserAuthCache(user.Id))
						bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "display-role-test")
						require.NoError(t, err)
						assert.Equal(t, http.StatusForbidden, request(bundle.AccessToken).Code)
					}
					operation := service.PhoneLoginGrantContext{PhoneE164: phone, Action: "issue_fixed"}
					body, err := common.Marshal(operation)
					require.NoError(t, err)
					binding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeAdminPhoneGrant, Context: body})
					require.NoError(t, err)
					proof, _, err := service.IssueSecurityProof(operator, service.VerificationMethodPassword, binding)
					require.NoError(t, err)
					reset := httptest.NewRequest(http.MethodPost, "/api/option/phone_login_grants", bytes.NewReader(body))
					reset.Header.Set("Authorization", "Bearer "+token)
					reset.Header.Set("X-Security-Proof", proof)
					reset.Header.Set("Content-Type", "application/json")
					resetResult := httptest.NewRecorder()
					app.ServeHTTP(resetResult, reset)
					require.Equal(t, http.StatusOK, resetResult.Code)
					var issued struct {
						Success bool `json:"success"`
						Data    struct {
							Code string `json:"code"`
						} `json:"data"`
					}
					require.NoError(t, common.Unmarshal(resetResult.Body.Bytes(), &issued))
					require.True(t, issued.Success)
					replacement := issued.Data.Code
					require.Len(t, replacement, 16)
					listed = request(token)
					require.Equal(t, http.StatusOK, listed.Code)
					assert.Contains(t, listed.Body.String(), replacement)
					assert.NotContains(t, listed.Body.String(), code)
					var audits []model.AuditLog
					require.NoError(t, db.Find(&audits).Error)
					require.NotEmpty(t, audits)
					encoded, err = common.Marshal(audits)
					require.NoError(t, err)
					assert.Contains(t, string(encoded), "phone_login_grant.issue")
					assert.NotContains(t, string(encoded), code)
					assert.NotContains(t, string(encoded), replacement)
					assert.NotContains(t, string(encoded), grant.CodeCiphertext)
					require.NoError(t, model.RevokePhoneLoginGrant(phone, operator))
					listed = request(token)
					assert.NotContains(t, listed.Body.String(), replacement)
					require.NoError(t, db.First(&stored, "phone_e164 = ?", phone).Error)
					assert.Empty(t, stored.CodeCiphertext)
					assert.Empty(t, stored.CodeHash)
				})
			}
		})
	}
}

func TestWorkbenchPhoneWhitelistMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "whitelist_fixed")
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			if kind != "sqlite" && os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN") == "" {
				t.Skip("loopback DSN is not configured")
			}
			t.Setenv("TEST_TASK_DB_DIALECT", kind)
			db, _ := setupPhoneAuthRecovery(t)
			require.NoError(t, db.AutoMigrate(&model.WorkbenchSession{}, &model.WorkbenchLicense{}, &model.WorkbenchNonce{}))
			common.PhoneLoginEnabled, common.PhoneRegistrationBonusYuan, common.QuotaForNewUser = false, 0, 0
			phoneCodeSender = func(string, string) error { t.Fatal("whitelist sign-in must not send SMS"); return nil }
			operator, _ := manualPhoneOperator(t, db)
			phone := "+8613800000051"
			grant, code, err := model.IssueFixedPhoneLoginGrant(phone, operator)
			require.NoError(t, err)
			require.Len(t, code, 16)
			assert.NotContains(t, grant.CodeHash, code)
			assert.Zero(t, grant.ExpiresAt)
			_, _, err = model.IssuePhoneLoginGrant(phone, operator)
			assert.ErrorIs(t, err, model.ErrPhoneGrantNotAllowed, "product whitelist does not accept temporary or global bypass codes")
			firstRequest := fixedPhoneRequest(t, db, phone, code)
			response, first := phoneAuthRequest(t, PhoneLogin, firstRequest)
			require.True(t, first.Success, response.Body.String())
			assert.Empty(t, first.Data.RelayKey)
			_, second := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, code))
			require.True(t, second.Success)
			assert.Equal(t, first.Data.User.ID, second.Data.User.ID)
			_, err = model.GetUserSessionCached(first.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive)
			_, denied := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, "+8613800000052", code))
			assert.False(t, denied.Success)
			var foreign int64
			require.NoError(t, db.Model(&model.User{}).Where("phone_e164 = ?", "+8613800000052").Count(&foreign).Error)
			assert.Zero(t, foreign)
			require.NoError(t, model.RevokePhoneLoginGrant(phone, operator))
			_, err = model.GetUserSessionCached(second.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive)
			_, err = service.CreateLoginSession(first.Data.User.ID, "password", "127.0.0.1", "password-cannot-bypass-whitelist")
			assert.ErrorIs(t, err, model.ErrUserSessionInactive)
			_, revoked := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, code))
			assert.False(t, revoked.Success)
			_, replacement, err := model.IssueFixedPhoneLoginGrant(phone, operator)
			require.NoError(t, err)
			_, oldCode := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, code))
			assert.False(t, oldCode.Success)
			_, reopened := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, replacement))
			require.True(t, reopened.Success)
			assert.Equal(t, first.Data.User.ID, reopened.Data.User.ID)
			_, latestCode, err := model.IssueFixedPhoneLoginGrant(phone, operator)
			require.NoError(t, err)
			_, err = model.GetUserSessionCached(reopened.Data.Session.SID)
			assert.ErrorIs(t, err, model.ErrUserSessionInactive, "resetting a product fixed code also ends old sessions")
			var user model.User
			require.NoError(t, db.First(&user, first.Data.User.ID).Error)
			assert.Zero(t, user.Quota, "whitelist and resets do not mint credit")
			if python, source := os.Getenv("WORKBENCH_TEST_PYTHON"), os.Getenv("WORKBENCH_TEST_SOURCE"); python != "" && source != "" {
				require.NoError(t, db.Model(&model.AuthFlow{}).Where("purpose = ?", "phone_challenge").Update("created_at", time.Now().Add(-time.Minute)).Error)
				t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-phone-whitelist-license-pepper")
				t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
				license, activation, err := model.IssueWorkbenchLicense("Whitelist SDK account", 0, 0, time.Now().Unix(), operator)
				require.NoError(t, err)
				app := gin.New()
				app.GET("/api/wechat-service/capabilities", WorkbenchCapabilities)
				app.POST("/api/user/phone/challenge", SendPhoneLoginCode)
				app.POST("/api/user/phone/login", PhoneLogin)
				app.POST("/api/wechat-service/account/redeem", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), RedeemWorkbenchAccount)
				app.POST("/api/wechat-service/account/session", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), OpenWorkbenchAccountSession)
				app.GET("/api/wechat-service/check", middleware.WorkbenchLicenseAuth("/license/check", false), CheckWorkbenchLicense)
				app.GET("/wechat-service/v1/models", middleware.WorkbenchLicenseAuth("/v1/models", true), func(c *gin.Context) {
					c.JSON(200, gin.H{"data": []gin.H{{"id": "fixture-chat"}, {"id": "fixture-embed"}, {"id": "fixture-rerank"}}})
				})
				for _, action := range []string{"chat/completions", "embeddings", "rerank"} {
					app.POST("/wechat-service/v1/"+action, middleware.WorkbenchLicenseAuth("/v1/"+action, true), func(c *gin.Context) { c.JSON(200, gin.H{"synthetic_accepted": true}) })
				}
				server := httptest.NewServer(app)
				defer server.Close()
				t.Setenv("WORKBENCH_PUBLIC_ORIGIN", server.URL)
				input, err := common.Marshal(gin.H{"origin": server.URL, "license_id": license.ID, "code": activation,
					"phone_login": gin.H{"phone": phone, "code": latestCode},
					"device_key":  base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)),
					"public_key":  base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{19}, 32)).Public().(ed25519.PublicKey))})
				require.NoError(t, err)
				command := exec.Command(python, "-X", "utf8", "-B", filepath.Join(source, "tests", "test_license.py"), "--backend-contract")
				command.Env = append(os.Environ(), "PYTHONPATH="+source)
				command.Stdin = bytes.NewReader(input)
				output, err := command.CombinedOutput()
				require.NoError(t, err, "full whitelist phone login SDK: %s", output)
				t.Log(strings.TrimSpace(string(output)))
			}
		})
	}
}

func seedWorkbenchPhoneAccounts(t *testing.T, db *gorm.DB, phones ...string) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&model.PhoneLoginGrant{}))
	for _, phone := range phones {
		require.NoError(t, db.Create(&model.PhoneLoginGrant{PhoneE164: phone, GrantID: "synthetic-whitelist", CodeHash: "synthetic-test-only-digest", CodeKind: model.PhoneLoginFixedCodeKind}).Error)
	}
}

func TestWorkbenchSingleDeviceAccountMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-single-session-pepper-not-production")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://account.example.test")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback DSN is not configured")
			}
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := newAuditTestDatabase(t, kind, dsn)
					db = db.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
					conn, err := db.DB()
					require.NoError(t, err)
					conn.SetMaxOpenConns(1)
					if kind != "sqlite" {
						conn.SetMaxOpenConns(4)
					}
					t.Cleanup(func() { assert.NoError(t, conn.Close()) })
					typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
					useLogExportDatabases(t, db, db, typ, typ)
					require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.UserSession{}, &model.AuthFlow{}, &model.WorkbenchLicense{}, &model.WorkbenchNonce{}, &model.AuditLog{}))
					legacyID := model.WorkbenchDigest("synthetic-legacy-session")
					if upgrade {
						require.NoError(t, db.AutoMigrate(&workbenchSessionBeforeSingleLogin{}))
						require.NoError(t, db.Create(&workbenchSessionBeforeSingleLogin{ID: legacyID, UserID: 77, ParentSID: "retained-parent", Version: 1, ExpiresAt: 1}).Error)
					}
					for range 2 {
						require.NoError(t, db.AutoMigrate(&model.WorkbenchSession{}))
					}
					if upgrade {
						var old model.WorkbenchSession
						require.NoError(t, db.First(&old, "id = ?", legacyID).Error)
						assert.Equal(t, "retained-parent", old.ParentSID)
						assert.Empty(t, old.PublicKey)
					}
					now := time.Now().Unix()
					phoneA, phoneB := "+8613800000041", "+8613800000042"
					seedWorkbenchPhoneAccounts(t, db, phoneA, phoneB)
					root := model.User{Username: "single-root", AffCode: "single-root", Role: 100, Status: 1, AuthVersion: 1}
					customer := model.User{Username: "single-owner", AffCode: "single-owner", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneA, Quota: 123456}
					other := model.User{Username: "single-other", AffCode: "single-other", Role: 1, Status: 1, AuthVersion: 1, PhoneE164: &phoneB, Quota: 654321}
					for _, user := range []*model.User{&root, &customer, &other} {
						require.NoError(t, db.Create(user).Error)
					}
					require.NoError(t, db.Create(&model.UserSession{SID: "single-root", UserID: root.Id, Version: 1, UserAuthVersion: 1, Status: "active", RefreshHash: "fixture", ExpiresAt: now + 3600}).Error)
					rootID := model.AuthSessionIdentity{UserID: root.Id, SessionID: "single-root", UserAuthVersion: 1, SessionVersion: 1}
					identity := func(bundle *service.AuthBundle) model.AuthSessionIdentity {
						return model.AuthSessionIdentity{UserID: customer.Id, SessionID: bundle.Session.SID, SessionVersion: 1, UserAuthVersion: 1}
					}
					bundleA, err := service.CreateLoginSession(customer.Id, "phone", "127.0.0.1", "device-a")
					require.NoError(t, err)
					a := identity(bundleA)
					keyA := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
					keyB := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32))
					claim := func(who model.AuthSessionIdentity, key ed25519.PrivateKey) model.WorkbenchAccountSessionProof {
						value := model.WorkbenchAccountSessionProof{PublicKey: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)), Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24)}
						value.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(value.Payload(who))))
						return value
					}
					_, _, _, err = model.OpenWorkbenchAccountSession(a, claim(a, keyA), now)
					assert.Error(t, err, "login alone cannot open paid product access")
					license, code, err := model.IssueWorkbenchLicense("Account opening", 0, 0, now, rootID)
					require.NoError(t, err)
					opened, err := model.RedeemWorkbenchAccount(a, code, now)
					require.NoError(t, err)
					assert.Equal(t, customer.Id, opened.UserID)
					_, err = model.RedeemWorkbenchAccount(a, code, now)
					require.NoError(t, err, "same account can check an already redeemed code")
					otherBundle, err := service.CreateLoginSession(other.Id, "phone", "127.0.0.1", "other")
					require.NoError(t, err)
					_, err = model.RedeemWorkbenchAccount(model.AuthSessionIdentity{UserID: other.Id, SessionID: otherBundle.Session.SID, SessionVersion: 1, UserAuthVersion: 1}, code, now)
					assert.Error(t, err, "code ownership cannot move to a different phone account")
					proofA := claim(a, keyA)
					_, sessionA, tokenA, err := model.OpenWorkbenchAccountSession(a, proofA, now)
					require.NoError(t, err)
					_, _, _, err = model.OpenWorkbenchAccountSession(a, proofA, now)
					assert.Error(t, err, "session-opening proof cannot replay")
					_, _, _, err = model.OpenWorkbenchAccountSession(a, claim(a, keyB), now)
					assert.Error(t, err, "a copied login token cannot bind a second device key")
					requestProof := func(token string, key ed25519.PrivateKey) model.WorkbenchRequestProof {
						pub := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
						p := model.WorkbenchRequestProof{Token: token, Method: "GET", Resource: "/license/check", HardwareHash: model.WorkbenchDigest(pub), Timestamp: time.Now().Unix(), Nonce: common.GetRandomString(24), BodyHash: model.WorkbenchDigest("")}
						p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(p.Payload())))
						return p
					}
					p := requestProof(tokenA, keyA)
					_, _, _, err = model.AuthenticateWorkbenchAccount(p, now)
					require.NoError(t, err)
					_, _, _, err = model.AuthenticateWorkbenchAccount(p, now)
					assert.Error(t, err, "request nonce cannot replay")
					_, _, _, err = model.AuthenticateWorkbenchAccount(requestProof(tokenA, keyB), now)
					assert.Error(t, err, "copied product token cannot be used without its device key")
					// A new full authentication replaces the old session even on the
					// same IP. Failed proof/refresh requests cannot displace it.
					bundleB, err := service.CreateLoginSession(customer.Id, "password", "127.0.0.1", "device-b")
					require.NoError(t, err)
					b := identity(bundleB)
					_, err = model.GetUserSessionCached(a.SessionID)
					assert.ErrorIs(t, err, model.ErrUserSessionInactive)
					_, _, err = service.RefreshLoginSession(bundleA.RefreshToken, a.SessionID, "127.0.0.1", "device-a")
					assert.Error(t, err, "old refresh token cannot restore the replaced login")
					_, _, _, err = model.AuthenticateWorkbenchAccount(requestProof(tokenA, keyA), time.Now().Unix())
					assert.ErrorIs(t, err, model.ErrWorkbenchReplaced)
					_, sessionB, tokenB, err := model.OpenWorkbenchAccountSession(b, claim(b, keyB), time.Now().Unix())
					require.NoError(t, err)
					assert.Equal(t, license.ID, sessionB.LicenseID)
					assert.NotEqual(t, sessionA.DeviceHash, sessionB.DeviceHash)
					app := gin.New()
					app.GET("/api/wechat-service/account", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), GetWorkbenchAccount)
					app.GET("/api/wechat-service/check", middleware.WorkbenchLicenseAuth("/license/check", false), CheckWorkbenchLicense)
					p = requestProof(tokenB, keyB)
					req := httptest.NewRequest("GET", "https://account.example.test/api/wechat-service/check", nil)
					req.Header.Set("Authorization", "Bearer "+p.Token)
					req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(p.Timestamp, 10))
					req.Header.Set("X-Workbench-Nonce", p.Nonce)
					req.Header.Set("X-Workbench-Hardware", p.HardwareHash)
					req.Header.Set("X-Workbench-Signature", p.Signature)
					response := httptest.NewRecorder()
					app.ServeHTTP(response, req)
					require.Equal(t, 200, response.Code, response.Body.String())
					var reply struct {
						Data struct {
							Lease map[string]string `json:"lease"`
						} `json:"data"`
					}
					require.NoError(t, common.Unmarshal(response.Body.Bytes(), &reply))
					payload, err := base64.StdEncoding.DecodeString(reply.Data.Lease["payload"])
					require.NoError(t, err)
					assert.Contains(t, string(payload), "wcs-account-v1")
					assert.NotContains(t, string(payload), "hardware_hash")
					assert.Contains(t, string(payload), bundleB.Session.SID)
					oldRequest := httptest.NewRequest("GET", "/api/wechat-service/account", nil)
					oldRequest.Header.Set("Authorization", "Bearer "+bundleA.AccessToken)
					oldResponse := httptest.NewRecorder()
					app.ServeHTTP(oldResponse, oldRequest)
					assert.Equal(t, http.StatusUnauthorized, oldResponse.Code, "a replaced JWT must not read account or wallet data")
					if python, source := os.Getenv("WORKBENCH_TEST_PYTHON"), os.Getenv("WORKBENCH_TEST_SOURCE"); python != "" && source != "" {
						app.POST("/api/wechat-service/account/redeem", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), RedeemWorkbenchAccount)
						app.POST("/api/wechat-service/account/session", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), OpenWorkbenchAccountSession)
						app.GET("/wechat-service/v1/models", middleware.WorkbenchLicenseAuth("/v1/models", true), func(c *gin.Context) {
							c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"id": "fixture-chat"}, {"id": "fixture-embed"}, {"id": "fixture-rerank"}}})
						})
						for _, action := range []string{"chat/completions", "embeddings", "rerank"} {
							app.POST("/wechat-service/v1/"+action, middleware.WorkbenchLicenseAuth("/v1/"+action, true), func(c *gin.Context) {
								assert.Equal(t, license.ID, c.MustGet("workbench_license").(*model.WorkbenchLicense).ID)
								c.JSON(http.StatusOK, gin.H{"synthetic_accepted": true})
							})
						}
						server := httptest.NewServer(app)
						defer server.Close()
						t.Setenv("WORKBENCH_PUBLIC_ORIGIN", server.URL)
						input, err := common.Marshal(gin.H{"origin": server.URL, "license_id": license.ID, "code": code,
							"account":    gin.H{"uid": customer.Id, "sid": b.SessionID, "token": bundleB.AccessToken, "expires_at": bundleB.AccessExpiresAt},
							"device_key": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32)),
							"public_key": base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{19}, 32)).Public().(ed25519.PublicKey))})
						require.NoError(t, err)
						command := exec.Command(python, "-X", "utf8", "-B", filepath.Join(source, "tests", "test_license.py"), "--backend-contract")
						command.Env = append(os.Environ(), "PYTHONPATH="+source)
						command.Stdin = bytes.NewReader(input)
						output, err := command.CombinedOutput()
						require.NoError(t, err, "account protocol SDK contract: %s", output)
						t.Log(strings.TrimSpace(string(output)))
						var audits []model.AuditLog
						require.NoError(t, db.Where("action = ?", "workbench_account.redeem").Find(&audits).Error)
						require.Len(t, audits, 1)
						auditJSON, err := common.Marshal(audits)
						require.NoError(t, err)
						for _, secret := range []string{code, bundleB.AccessToken, tokenA, tokenB} {
							assert.NotContains(t, string(auditJSON), secret, "audit must not persist usable credentials")
						}
					}
					var saved model.User
					require.NoError(t, db.First(&saved, customer.Id).Error)
					assert.Equal(t, 123456, saved.Quota)
					// Concurrent successful logins serialize on the user row. Only
					// the last committed login remains valid on all database engines.
					var wg sync.WaitGroup
					failures := make(chan error, 2)
					for range 2 {
						wg.Add(1)
						go func() {
							defer wg.Done()
							_, err := service.CreateLoginSession(customer.Id, "phone", "127.0.0.1", "parallel")
							failures <- err
						}()
					}
					wg.Wait()
					close(failures)
					for err := range failures {
						require.NoError(t, err)
					}
					count, err := model.CountActiveUserSessions(customer.Id, time.Now().Unix())
					require.NoError(t, err)
					assert.EqualValues(t, 1, count)
					_, _, _, err = model.AuthenticateWorkbenchAccount(requestProof(tokenB, keyB), time.Now().Unix())
					assert.ErrorIs(t, err, model.ErrWorkbenchReplaced)
					if upgrade {
						var old model.WorkbenchSession
						require.NoError(t, db.First(&old, "id = ?", legacyID).Error)
						assert.Equal(t, "retained-parent", old.ParentSID)
					}
				})
			}
		})
	}
}

func TestWorkbenchMFAReplacesLoginOnlyAfterCompleteVerification(t *testing.T) {
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "whitelist_fixed")
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	db, _ := setupPhoneAuthRecovery(t)
	require.NoError(t, db.AutoMigrate(&model.WorkbenchSession{}))
	phone := "+8613800000043"
	operator, _ := manualPhoneOperator(t, db)
	_, smsCode, err := model.IssueFixedPhoneLoginGrant(phone, operator)
	require.NoError(t, err)
	loginRequest := fixedPhoneRequest(t, db, phone, smsCode)
	user, _, err := findOrCreatePhoneUser(phone)
	require.NoError(t, err)
	previous, err := service.CreateLoginSession(user.Id, "phone", "127.0.0.1", "existing-device")
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.TwoFA{UserId: user.Id, Secret: "JBSWY3DPEHPK3PXP", IsEnabled: true}).Error)
	backupHash, err := common.HashBackupCode("ABCD-1234")
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.TwoFABackupCode{UserId: user.Id, CodeHash: backupHash}).Error)
	_, pending := phoneAuthRequest(t, PhoneLogin, loginRequest)
	require.Equal(t, "PHONE_LOGIN_VERIFICATION_REQUIRED", pending.Code)
	_, err = model.GetUserSessionCached(previous.Session.SID)
	require.NoError(t, err, "SMS alone must not displace a login when MFA is configured")
	_, invalid := phoneAuthRequest(t, VerifyLogin, map[string]string{"flow_token": pending.Data.FlowToken, "method": "2fa", "code": "invalid-factor"})
	assert.False(t, invalid.Success)
	_, err = model.GetUserSessionCached(previous.Session.SID)
	require.NoError(t, err, "failed factor must not kick out the current device")
	response, completed := phoneAuthRequest(t, VerifyLogin, map[string]string{"flow_token": pending.Data.FlowToken, "method": "2fa", "code": "ABCD-1234"})
	require.True(t, completed.Success, response.Body.String())
	assert.Empty(t, completed.Data.RelayKey)
	_, err = model.GetUserSessionCached(previous.Session.SID)
	assert.ErrorIs(t, err, model.ErrUserSessionInactive)
	_, _, err = service.RefreshLoginSession(previous.RefreshToken, previous.Session.SID, "127.0.0.1", "existing-device")
	assert.Error(t, err)
	active, err := model.CountActiveUserSessions(user.Id, time.Now().Unix())
	require.NoError(t, err)
	assert.EqualValues(t, 1, active)
	secondHash, err := common.HashBackupCode("EFGH-5678")
	require.NoError(t, err)
	require.NoError(t, db.Create(&model.TwoFABackupCode{UserId: user.Id, CodeHash: secondHash}).Error)
	_, pendingBeforeReset := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, smsCode))
	require.True(t, pendingBeforeReset.Data.RequireVerification)
	_, _, err = model.IssueFixedPhoneLoginGrant(phone, operator)
	require.NoError(t, err)
	_, staleFactor := phoneAuthRequest(t, VerifyLogin, map[string]string{"flow_token": pendingBeforeReset.Data.FlowToken, "method": "2fa", "code": "EFGH-5678"})
	assert.False(t, staleFactor.Success, "a pre-reset first factor cannot complete a new login")
	var untouched model.TwoFABackupCode
	require.NoError(t, db.Where("user_id = ? AND code_hash = ?", user.Id, secondHash).First(&untouched).Error)
	assert.False(t, untouched.IsUsed)
}

func TestWorkbenchLicenseDatabaseMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-license-pepper-not-a-production-secret")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://activation.example.test")
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback license test database DSN is not configured")
			}
			for _, upgrade := range []bool{false, true} {
				t.Run(fmt.Sprintf("upgrade_%t", upgrade), func(t *testing.T) {
					db, _ := newAuditTestDatabase(t, kind, dsn)
					db = db.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
					connection, err := db.DB()
					require.NoError(t, err)
					t.Cleanup(func() { assert.NoError(t, connection.Close()) })
					typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
					useLogExportDatabases(t, db, db, typ, typ)
					require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.UserSession{}, &model.AuthFlow{}))
					now := time.Now().Unix()
					operator := model.User{Username: "license-root", AffCode: "license-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1}
					customer := model.User{Username: "license-customer", AffCode: "license-customer", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1, Quota: 123456}
					require.NoError(t, db.Create(&operator).Error)
					require.NoError(t, db.Create(&customer).Error)
					relay := model.Token{UserId: customer.Id, Name: "license-fixture", Key: strings.Repeat("R", 48), Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
					require.NoError(t, db.Create(&relay).Error)
					rootSession := model.UserSession{SID: "license-root-session", UserID: operator.Id, Version: 1, UserAuthVersion: 1,
						Status: model.UserSessionStatusActive, ExpiresAt: now + 3600, RefreshHash: "synthetic-refresh"}
					require.NoError(t, db.Create(&rootSession).Error)
					identity := model.AuthSessionIdentity{UserID: operator.Id, SessionID: rootSession.SID, UserAuthVersion: 1, SessionVersion: 1}
					models := []any{&model.WorkbenchLicense{}, &model.WorkbenchChallenge{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}}
					if !upgrade {
						// A fresh schema receives the same business rows before use.
						require.NoError(t, db.AutoMigrate(models...))
					}
					for range 2 {
						require.NoError(t, db.AutoMigrate(models...))
					}
					var storedCustomer model.User
					require.NoError(t, db.First(&storedCustomer, customer.Id).Error)
					assert.Equal(t, 123456, storedCustomer.Quota)
					assert.True(t, db.Migrator().HasIndex(&model.WorkbenchLicense{}, "idx_workbench_licenses_code_hash"))
					versionQuery := "SELECT version()"
					if kind == "sqlite" {
						versionQuery = "SELECT sqlite_version()"
					}
					var version string
					require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
					t.Logf("database version: %s", version)

					privateKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
					publicKey := base64.StdEncoding.EncodeToString(privateKey.Public().(ed25519.PublicKey))
					hardware := model.WorkbenchHardware{Version: "wcs-hardware-v1", System: strings.Repeat("a", 64),
						Board: strings.Repeat("b", 64), Disk: strings.Repeat("c", 64), Processor: strings.Repeat("d", 64),
						Memory: strings.Repeat("e", 64), Graphics: strings.Repeat("f", 64), Machine: strings.Repeat("0", 64)}
					hardwareHash, err := hardware.Fingerprint()
					require.NoError(t, err)
					_, _, err = model.NewWorkbenchChallenge(publicKey+"\n", hardware, now)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "device public keys must have one canonical representation")
					newChallenge := func(t *testing.T, key ed25519.PrivateKey, claims model.WorkbenchHardware) (string, string) {
						t.Helper()
						pub := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
						hash, err := claims.Fingerprint()
						require.NoError(t, err)
						nonce, _, err := model.NewWorkbenchChallenge(pub, claims, now)
						require.NoError(t, err)
						payload := "wcs-activate-v1\n" + nonce + "\n" + pub + "\n" + hash
						return nonce, base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(payload)))
					}
					license, code, err := model.IssueWorkbenchLicense("test license", relay.Id, now+7200, now, identity)
					require.NoError(t, err)
					require.NotEmpty(t, code)
					stored, err := common.Marshal(license)
					require.NoError(t, err)
					assert.NotContains(t, string(stored), code)
					assert.NotContains(t, string(stored), relay.Key)
					assert.NotContains(t, string(stored), license.CodeHash)
					challenge, signature := newChallenge(t, privateKey, hardware)
					active, session, _, err := model.ExchangeWorkbenchLicense(code, challenge, signature, now)
					require.NoError(t, err)
					assert.Equal(t, hardwareHash, active.HardwareHash)
					assert.Equal(t, publicKey, active.PublicKey)
					_, _, _, err = model.ExchangeWorkbenchLicense(code, challenge, signature, now)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "activation challenge is one use")

					sequence := 0
					proof := func(method, resource string, body []byte) model.WorkbenchRequestProof {
						sequence++
						request := model.WorkbenchRequestProof{Token: session, Method: method, Resource: resource,
							HardwareHash: hardwareHash, Timestamp: now, Nonce: fmt.Sprintf("synthetic_nonce_%012d", sequence),
							BodyHash: model.WorkbenchDigest(string(body))}
						request.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, []byte(request.Payload())))
						return request
					}
					valid := proof("GET", "/license/check", nil)
					_, target, err := model.AuthenticateWorkbench(valid, now)
					require.NoError(t, err)
					assert.Equal(t, relay.Id, target.Id)
					_, _, err = model.AuthenticateWorkbench(valid, now)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "signed request cannot be replayed")
					for _, field := range []string{"body", "resource", "method", "hardware", "clock"} {
						p := proof("POST", "/v1/chat/completions", []byte("{}"))
						switch field {
						case "body":
							p.BodyHash = strings.Repeat("0", 64)
						case "resource":
							p.Resource = "/api/option"
						case "method":
							p.Method = "DELETE"
						case "hardware":
							p.HardwareHash = strings.Repeat("0", 64)
						case "clock":
							p.Timestamp = now - 31
						}
						if field == "clock" || field == "hardware" {
							p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, []byte(p.Payload())))
						}
						_, _, err := model.AuthenticateWorkbench(p, now)
						assert.ErrorIs(t, err, model.ErrWorkbenchDenied, field)
					}
					otherHardware := hardware
					otherHardware.Disk = strings.Repeat("1", 64)
					otherKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, 32))
					for _, test := range []struct {
						key ed25519.PrivateKey
						hw  model.WorkbenchHardware
					}{{privateKey, otherHardware}, {otherKey, hardware}} {
						challenge, signature := newChallenge(t, test.key, test.hw)
						_, _, _, err := model.ExchangeWorkbenchLicense(code, challenge, signature, now)
						assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "code cannot bind another computer or key")
					}

					router := gin.New()
					router.GET("/api/wechat-service/check", middleware.WorkbenchLicenseAuth("/license/check", false), CheckWorkbenchLicense)
					router.POST("/wechat-service/v1/chat/completions", middleware.WorkbenchLicenseAuth("/v1/chat/completions", true), func(c *gin.Context) {
						assert.Equal(t, "Bearer "+relay.Key, c.GetHeader("Authorization"))
						assert.Empty(t, c.GetHeader("x-api-key"))
						assert.Equal(t, "/v1/chat/completions", c.Request.URL.Path)
						assert.True(t, service.SingleTextAttempt(c))
						c.JSON(http.StatusOK, gin.H{"synthetic_accepted": true})
					})
					httpRequest := func(path string, p model.WorkbenchRequestProof, body []byte) *httptest.ResponseRecorder {
						request := httptest.NewRequest(p.Method, path, bytes.NewReader(body))
						request.Header.Set("Authorization", "Bearer "+p.Token)
						request.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(p.Timestamp, 10))
						request.Header.Set("X-Workbench-Nonce", p.Nonce)
						request.Header.Set("X-Workbench-Hardware", p.HardwareHash)
						request.Header.Set("X-Workbench-Signature", p.Signature)
						request.Header.Set("x-api-key", "injected-credential")
						recorder := httptest.NewRecorder()
						router.ServeHTTP(recorder, request)
						return recorder
					}
					p := proof("GET", "/license/check", nil)
					response := httpRequest("/api/wechat-service/check", p, nil)
					require.Equal(t, http.StatusOK, response.Code)
					var envelope struct {
						Data struct {
							Lease map[string]string `json:"lease"`
						} `json:"data"`
					}
					require.NoError(t, common.Unmarshal(response.Body.Bytes(), &envelope))
					payload, err := base64.StdEncoding.DecodeString(envelope.Data.Lease["payload"])
					require.NoError(t, err)
					sig, err := base64.StdEncoding.DecodeString(envelope.Data.Lease["signature"])
					require.NoError(t, err)
					signingKey, err := service.WorkbenchSigningKey()
					require.NoError(t, err)
					assert.True(t, ed25519.Verify(signingKey.Public().(ed25519.PublicKey), payload, sig))
					assert.Contains(t, string(payload), p.Nonce)
					assert.NotContains(t, response.Body.String(), session)
					assert.NotContains(t, response.Body.String(), relay.Key)
					p = proof("POST", "/v1/chat/completions", []byte("{}"))
					require.Equal(t, http.StatusOK, httpRequest("/wechat-service/v1/chat/completions", p, []byte("{}")).Code)
					p = proof("POST", "/v1/chat/completions", []byte("{}"))
					assert.Equal(t, http.StatusUnauthorized, httpRequest("/wechat-service/v1/chat/completions", p, []byte("{\"changed\":true}")).Code)
					p = proof("POST", "/v1/chat/completions", []byte("{}"))
					assert.Equal(t, http.StatusBadRequest, httpRequest("/wechat-service/v1/chat/completions?key=injected", p, []byte("{}")).Code)

					// A real Python SDK calls the real Go HTTP handlers. The final
					// relay handler is synthetic, so no paid provider is contacted.
					if python, source := os.Getenv("WORKBENCH_TEST_PYTHON"), os.Getenv("WORKBENCH_TEST_SOURCE"); python != "" && source != "" {
						sdkLicense, sdkCode, err := model.IssueWorkbenchLicense("SDK fixture", relay.Id, now+7200, now, identity)
						require.NoError(t, err)
						router.POST("/api/wechat-service/challenge", WorkbenchActivationChallenge)
						router.POST("/api/wechat-service/activate", WorkbenchActivate)
						router.GET("/wechat-service/v1/models", middleware.WorkbenchLicenseAuth("/v1/models", true), func(c *gin.Context) {
							assert.Equal(t, "Bearer "+relay.Key, c.GetHeader("Authorization"))
							c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"id": "fixture-chat"}, {"id": "fixture-embed"}, {"id": "fixture-rerank"}}})
						})
						for _, action := range []string{"embeddings", "rerank"} {
							router.POST("/wechat-service/v1/"+action, middleware.WorkbenchLicenseAuth("/v1/"+action, true), func(c *gin.Context) {
								assert.Equal(t, "Bearer "+relay.Key, c.GetHeader("Authorization"))
								c.JSON(http.StatusOK, gin.H{"synthetic_accepted": true})
							})
						}
						server := httptest.NewServer(router)
						defer server.Close()
						t.Setenv("WORKBENCH_PUBLIC_ORIGIN", server.URL)
						input, err := common.Marshal(map[string]any{"origin": server.URL, "license_id": sdkLicense.ID, "code": sdkCode,
							"device_key": base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
							"public_key": base64.StdEncoding.EncodeToString(signingKey.Public().(ed25519.PublicKey))})
						require.NoError(t, err)
						command := exec.Command(python, "-X", "utf8", "-B", filepath.Join(source, "tests", "test_license.py"), "--backend-contract")
						command.Env = append(os.Environ(), "PYTHONPATH="+source)
						command.Stdin = bytes.NewReader(input)
						output, err := command.CombinedOutput()
						require.NoError(t, err, "synthetic cross-language contract: %s", output)
						t.Log(strings.TrimSpace(string(output)))
					}

					// Expiry and simultaneous first activation remain server-side
					// invariants even when two clients race with valid signatures.
					_, shortCode, err := model.IssueWorkbenchLicense("expires", relay.Id, now+1, now, identity)
					require.NoError(t, err)
					challenge, signature = newChallenge(t, privateKey, hardware)
					_, _, _, err = model.ExchangeWorkbenchLicense(shortCode, challenge, signature, now+2)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied)
					_, raceCode, err := model.IssueWorkbenchLicense("concurrent first activation", relay.Id, 0, now, identity)
					require.NoError(t, err)
					firstNonce, firstSig := newChallenge(t, privateKey, hardware)
					secondNonce, secondSig := newChallenge(t, otherKey, otherHardware)
					start := make(chan struct{})
					results := make(chan error, 2)
					var workers sync.WaitGroup
					for _, candidate := range [][2]string{{firstNonce, firstSig}, {secondNonce, secondSig}} {
						workers.Go(func() {
							<-start
							_, _, _, err := model.ExchangeWorkbenchLicense(raceCode, candidate[0], candidate[1], now)
							results <- err
						})
					}
					close(start)
					workers.Wait()
					close(results)
					accepted := 0
					for result := range results {
						if result == nil {
							accepted++
						}
					}
					assert.Equal(t, 1, accepted, "one code can bind exactly one competing device")
					challenge, signature = newChallenge(t, privateKey, hardware)
					_, _, _, err = model.ExchangeWorkbenchLicense(code, challenge, signature, now+181)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "expired challenge cannot bind or refresh")

					require.NoError(t, model.ManageWorkbenchLicense(license.ID, "unbind", now+1, identity))
					_, _, err = model.AuthenticateWorkbench(proof("GET", "/license/check", nil), now+1)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "unbind revokes previous sessions")
					challenge, signature = newChallenge(t, otherKey, otherHardware)
					_, _, _, err = model.ExchangeWorkbenchLicense(code, challenge, signature, now+1)
					require.NoError(t, err, "new computer requires an explicit administrative reset")
					require.NoError(t, model.ManageWorkbenchLicense(license.ID, "revoke", now+2, identity))
					challenge, signature = newChallenge(t, otherKey, otherHardware)
					_, _, _, err = model.ExchangeWorkbenchLicense(code, challenge, signature, now+2)
					assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "revoked license cannot reactivate")
					require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", rootSession.SID).Update("status", model.UserSessionStatusRevoked).Error)
					_, _, err = model.IssueWorkbenchLicense("denied", relay.Id, 0, now, identity)
					assert.Error(t, err, "stale administrative session cannot issue a code")
					require.NoError(t, db.First(&storedCustomer, customer.Id).Error)
					assert.Equal(t, 123456, storedCustomer.Quota, "activation is not a top-up")
				})
			}
		})
	}
}

func TestWorkbenchLicenseAdministrativeProofBoundaries(t *testing.T) {
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-license-pepper-not-a-production-secret")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://activation.example.test")
	db, _ := setupPhoneAuthRecovery(t)
	identity, credential := manualPhoneOperator(t, db)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}))
	customer := model.User{Username: "license-proof-customer", AffCode: "license-proof-customer", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, db.Create(&customer).Error)
	token := model.Token{UserId: customer.Id, Key: strings.Repeat("Q", 48), Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}
	require.NoError(t, db.Create(&token).Error)
	previousSecure := common.SessionCookieSecure
	common.SessionCookieSecure = true
	t.Cleanup(func() { common.SessionCookieSecure = previousSecure })
	router := gin.New()
	group := router.Group("/api/wechat-service", middleware.RootAuth())
	group.GET("/licenses", ListWorkbenchLicenses)
	group.POST("/licenses", middleware.SessionCookieOriginGuard(), IssueWorkbenchLicense)
	group.POST("/licenses/manage", middleware.SessionCookieOriginGuard(), ManageWorkbenchLicense)
	request := func(path, method, bearer, origin, proof string, body any) *httptest.ResponseRecorder {
		encoded, err := common.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, "https://console.test/api/wechat-service"+path, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if proof != "" {
			req.Header.Set("X-Security-Proof", proof)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	operation := service.WorkbenchLicenseIssueContext{Name: "Synthetic customer", TokenID: token.Id, ExpiresAt: 0}
	context, err := common.Marshal(operation)
	require.NoError(t, err)
	proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeWorkbenchLicenseIssue, Context: context}, service.VerificationMethodPassword)
	assert.Equal(t, http.StatusUnauthorized, request("/licenses", http.MethodGet, "", "", "", nil).Code)
	assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodPost, credential, "https://evil.test", proof, operation).Code)
	assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodPost, credential, "https://console.test", "", operation).Code)
	altered := operation
	altered.TokenID++
	assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodPost, credential, "https://console.test", proof, altered).Code)
	response := request("/licenses", http.MethodPost, credential, "https://console.test", proof, operation)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var issued struct {
		Data struct {
			License model.WorkbenchLicense `json:"license"`
			Code    string                 `json:"activation_code"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &issued))
	require.NotEmpty(t, issued.Data.Code)
	assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodPost, credential, "https://console.test", proof, operation).Code, "issuing a code consumes the proof")
	listed := request("/licenses", http.MethodGet, credential, "", "", nil)
	require.Equal(t, http.StatusOK, listed.Code)
	assert.NotContains(t, listed.Body.String(), issued.Data.Code)
	assert.NotContains(t, listed.Body.String(), token.Key)
	assert.Contains(t, listed.Header().Get("Cache-Control"), "no-store")
	manage := service.WorkbenchLicenseManageContext{ID: issued.Data.License.ID, Action: "unbind"}
	context, err = common.Marshal(manage)
	require.NoError(t, err)
	manageProof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeWorkbenchLicenseManage, Context: context}, service.VerificationMethodPassword)
	assert.Equal(t, http.StatusForbidden, request("/licenses/manage", http.MethodPost, credential, "https://console.test", manageProof, service.WorkbenchLicenseManageContext{ID: manage.ID, Action: "revoke"}).Code)
	require.Equal(t, http.StatusOK, request("/licenses/manage", http.MethodPost, credential, "https://console.test", manageProof, manage).Code)
	assert.Equal(t, http.StatusForbidden, request("/licenses/manage", http.MethodPost, credential, "https://console.test", manageProof, manage).Code)
	for _, role := range []int{common.RoleCommonUser, common.RoleAdminUser} {
		user := model.User{Username: fmt.Sprintf("license-role-%d", role), AffCode: fmt.Sprintf("license-role-%d", role), Role: role, Status: common.UserStatusEnabled, AuthVersion: 1}
		require.NoError(t, db.Create(&user).Error)
		require.NoError(t, model.PublishUserAuthCache(user.Id))
		bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "license-test")
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodGet, bundle.AccessToken, "", "", nil).Code)
		assert.Equal(t, http.StatusForbidden, request("/licenses", http.MethodPost, bundle.AccessToken, "https://console.test", proof, operation).Code)
	}
}

func TestWorkbenchLicenseUsesRealRelayAuthenticationRoutingAndSingleSubmission(t *testing.T) {
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-license-pepper-not-a-production-secret")
	db := setupManageUserTestDB(t)
	t.Setenv("LOG_SQL_DSN", "")
	previousMaster := common.IsMasterNode
	common.IsMasterNode = false
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() { common.IsMasterNode = previousMaster })
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.Channel{}, &model.Ability{}, &model.Option{}, &model.UserSubscription{},
		&model.WorkbenchLicense{}, &model.WorkbenchChallenge{}, &model.WorkbenchSession{}, &model.WorkbenchNonce{}))
	previousMemory, previousBatch, previousRetry := common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes
	common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes = false, false, 2
	t.Cleanup(func() {
		common.MemoryCacheEnabled, common.BatchUpdateEnabled, common.RetryTimes = previousMemory, previousBatch, previousRetry
	})
	const chat, embedding, rerank = "synthetic-wcs-chat", "synthetic-wcs-embedding", "synthetic-wcs-rerank"
	withTieredBillingConfig(t, map[string]string{chat: "tiered_expr", embedding: "tiered_expr", rerank: "tiered_expr"},
		map[string]string{chat: `tier("synthetic", p * 100 + c * 100)`, embedding: `tier("synthetic", p * 100)`, rerank: `tier("synthetic", p * 100)`})
	var attempts atomic.Int32
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		assert.Equal(t, "Bearer synthetic-upstream-secret", r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Workbench-Signature"))
		w.Header().Set("Content-Type", "application/json")
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"synthetic upstream unavailable","type":"server_error"}}`))
			return
		}
		var payload any
		switch r.URL.Path {
		case "/v1/chat/completions":
			payload = gin.H{"id": "synthetic-completion", "object": "chat.completion", "model": chat, "choices": []gin.H{{"index": 0, "message": gin.H{"role": "assistant", "content": "synthetic answer"}, "finish_reason": "stop"}}, "usage": gin.H{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}
		case "/v1/embeddings":
			payload = gin.H{"object": "list", "model": embedding, "data": []gin.H{{"object": "embedding", "index": 0, "embedding": []float64{1, 0}}}, "usage": gin.H{"prompt_tokens": 1, "total_tokens": 1}}
		case "/v1/rerank":
			payload = gin.H{"results": []gin.H{{"index": 0, "relevance_score": 0.9}}, "usage": gin.H{"total_tokens": 1}}
		default:
			t.Errorf("unexpected synthetic upstream path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		encoded, err := common.Marshal(payload)
		assert.NoError(t, err)
		_, _ = w.Write(encoded)
	}))
	defer upstream.Close()
	root := model.User{Username: "wcs-routing-root", AffCode: "wcs-routing-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1, Group: "default"}
	customer := model.User{Username: "wcs-routing-customer", AffCode: "wcs-routing-customer", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AuthVersion: 1, Group: "default", Quota: 10_000_000}
	require.NoError(t, db.Create(&root).Error)
	require.NoError(t, db.Create(&customer).Error)
	require.NoError(t, model.PublishUserAuthCache(customer.Id))
	now := time.Now().Unix()
	sessionRecord := model.UserSession{SID: "wcs-real-relay-root", UserID: root.Id, Version: 1, UserAuthVersion: 1, Status: model.UserSessionStatusActive, ExpiresAt: now + 3600, RefreshHash: "synthetic-relay-refresh"}
	require.NoError(t, db.Create(&sessionRecord).Error)
	identity := model.AuthSessionIdentity{UserID: root.Id, SessionID: sessionRecord.SID, SessionVersion: 1, UserAuthVersion: 1}
	token := model.Token{UserId: customer.Id, Name: "synthetic relay entitlement", Key: strings.Repeat("T", 48), Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true, Group: "default"}
	require.NoError(t, db.Create(&token).Error)
	channel := model.Channel{Name: "synthetic loopback only", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Key: "synthetic-upstream-secret", BaseURL: &upstream.URL, Models: strings.Join([]string{chat, embedding, rerank}, ","), Group: "default"}
	require.NoError(t, channel.Insert())
	_, code, err := model.IssueWorkbenchLicense("real relay fixture", token.Id, now+3600, now, identity)
	require.NoError(t, err)
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{21}, 32))
	pub := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	hardware := model.WorkbenchHardware{Version: "wcs-hardware-v1", System: strings.Repeat("a", 64), Board: strings.Repeat("b", 64), Disk: strings.Repeat("c", 64), Processor: strings.Repeat("d", 64), Memory: strings.Repeat("e", 64), Graphics: strings.Repeat("f", 64), Machine: strings.Repeat("0", 64)}
	hash, err := hardware.Fingerprint()
	require.NoError(t, err)
	challenge, _, err := model.NewWorkbenchChallenge(pub, hardware, now)
	require.NoError(t, err)
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte("wcs-activate-v1\n"+challenge+"\n"+pub+"\n"+hash)))
	_, session, _, err := model.ExchangeWorkbenchLicense(code, challenge, signature, now)
	require.NoError(t, err)
	service.InitHttpClient()
	engine := gin.New()
	var requestIDs atomic.Int32
	for endpoint, format := range map[string]relaytypes.RelayFormat{"chat/completions": relaytypes.RelayFormatOpenAI, "embeddings": relaytypes.RelayFormatEmbedding, "rerank": relaytypes.RelayFormatRerank} {
		engine.POST("/wechat-service/v1/"+endpoint, middleware.WorkbenchLicenseAuth("/v1/"+endpoint, true), middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
			c.Set(common.RequestIdKey, fmt.Sprintf("synthetic-wcs-real-relay-%d", requestIDs.Add(1)))
			Relay(c, format)
		})
	}
	sequence := 0
	request := func(endpoint string, body any) *httptest.ResponseRecorder {
		encoded, err := common.Marshal(body)
		require.NoError(t, err)
		sequence++
		proof := model.WorkbenchRequestProof{Token: session, Method: "POST", Resource: "/v1/" + endpoint, HardwareHash: hash, Timestamp: time.Now().Unix(), Nonce: fmt.Sprintf("real_relay_nonce_%012d", sequence), BodyHash: model.WorkbenchDigest(string(encoded))}
		req := httptest.NewRequest("POST", "/wechat-service/v1/"+endpoint, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+session)
		req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(proof.Timestamp, 10))
		req.Header.Set("X-Workbench-Nonce", proof.Nonce)
		req.Header.Set("X-Workbench-Hardware", hash)
		req.Header.Set("X-Workbench-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(proof.Payload()))))
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		return response
	}
	for _, test := range []struct {
		endpoint string
		body     any
		expected string
	}{
		{"chat/completions", gin.H{"model": chat, "messages": []gin.H{{"role": "user", "content": "synthetic question"}}, "max_tokens": 32}, "synthetic answer"},
		{"embeddings", gin.H{"model": embedding, "input": []string{"synthetic document"}}, "embedding"},
		{"rerank", gin.H{"model": rerank, "query": "synthetic question", "documents": []string{"synthetic document"}}, "relevance_score"},
	} {
		response := request(test.endpoint, test.body)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		assert.Contains(t, response.Body.String(), test.expected)
		assert.NotContains(t, response.Body.String(), token.Key)
	}
	assert.EqualValues(t, 3, attempts.Load())
	var billed model.User
	require.NoError(t, db.First(&billed, customer.Id).Error)
	assert.Less(t, billed.Quota, customer.Quota, "the existing wallet is charged for successful licensed relay calls")
	beforeFailure := billed.Quota
	fail.Store(true)
	response := request("chat/completions", gin.H{"model": chat, "messages": []gin.H{{"role": "user", "content": "synthetic failure"}}, "max_tokens": 32})
	assert.GreaterOrEqual(t, response.Code, 400)
	assert.EqualValues(t, 4, attempts.Load(), "a rejected chat is never retried by the gateway")
	require.NoError(t, db.First(&billed, customer.Id).Error)
	assert.Equal(t, beforeFailure, billed.Quota, "an upstream failure without usage creates no extra charge")
	require.NoError(t, db.Model(&model.Token{}).Where("id = ?", token.Id).Update("status", common.TokenStatusDisabled).Error)
	assert.Equal(t, http.StatusUnauthorized, request("embeddings", gin.H{"model": embedding, "input": []string{"synthetic document"}}).Code)
	assert.EqualValues(t, 4, attempts.Load(), "disabled entitlement stops before upstream routing")
}

func TestWorkbenchPlatformRelayAttributionAndSeparateLogStatistics(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	logDB, _ := newAuditTestDatabase(t, "sqlite", "")
	require.NoError(t, logDB.AutoMigrate(&model.Log{}))
	model.LOG_DB = logDB
	t.Cleanup(func() {
		connection, err := logDB.DB()
		require.NoError(t, err)
		require.NoError(t, connection.Close())
	})
	previousConsume, previousExport, previousCount := common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken
	previousQuotaUnit := common.QuotaPerUnit
	previousStreamingTimeout := constant.StreamingTimeout
	common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken = true, false, false
	common.QuotaPerUnit = 500000
	constant.StreamingTimeout = 30
	t.Cleanup(func() {
		common.LogConsumeEnabled, common.DataExportEnabled, constant.CountToken = previousConsume, previousExport, previousCount
		common.QuotaPerUnit = previousQuotaUnit
		constant.StreamingTimeout = previousStreamingTimeout
	})
	platforms := []struct{ module, product, channel string }{
		{"wechat", "wechat", "wechat"}, {"wecom", "wecom", "wecom"}, {"douyin", "ecommerce", "douyin"},
		{"taobao", "ecommerce", "qn"}, {"shipinhao", "ecommerce", "wx"}, {"kuaishou", "ecommerce", "ks"},
		{"xiaohongshu", "ecommerce", "xhs"}, {"pinduoduo", "ecommerce", "pdd"}, {"jingdong", "ecommerce", "jd"},
		{"ali1688", "ecommerce", "ali1688"}, {"boss", "boss", "boss"},
	}
	modules, err := common.Marshal(model.WorkbenchModules)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.WorkbenchModuleAccess{}).Where("user_id = ?", f.user.Id).Update("modules", string(modules)).Error)
	const chat, freeChat = "synthetic-platform-attribution", "synthetic-platform-attribution-free"
	withTieredBillingConfig(t, map[string]string{chat: "tiered_expr", freeChat: "tiered_expr"},
		map[string]string{chat: `tier("synthetic", p * 100 + c * 100)`, freeChat: `tier("synthetic", p * 0 + c * 0)`})
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer synthetic-platform-provider", r.Header.Get("Authorization"))
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if !assert.NoError(t, common.DecodeJson(r.Body, &body)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []gin.H{
				{"id": "synthetic-platform", "object": "chat.completion.chunk", "model": body.Model, "choices": []gin.H{{"index": 0, "delta": gin.H{"content": "synthetic answer"}, "finish_reason": nil}}},
				{"id": "synthetic-platform", "object": "chat.completion.chunk", "model": body.Model, "choices": []gin.H{{"index": 0, "delta": gin.H{}, "finish_reason": "stop"}}, "usage": gin.H{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}},
			}
			for _, chunk := range chunks {
				encoded, err := common.Marshal(chunk)
				require.NoError(t, err)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", encoded)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		encoded, err := common.Marshal(gin.H{"id": "synthetic-platform", "object": "chat.completion", "model": body.Model,
			"choices": []gin.H{{"index": 0, "message": gin.H{"role": "assistant", "content": "synthetic answer"}, "finish_reason": "stop"}},
			"usage":   gin.H{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
		require.NoError(t, err)
		_, _ = w.Write(encoded)
	}))
	defer upstream.Close()
	channel := model.Channel{Name: "synthetic attribution loopback", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled,
		Key: "synthetic-platform-provider", BaseURL: &upstream.URL, Models: chat + "," + freeChat, Group: "default"}
	require.NoError(t, channel.Insert())
	engine := gin.New()
	engine.POST("/wechat-service/modules/:module/v1/chat/completions", middleware.WorkbenchModuleRelayAuth("/v1/chat/completions"), middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		c.Set(common.RequestIdKey, c.GetHeader("X-Synthetic-Request-ID"))
		Relay(c, relaytypes.RelayFormatOpenAI)
	})
	engine.GET("/stats", GetXiaoshuChannelStats)
	sequence := 0
	request := func(module, modelName string, stream bool, headers http.Header) (*httptest.ResponseRecorder, string) {
		sequence++
		requestID := fmt.Sprintf("synthetic-platform-request-%d", sequence)
		body, err := common.Marshal(gin.H{"model": modelName, "stream": stream, "max_tokens": 32,
			"messages": []gin.H{{"role": "user", "content": "synthetic question"}}})
		require.NoError(t, err)
		resource := "/modules/" + module + "/v1/chat/completions"
		proof := model.WorkbenchRequestProof{Token: f.proofToken, Method: http.MethodPost, Resource: resource, HardwareHash: f.session.DeviceHash,
			Timestamp: time.Now().Unix(), Nonce: fmt.Sprintf("synthetic-platform-nonce-%d", sequence), BodyHash: model.WorkbenchDigest(string(body))}
		req := httptest.NewRequest(http.MethodPost, "/wechat-service"+resource, bytes.NewReader(body))
		req.Header = headers.Clone()
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.proofToken)
		req.Header.Set("X-Workbench-Timestamp", strconv.FormatInt(proof.Timestamp, 10))
		req.Header.Set("X-Workbench-Nonce", proof.Nonce)
		req.Header.Set("X-Workbench-Hardware", proof.HardwareHash)
		req.Header.Set("X-Workbench-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(f.key, []byte(proof.Payload()))))
		req.Header.Set("X-Synthetic-Request-ID", requestID)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		return response, requestID
	}
	var totalQuota int64
	for _, platform := range platforms {
		for _, headerMode := range []string{"absent", "matching", "conflicting"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", platform.module, headerMode, stream), func(t *testing.T) {
					headers := http.Header{}
					if headerMode != "absent" {
						headers.Set(model.XiaoshuProductHeader, platform.product)
						headers.Set(model.XiaoshuChannelHeader, platform.channel)
						headers.Set(model.XiaoshuShopHeader, "synthetic-shop")
					}
					if headerMode == "conflicting" {
						product, code := "wecom", "wechat"
						if platform.product == product {
							product = "boss"
						}
						if platform.channel == code {
							code = "xhs"
						}
						headers.Set(model.XiaoshuProductHeader, product)
						headers.Set(model.XiaoshuChannelHeader, code)
					}
					response, requestID := request(platform.module, chat, stream, headers)
					require.Equal(t, http.StatusOK, response.Code, response.Body.String())
					assert.Contains(t, response.Body.String(), "synthetic answer")
					var log model.Log
					require.NoError(t, logDB.Where("request_id = ? AND type = ?", requestID, model.LogTypeConsume).First(&log).Error)
					assert.Equal(t, f.user.Id, log.UserId)
					assert.Equal(t, f.token.Id, log.TokenId)
					assert.Equal(t, channel.Id, log.ChannelId)
					assert.Equal(t, stream, log.IsStream)
					assert.Equal(t, 1, log.PromptTokens)
					assert.Equal(t, 1, log.CompletionTokens)
					assert.Positive(t, log.Quota)
					var other struct {
						AdminInfo map[string]any `json:"admin_info"`
					}
					require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
					assert.Equal(t, platform.product, other.AdminInfo[model.XiaoshuProductKey])
					assert.Equal(t, platform.channel, other.AdminInfo[model.XiaoshuChannelKey])
					if platform.module == "boss" || headerMode == "absent" {
						assert.NotContains(t, other.AdminInfo, model.XiaoshuShopKey)
					} else {
						assert.Equal(t, "synthetic-shop", other.AdminInfo[model.XiaoshuShopKey])
					}
					totalQuota += int64(log.Quota)
				})
			}
		}
	}
	response, requestID := request("wechat", freeChat, false, http.Header{})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var freeLog model.Log
	require.NoError(t, logDB.Where("request_id = ? AND type = ?", requestID, model.LogTypeConsume).First(&freeLog).Error)
	assert.Zero(t, freeLog.Quota, "free calls retain channel attribution and call counts")
	var billed model.User
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Equal(t, int64(f.user.Quota)-totalQuota, int64(billed.Quota), "logged quota matches actual wallet deductions")
	beforeDisabled := billed.Quota
	common.LogConsumeEnabled = false
	response, requestID = request("wechat", chat, true, http.Header{})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var disabledCount int64
	require.NoError(t, logDB.Model(&model.Log{}).Where("request_id = ?", requestID).Count(&disabledCount).Error)
	assert.Zero(t, disabledCount, "disabled usage logging does not invent a channel record")
	require.NoError(t, f.db.First(&billed, f.user.Id).Error)
	assert.Less(t, billed.Quota, beforeDisabled, "the existing accounting flow remains active with logging disabled")
	var mainLogCount int64
	require.NoError(t, f.db.Model(&model.Log{}).Count(&mainLogCount).Error)
	assert.Zero(t, mainLogCount, "usage logs belong only to the separate log database")
	statsResponse := httptest.NewRecorder()
	engine.ServeHTTP(statsResponse, httptest.NewRequest(http.MethodGet, "/stats", nil))
	require.Equal(t, http.StatusOK, statsResponse.Code, statsResponse.Body.String())
	var stats struct {
		Data struct {
			Items []xiaoshuChannelStatItem     `json:"items"`
			Total struct{ Calls, Quota int64 } `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(statsResponse.Body.Bytes(), &stats))
	assert.Len(t, stats.Data.Items, len(platforms))
	assert.EqualValues(t, len(platforms)*6+1, stats.Data.Total.Calls)
	assert.Equal(t, totalQuota, stats.Data.Total.Quota)
	assert.EqualValues(t, len(platforms)*6+2, attempts.Load(), "each signed request submits once to the isolated fake upstream")
}

func TestWorkbenchChannelStatsUnattributedUsageAndCalendarRange(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	t.Setenv("TEST_MANAGE_USER_SEPARATE_LOG_DB", "1")
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, zone).Unix()
	end := time.Date(2026, time.November, 2, 0, 0, 0, 0, zone).Unix() - 1
	assert.Equal(t, 16, time.Unix(start, 0).UTC().Hour(), "calendar boundaries are passed as Unix seconds, not reparsed in server time")
	logs := []model.Log{
		{UserId: 1, CreatedAt: start, Type: model.LogTypeConsume, Quota: 100, PromptTokens: 2, CompletionTokens: 1, Other: `{"admin_info":{"xiaoshu_channel":"wechat","xiaoshu_product":"wechat"}}`},
		{UserId: 2, CreatedAt: start + 1, Type: model.LogTypeConsume, Quota: 50, PromptTokens: 2, Other: `{}`},
		{UserId: 2, CreatedAt: start + 2, Type: model.LogTypeConsume, Quota: 30, PromptTokens: 3, Other: `{broken`},
		{UserId: 2, CreatedAt: start + 3, Type: model.LogTypeConsume, Quota: 20, CompletionTokens: 1, Other: `{"admin_info":{"xiaoshu_channel":"invalid","xiaoshu_product":"ecommerce","xiaoshu_shop":"unverified-shop"}}`},
		{UserId: 1, CreatedAt: start + 4, Type: model.LogTypeConsume, Quota: 70, PromptTokens: 2, CompletionTokens: 1, Other: `{"admin_info":{"xiaoshu_channel":"DOUYIN","xiaoshu_product":"ecommerce"}}`},
		{UserId: 3, CreatedAt: start + 5, Type: model.LogTypeConsume, Quota: 10},
		{UserId: 2, CreatedAt: end, Type: model.LogTypeConsume, Quota: 40, PromptTokens: 1},
		{UserId: 1, CreatedAt: start - 1, Type: model.LogTypeConsume, Quota: 999},
		{UserId: 1, CreatedAt: end + 1, Type: model.LogTypeConsume, Quota: 999},
		{UserId: 1, CreatedAt: start + 6, Type: model.LogTypeTopup, Quota: 999},
		{UserId: 1, CreatedAt: start + 7, Type: model.LogTypeError, Quota: 999},
	}
	require.NoError(t, model.LOG_DB.Create(&logs).Error)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("id = ?", logs[5].Id).Update("other", nil).Error)
	require.NoError(t, db.Create(&model.Log{UserId: 1, CreatedAt: start, Type: model.LogTypeConsume, Quota: 999,
		Other: `{"admin_info":{"xiaoshu_channel":"wecom"}}`}).Error)
	previousUnit, previousRate := common.QuotaPerUnit, operation_setting.USDExchangeRate
	common.QuotaPerUnit, operation_setting.USDExchangeRate = 100, 7
	t.Cleanup(func() { common.QuotaPerUnit, operation_setting.USDExchangeRate = previousUnit, previousRate })
	engine := gin.New()
	engine.GET("/stats", GetXiaoshuChannelStats)
	for _, productOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("product-only=%t", productOnly), func(t *testing.T) {
			t.Setenv("WORKBENCH_PRODUCT_ONLY", strconv.FormatBool(productOnly))
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/stats?start=%d&end=%d", start, end), nil))
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var stats struct {
				Data struct {
					Range struct{ Start, End int64 } `json:"range"`
					Items []xiaoshuChannelStatItem   `json:"items"`
					Total struct {
						Calls   int64  `json:"calls"`
						Quota   int64  `json:"quota"`
						CostCNY string `json:"cost_cny"`
					} `json:"total"`
				} `json:"data"`
			}
			require.NoError(t, common.Unmarshal(response.Body.Bytes(), &stats))
			assert.Equal(t, start, stats.Data.Range.Start)
			assert.Equal(t, end, stats.Data.Range.End)
			byChannel := make(map[string]xiaoshuChannelStatItem)
			for _, item := range stats.Data.Items {
				byChannel[item.Channel] = item
			}
			assert.EqualValues(t, 100, byChannel["wechat"].Quota)
			assert.EqualValues(t, 70, byChannel["douyin"].Quota)
			assert.NotContains(t, byChannel, "wecom", "a main-database decoy must never enter log statistics")
			if !productOnly {
				assert.Len(t, stats.Data.Items, 2)
				assert.NotContains(t, byChannel, "unattributed")
				assert.EqualValues(t, 2, stats.Data.Total.Calls)
				assert.EqualValues(t, 170, stats.Data.Total.Quota)
				assert.Equal(t, "11.90", stats.Data.Total.CostCNY)
				return
			}
			var actual struct{ Calls, Quota int64 }
			require.NoError(t, model.LOG_DB.Model(&model.Log{}).Select("count(*) AS calls, sum(quota) AS quota").
				Where("type = ? AND created_at >= ? AND created_at <= ?", model.LogTypeConsume, start, end).Scan(&actual).Error)
			assert.Equal(t, actual.Calls, stats.Data.Total.Calls)
			assert.Equal(t, actual.Quota, stats.Data.Total.Quota)
			assert.Equal(t, "22.40", stats.Data.Total.CostCNY)
			require.Len(t, stats.Data.Items, 3)
			unknown := byChannel["unattributed"]
			assert.EqualValues(t, 5, unknown.Calls)
			assert.EqualValues(t, 150, unknown.Quota)
			assert.Equal(t, 2, unknown.Users)
			assert.Empty(t, unknown.Products)
			assert.Zero(t, unknown.Shops, "a shop must not be invented from incomplete attribution")
			assert.EqualValues(t, 6, unknown.PromptTokens)
			assert.EqualValues(t, 1, unknown.CompletionTokens)
		})
	}
	singleSecond := httptest.NewRecorder()
	engine.ServeHTTP(singleSecond, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/stats?start=%d&end=%d", start, start), nil))
	require.Equal(t, http.StatusOK, singleSecond.Code, singleSecond.Body.String())
	var singleStats struct {
		Data struct {
			Total struct{ Calls, Quota int64 } `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(singleSecond.Body.Bytes(), &singleStats))
	assert.EqualValues(t, 1, singleStats.Data.Total.Calls, "midnight permits the current second's closed interval")
	assert.EqualValues(t, 100, singleStats.Data.Total.Quota)
	reversed := httptest.NewRecorder()
	engine.ServeHTTP(reversed, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/stats?start=%d&end=%d", start+1, start), nil))
	assert.Equal(t, http.StatusBadRequest, reversed.Code)
	var unchanged []model.Log
	require.NoError(t, model.LOG_DB.Order("id").Find(&unchanged).Error)
	for i, original := range logs {
		assert.Equal(t, original.Other, unchanged[i].Other, "statistics never backfill attribution or rewrite existing logs")
		assert.Equal(t, original.Quota, unchanged[i].Quota)
	}
}

func TestWorkbenchAccountOwnershipAndCredentialsMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_PEPPER", "synthetic-account-license-pepper-not-production")
	now := time.Now().Unix()
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback DSN not configured")
			}
			db, _ := newAuditTestDatabase(t, kind, dsn)
			db = db.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
			connection, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, connection.Close()) })
			typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
			useLogExportDatabases(t, db, db, typ, typ)
			for range 2 {
				require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.UserSession{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchChallenge{}, &model.WorkbenchNonce{}))
			}
			root := model.User{Username: "account-root", AffCode: "account-root", Role: 100, Status: 1, AuthVersion: 1}
			phoneA, phoneB := "+8613800000001", "+8613800000002"
			seedWorkbenchPhoneAccounts(t, db, phoneA, phoneB)
			first := model.User{Username: "account-a", AffCode: "account-a", PhoneE164: &phoneA, Role: 1, Status: 1, AuthVersion: 1, Quota: 123456}
			second := model.User{Username: "account-b", AffCode: "account-b", PhoneE164: &phoneB, Role: 1, Status: 1, AuthVersion: 1, Quota: 654321}
			for _, user := range []*model.User{&root, &first, &second} {
				require.NoError(t, db.Create(user).Error)
			}
			makeSession := func(user model.User, sid string) model.AuthSessionIdentity {
				require.NoError(t, db.Create(&model.UserSession{SID: sid, UserID: user.Id, Version: 1, UserAuthVersion: 1, Status: "active", LoginMethod: "phone", CreatedAt: now, ExpiresAt: now + 3600, RefreshHash: "synthetic"}).Error)
				return model.AuthSessionIdentity{UserID: user.Id, SessionID: sid, SessionVersion: 1, UserAuthVersion: 1}
			}
			rootID, a, b := makeSession(root, "account-root"), makeSession(first, "account-a"), makeSession(second, "account-b")
			license, code, err := model.IssueWorkbenchLicense("Unclaimed product", 0, 0, now, rootID)
			require.NoError(t, err)
			assert.Zero(t, license.UserID)
			assert.Zero(t, license.TokenID)
			key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, 32))
			pub := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
			hardware := model.WorkbenchHardware{Version: "wcs-hardware-v1", System: strings.Repeat("a", 64), Board: strings.Repeat("b", 64), Disk: strings.Repeat("c", 64), Processor: strings.Repeat("d", 64), Memory: strings.Repeat("e", 64), Graphics: strings.Repeat("f", 64), Machine: strings.Repeat("0", 64)}
			hw, err := hardware.Fingerprint()
			require.NoError(t, err)
			challenge := func(who model.AuthSessionIdentity) (string, string) {
				n, _, err := model.NewWorkbenchChallenge(pub, hardware, now, who)
				require.NoError(t, err)
				return n, base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte("wcs-activate-v1\n"+n+"\n"+pub+"\n"+hw)))
			}
			n, sig := challenge(a)
			_, _, _, err = model.ExchangeWorkbenchLicense(code, n, sig, now, model.WorkbenchAccountBinding{Identity: b})
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "challenge is account-bound")
			bound, token, _, err := model.ExchangeWorkbenchLicense(code, n, sig, now, model.WorkbenchAccountBinding{Identity: a})
			require.NoError(t, err)
			assert.Equal(t, first.Id, bound.UserID)
			var relay model.Token
			require.NoError(t, db.First(&relay, bound.TokenID).Error)
			assert.Equal(t, first.Id, relay.UserId)
			proof := func() model.WorkbenchRequestProof {
				value := model.WorkbenchRequestProof{Token: token, Method: "GET", Resource: "/license/check", HardwareHash: hw, Timestamp: now, Nonce: base64.RawURLEncoding.EncodeToString([]byte(common.GetRandomString(24))), BodyHash: model.WorkbenchDigest("")}
				value.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(value.Payload())))
				return value
			}
			_, _, err = model.AuthenticateWorkbench(proof(), now)
			require.NoError(t, err)
			require.NoError(t, model.ManageWorkbenchLicense(bound.ID, "unbind", now, rootID))
			n, sig = challenge(b)
			_, _, _, err = model.ExchangeWorkbenchLicense(code, n, sig, now, model.WorkbenchAccountBinding{Identity: b})
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "unbind retains account ownership")
			n, sig = challenge(a)
			_, token, _, err = model.ExchangeWorkbenchLicense(code, n, sig, now, model.WorkbenchAccountBinding{Identity: a})
			require.NoError(t, err)
			n, sig = challenge(b)
			_, _, _, err = model.ExchangeWorkbenchLicense("", n, sig, now, model.WorkbenchAccountBinding{Identity: b, ResumeID: bound.ID})
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied)
			n, sig = challenge(a)
			_, token, _, err = model.ExchangeWorkbenchLicense("", n, sig, now, model.WorkbenchAccountBinding{Identity: a, ResumeID: bound.ID})
			require.NoError(t, err, "same account/computer can resume without storing the activation code")
			require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", a.SessionID).Update("login_method", "password").Error)
			assert.Error(t, model.SetWorkbenchCredentials(a, "chosen_name", "synthetic-long-password", now), "password login cannot authorize a new password")
			require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", a.SessionID).Updates(map[string]any{"login_method": "phone", "created_at": now - 301}).Error)
			assert.Error(t, model.SetWorkbenchCredentials(a, "chosen_name", "synthetic-long-password", now), "old SMS login cannot authorize credentials")
			require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", a.SessionID).Update("created_at", now).Error)
			assert.Error(t, model.SetWorkbenchCredentials(a, second.Username, "synthetic-long-password", now), "cannot take another account name")
			require.NoError(t, model.SetWorkbenchCredentials(a, "chosen_name", "synthetic-long-password", now))
			var saved model.User
			require.NoError(t, db.First(&saved, first.Id).Error)
			assert.Equal(t, "chosen_name", saved.Username)
			assert.Equal(t, int64(2), saved.AuthVersion)
			assert.Equal(t, 123456, saved.Quota)
			assert.Equal(t, phoneA, *saved.PhoneE164)
			assert.True(t, common.ValidatePasswordAndHash("synthetic-long-password", saved.Password))
			assert.Contains(t, saved.Password, "$argon2id$")
			_, _, err = model.AuthenticateWorkbench(proof(), now)
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "password change invalidates device sessions too")
			assert.Error(t, model.SetWorkbenchCredentials(a, "other_name", "synthetic-long-password", now), "replayed credential change denied")
			saved = model.User{}
			require.NoError(t, db.First(&saved, second.Id).Error)
			assert.Equal(t, 654321, saved.Quota)
			require.NoError(t, db.First(&license, license.ID).Error)
			assert.Equal(t, first.Id, license.UserID)
		})
	}
}

func TestWorkbenchPaymentVerificationAndAccountIsolation(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	db, _ := newAuditTestDatabase(t, "sqlite", "")
	connection, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, connection.Close()) })
	useLogExportDatabases(t, db, db, common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.Log{}))
	require.NoError(t, db.AutoMigrate(model.WalletFundingModels()...))
	customer := model.User{Username: "payer", AffCode: "payer", Role: 1, Status: 1, AuthVersion: 1, Quota: 0}
	require.NoError(t, db.Create(&customer).Error)
	other := model.User{Username: "other-payer", AffCode: "other-payer", Role: 1, Status: 1, AuthVersion: 1, Quota: 0}
	require.NoError(t, db.Create(&other).Error)
	oldEnabled, oldApp, oldMch, oldV3, oldSerial, oldKey, oldMerchantSerial, oldMerchantKey, oldNotify := common.WechatPayEnabled, common.WechatAppId, common.WechatMchId, common.WechatApiV3Key, common.WechatPlatformKeyId, common.WechatPlatformKeyPath, common.WechatMerchantSerial, common.WechatMerchantKeyPath, common.WechatNotifyUrl
	t.Cleanup(func() {
		common.WechatPayEnabled, common.WechatAppId, common.WechatMchId, common.WechatApiV3Key, common.WechatPlatformKeyId, common.WechatPlatformKeyPath, common.WechatMerchantSerial, common.WechatMerchantKeyPath, common.WechatNotifyUrl = oldEnabled, oldApp, oldMch, oldV3, oldSerial, oldKey, oldMerchantSerial, oldMerchantKey, oldNotify
	})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "platform.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0600))
	common.WechatPayEnabled = true
	common.WechatAppId = "app-fixture"
	common.WechatMchId = "mch-fixture"
	common.WechatApiV3Key = strings.Repeat("V", 32)
	common.WechatPlatformKeyId = "fixture-key"
	common.WechatPlatformKeyPath = path
	common.WechatMerchantSerial = "fixture"
	common.WechatMerchantKeyPath = filepath.Join(t.TempDir(), "merchant.pem")
	require.NoError(t, os.WriteFile(common.WechatMerchantKeyPath, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600))
	common.WechatNotifyUrl = "https://payments.example.test/notify"

	previousRate, previousQuota, previousAPI := operation_setting.USDExchangeRate, common.QuotaPerUnit, common.WechatApiBase
	previousPayment := *operation_setting.GetPaymentSetting()
	t.Cleanup(func() {
		operation_setting.USDExchangeRate, common.QuotaPerUnit, common.WechatApiBase = previousRate, previousQuota, previousAPI
		*operation_setting.GetPaymentSetting() = previousPayment
	})
	operation_setting.USDExchangeRate, common.QuotaPerUnit = 7.3, 500000
	operation_setting.GetPaymentSetting().ComplianceConfirmed = false
	var checkouts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkouts.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v3/pay/transactions/native", r.URL.Path)
		var request struct {
			Description string
			Amount      struct {
				Total    int64
				Currency string
			}
		}
		if err := common.DecodeJson(r.Body, &request); !assert.NoError(t, err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, "客服余额充值 1 元", request.Description)
		assert.Equal(t, int64(100), request.Amount.Total)
		assert.Equal(t, "CNY", request.Amount.Currency)
		assert.NotEmpty(t, r.Header.Get("Authorization"))
		body := []byte(`{"code_url":"weixin://wxpay/bizpayurl?pr=synthetic"}`)
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		nonce := "synthetic-checkout"
		digest := sha256.Sum256([]byte(timestamp + "\n" + nonce + "\n" + string(body) + "\n"))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Wechatpay-Timestamp", timestamp)
		w.Header().Set("Wechatpay-Nonce", nonce)
		w.Header().Set("Wechatpay-Serial", "fixture-key")
		w.Header().Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(signature))
		_, _ = w.Write(body)
	}))
	t.Cleanup(provider.Close)
	common.WechatApiBase = provider.URL

	checkout := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/user/wechat/native", strings.NewReader(`{"amount":1}`))
		c.Set("id", customer.Id)
		RequestWechatNativePay(c)
		return w
	}
	capability := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(capability)
	WorkbenchCapabilities(ctx)
	assert.Contains(t, capability.Body.String(), `"wechat_pay_ready":true`)
	info := httptest.NewRecorder()
	ctx, _ = gin.CreateTestContext(info)
	GetTopUpInfo(ctx)
	assert.Contains(t, info.Body.String(), `"enable_wechat_topup":true`)
	assert.Contains(t, info.Body.String(), `"enable_redemption":false`)
	assert.Contains(t, info.Body.String(), `"payment_compliance_confirmed":false`)

	t.Run("ordinary deployment still requires confirmation", func(t *testing.T) {
		t.Setenv("WORKBENCH_PRODUCT_ONLY", "false")
		assert.False(t, isWechatTopUpEnabled())
		assert.Contains(t, checkout().Body.String(), `"success":false`)
	})
	common.WechatPayEnabled = false
	assert.Contains(t, checkout().Body.String(), `"success":false`)
	common.WechatPayEnabled = true
	assert.Zero(t, checkouts.Load())
	assert.Contains(t, checkout().Body.String(), `"code_url":"weixin://wxpay/bizpayurl?pr=synthetic"`)
	assert.Equal(t, int32(1), checkouts.Load())
	var order model.TopUp
	require.NoError(t, db.Where("user_id = ?", customer.Id).First(&order).Error)
	assert.Equal(t, float64(1), order.Money)
	assert.Equal(t, int64(68493), order.Amount)
	assert.Equal(t, common.TopUpStatusPending, order.Status)
	assert.Error(t, model.ManualCompleteTopUp(order.TradeNo, "127.0.0.1"), "manual completion cannot mark a pending WeChat order as paid")
	var balanceBeforePayment model.User
	require.NoError(t, db.First(&balanceBeforePayment, customer.Id).Error)
	assert.Zero(t, balanceBeforePayment.Quota)
	queryBody := []byte(`{"trade_state":"SUCCESS"}`)
	queryResponse := &http.Response{Header: make(http.Header)}
	assert.Error(t, common.VerifyWechatAPIResponse(queryResponse, queryBody), "unsigned provider query/checkout responses are not trusted")
	queryTimestamp := strconv.FormatInt(time.Now().Unix(), 10)
	queryNonce := "synthetic-query-nonce"
	queryDigest := sha256.Sum256([]byte(queryTimestamp + "\n" + queryNonce + "\n" + string(queryBody) + "\n"))
	querySignature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, queryDigest[:])
	require.NoError(t, err)
	queryResponse.Header.Set("Wechatpay-Timestamp", queryTimestamp)
	queryResponse.Header.Set("Wechatpay-Nonce", queryNonce)
	queryResponse.Header.Set("Wechatpay-Serial", "fixture-key")
	queryResponse.Header.Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(querySignature))
	require.NoError(t, common.VerifyWechatAPIResponse(queryResponse, queryBody))
	assert.Error(t, common.VerifyWechatAPIResponse(queryResponse, append(queryBody, ' ')), "body tampering is rejected")
	_, err = common.DecryptWechatResource("invalid", "short", "")
	assert.Error(t, err, "invalid GCM nonce returns an error without panicking")
	handler := gin.New()
	handler.POST("/notify", WechatPayNotify)
	notify := func(app, mch, currency string, amount int64, tamper bool) *httptest.ResponseRecorder {
		payload, err := common.Marshal(gin.H{"appid": app, "mchid": mch, "out_trade_no": order.TradeNo, "transaction_id": "provider-transaction", "trade_state": "SUCCESS", "amount": gin.H{"total": amount, "currency": currency}})
		require.NoError(t, err)
		block, err := aes.NewCipher([]byte(common.WechatApiV3Key))
		require.NoError(t, err)
		gcm, err := cipher.NewGCM(block)
		require.NoError(t, err)
		nonce := "fixture12345"
		aad := "transaction"
		encrypted := gcm.Seal(nil, []byte(nonce), payload, []byte(aad))
		body, err := common.Marshal(gin.H{"event_type": "TRANSACTION.SUCCESS", "resource": gin.H{"algorithm": "AEAD_AES_256_GCM", "ciphertext": base64.StdEncoding.EncodeToString(encrypted), "nonce": nonce, "associated_data": aad}})
		require.NoError(t, err)
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		signatureNonce := "synthetic-signature-nonce"
		digest := sha256.Sum256([]byte(timestamp + "\n" + signatureNonce + "\n" + string(body) + "\n"))
		signed, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		require.NoError(t, err)
		if tamper {
			body = append(body, ' ')
		}
		request := httptest.NewRequest("POST", "/notify", bytes.NewReader(body))
		request.Header.Set("Wechatpay-Timestamp", timestamp)
		request.Header.Set("Wechatpay-Nonce", signatureNonce)
		request.Header.Set("Wechatpay-Signature", base64.StdEncoding.EncodeToString(signed))
		request.Header.Set("Wechatpay-Serial", "fixture-key")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, test := range []struct {
		app, mch, currency string
		amount             int64
		tamper             bool
	}{{"wrong", "mch-fixture", "CNY", 100, false}, {"app-fixture", "wrong", "CNY", 100, false}, {"app-fixture", "mch-fixture", "USD", 100, false}, {"app-fixture", "mch-fixture", "CNY", 101, false}, {"app-fixture", "mch-fixture", "CNY", 100, true}} {
		assert.GreaterOrEqual(t, notify(test.app, test.mch, test.currency, test.amount, test.tamper).Code, 400)
		var saved model.User
		require.NoError(t, db.First(&saved, customer.Id).Error)
		assert.Zero(t, saved.Quota)
	}
	for range 2 {
		require.Equal(t, 200, notify("app-fixture", "mch-fixture", "CNY", 100, false).Code)
	}
	var saved model.User
	require.NoError(t, db.First(&saved, customer.Id).Error)
	assert.Equal(t, 68493, saved.Quota, "duplicate verified notification credits only once")
	saved = model.User{}
	require.NoError(t, db.First(&saved, other.Id).Error)
	assert.Zero(t, saved.Quota)
	// Polling a known order number still requires its actual owner.
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest("GET", "/?out_trade_no="+order.TradeNo, nil)
	context.Set("id", other.Id)
	GetWechatTopUpStatus(context)
	assert.NotContains(t, response.Body.String(), "provider-transaction")
	assert.Contains(t, response.Body.String(), "false")
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		operation_setting.USDExchangeRate = rate
		assert.Zero(t, quotaFromYuan(1))
	}
	operation_setting.USDExchangeRate = 7
	common.QuotaPerUnit = 500000
	assert.Equal(t, 500000, quotaFromYuan(7))
	assert.Zero(t, quotaFromYuan(100001))
	assert.Zero(t, quotaFromYuan(-1))
}

func TestWorkbenchProductHTTPHasNoCustomerRelayBypass(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	db, _ := setupPhoneAuthRecovery(t)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchChallenge{}, &model.WorkbenchNonce{}))
	phone := "+8613800000011"
	seedWorkbenchPhoneAccounts(t, db, phone)
	user := model.User{Username: "http-account", AffCode: "http-account", PhoneE164: &phone, Role: 1, Status: 1, AuthVersion: 1, Quota: 1024}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, model.PublishUserAuthCache(user.Id))
	bundle, err := service.CreateLoginSession(user.Id, "phone", "127.0.0.1", "workbench-account-test")
	require.NoError(t, err)
	app := gin.New()
	app.GET("/api/wechat-service/account", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), GetWorkbenchAccount)
	app.POST("/api/wechat-service/challenge", middleware.WorkbenchActivationAccount(), WorkbenchActivationChallenge)
	app.POST("/api/token/", middleware.UserAuth(), func(c *gin.Context) { c.JSON(200, gin.H{"unsafe": "token created"}) })
	app.POST("/pg/chat/completions", middleware.UserAuth(), middleware.Distribute(), func(c *gin.Context) { c.JSON(200, gin.H{"unsafe": "relay admitted"}) })
	app.POST("/v1/chat/completions", middleware.TokenAuth(), func(c *gin.Context) { c.JSON(200, gin.H{"unsafe": "relay admitted"}) })
	request := func(method, path, credential string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://console.test"+path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+credential)
		response := httptest.NewRecorder()
		app.ServeHTTP(response, req)
		return response
	}
	account := request("GET", "/api/wechat-service/account", bundle.AccessToken)
	assert.Equal(t, 200, account.Code)
	assert.Contains(t, account.Body.String(), "1024")
	assert.Equal(t, 401, request("POST", "/api/wechat-service/challenge", "").Code)
	assert.Equal(t, 403, request("POST", "/api/token/", bundle.AccessToken).Code)
	assert.Equal(t, 403, request("POST", "/pg/chat/completions", bundle.AccessToken).Code)
	assert.Equal(t, 403, request("POST", "/v1/chat/completions", "synthetic-direct-key").Code)
	response := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(response)
	context.Request = httptest.NewRequest("POST", "https://console.test/api/user/phone/login", nil)
	context.Set("relay_key", "synthetic-secret-relay")
	context.Set("relay_key_id", 77)
	writeLoginResponse(context, &user, bundle)
	assert.NotContains(t, response.Body.String(), "synthetic-secret-relay")
	assert.NotContains(t, response.Body.String(), "relay_key")
}

func TestWorkbenchPhoneLoginCredentialsAndWalletKeepOneUserID(t *testing.T) {
	t.Setenv("WORKBENCH_PHONE_LOGIN_MODE", "whitelist_fixed")
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	db, _ := setupPhoneAuthRecovery(t)
	require.NoError(t, db.AutoMigrate(&model.WorkbenchSession{}))
	previousBypass, previousPassword, previousEncryption := common.PhoneSmsDevBypass, common.PasswordLoginEnabled, common.PasswordLoginEncryptionEnabled
	common.PhoneSmsDevBypass = false
	common.PasswordLoginEnabled = true
	common.PasswordLoginEncryptionEnabled = false
	common.PhoneRegistrationBonusYuan = 0
	common.QuotaForNewUser = 0
	t.Cleanup(func() {
		common.PhoneSmsDevBypass = previousBypass
		common.PasswordLoginEnabled = previousPassword
		common.PasswordLoginEncryptionEnabled = previousEncryption
	})
	phone := "+8613800000022"
	operator, _ := manualPhoneOperator(t, db)
	_, otp, err := model.IssueFixedPhoneLoginGrant(phone, operator)
	require.NoError(t, err)
	response, login := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, otp))
	require.True(t, login.Success, response.Body.String())
	assert.Empty(t, login.Data.RelayKey)
	assert.NotContains(t, response.Body.String(), "relay_key")
	uid := login.Data.User.ID
	require.Positive(t, uid)
	app := gin.New()
	app.POST("/api/wechat-service/account/credentials", middleware.UserAuth(), middleware.WorkbenchAccountAuth(), SetWorkbenchCredentials)
	body := strings.NewReader(`{"username":"chosen_customer","password":"a-synthetic-long-password"}`)
	request := httptest.NewRequest("POST", "https://console.test/api/wechat-service/account/credentials", body)
	request.Header.Set("Authorization", "Bearer "+login.Data.AccessToken)
	result := httptest.NewRecorder()
	app.ServeHTTP(result, request)
	require.Equal(t, 200, result.Code)
	require.Contains(t, result.Body.String(), "login_required")
	_, passwordLogin := phoneAuthRequest(t, Login, gin.H{"username": "chosen_customer", "password": "a-synthetic-long-password"})
	require.True(t, passwordLogin.Success)
	assert.Equal(t, uid, passwordLogin.Data.User.ID)
	assert.Empty(t, passwordLogin.Data.RelayKey)
	// Advance only this isolated fixture's dispatch timestamp; no real SMS or sleep.
	require.NoError(t, db.Model(&model.AuthFlow{}).Where("purpose = ?", "phone_challenge").Update("created_at", time.Now().Add(-2*time.Minute)).Error)
	_, again := phoneAuthRequest(t, PhoneLogin, fixedPhoneRequest(t, db, phone, otp))
	require.True(t, again.Success)
	assert.Equal(t, uid, again.Data.User.ID)
	var count int64
	require.NoError(t, db.Model(&model.User{}).Where("phone_e164 = ?", phone).Count(&count).Error)
	assert.EqualValues(t, 1, count)
	var user model.User
	require.NoError(t, db.First(&user, uid).Error)
	assert.Zero(t, user.Quota)
	common.PhoneSmsDevBypass = true
	_, denied := phoneAuthRequest(t, PhoneLogin, phoneLoginRequest{PhoneE164: phone, Code: otp})
	assert.False(t, denied.Success, "development fixed-code bypass is never accepted by the product")
}

// Historical candidate schema: deliberately lacks account and parent-session fields.
type workbenchLicenseBeforeAccounts struct {
	ID           int
	Name         string
	CodeHash     string `gorm:"type:char(64);uniqueIndex"`
	CodeHint     string
	TokenID      int
	Status       string
	PublicKey    string
	HardwareHash string
	Version      int64
	BoundAt      int64
	ExpiresAt    int64
	CreatedAt    int64
	UpdatedAt    int64
}

func (workbenchLicenseBeforeAccounts) TableName() string { return "workbench_licenses" }

type workbenchSessionBeforeAccounts struct {
	ID        string `gorm:"type:char(64);primaryKey"`
	LicenseID int
	Version   int64
	ExpiresAt int64
	RevokedAt int64
}

func (workbenchSessionBeforeAccounts) TableName() string { return "workbench_sessions" }
func TestWorkbenchAccountLegacySchemaUpgradeMatrix(t *testing.T) {
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback DSN not configured")
			}
			db, _ := newAuditTestDatabase(t, kind, dsn)
			connection, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, connection.Close()) })
			require.NoError(t, db.AutoMigrate(&workbenchLicenseBeforeAccounts{}, &workbenchSessionBeforeAccounts{}))
			old := workbenchLicenseBeforeAccounts{Name: "retained-license", CodeHash: strings.Repeat("a", 64), CodeHint: "ABC234", TokenID: 77, Status: "enabled", Version: 3, BoundAt: 123}
			require.NoError(t, db.Create(&old).Error)
			session := workbenchSessionBeforeAccounts{ID: strings.Repeat("b", 64), LicenseID: old.ID, Version: 3, ExpiresAt: time.Now().Unix() + 3600}
			require.NoError(t, db.Create(&session).Error)
			for range 2 {
				require.NoError(t, db.AutoMigrate(&model.WorkbenchLicense{}, &model.WorkbenchSession{}, &model.WorkbenchChallenge{}, &model.WorkbenchNonce{}))
			}
			var license model.WorkbenchLicense
			require.NoError(t, db.First(&license, old.ID).Error)
			assert.Equal(t, 77, license.TokenID)
			assert.Equal(t, strings.Repeat("a", 64), license.CodeHash)
			assert.Equal(t, int64(3), license.Version)
			assert.Zero(t, license.UserID)
			var kept model.WorkbenchSession
			require.NoError(t, db.First(&kept, "id = ?", session.ID).Error)
			assert.Equal(t, old.ID, kept.LicenseID)
			assert.Empty(t, kept.ParentSID)
			assert.Zero(t, kept.UserID)
		})
	}
}

func TestWorkbenchEnterprisePackageDatabaseMatrix(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	now := time.Now().Unix()
	for _, kind := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			dsn := os.Getenv("TEST_" + strings.ToUpper(kind) + "_DSN")
			if kind != "sqlite" && dsn == "" {
				t.Skip("loopback DSN not configured")
			}
			db, _ := newAuditTestDatabase(t, kind, dsn)
			connection, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, connection.Close()) })
			typ := map[string]common.DatabaseType{"sqlite": common.DatabaseTypeSQLite, "mysql": common.DatabaseTypeMySQL, "postgres": common.DatabaseTypePostgreSQL}[kind]
			useLogExportDatabases(t, db, db, typ, typ)
			for range 2 {
				require.NoError(t, db.AutoMigrate(&model.User{}, &model.UserSession{}, &model.WorkbenchLicense{}, &model.WorkbenchContext{}, &model.WorkbenchPackage{}))
			}
			root := model.User{Username: "scene-root", AffCode: "scene-root", Role: 100, Status: 1, AuthVersion: 1}
			require.NoError(t, db.Create(&root).Error)
			session := model.UserSession{SID: "scene-root", UserID: root.Id, Version: 1, UserAuthVersion: 1, Status: "active", ExpiresAt: now + 3600, RefreshHash: "synthetic"}
			require.NoError(t, db.Create(&session).Error)
			identity := model.AuthSessionIdentity{UserID: root.Id, SessionID: session.SID, UserAuthVersion: 1, SessionVersion: 1}
			license := model.WorkbenchLicense{Name: "context-fixture", CodeHash: strings.Repeat("a", 64), UserID: 7, Version: 1, Status: "enabled"}
			require.NoError(t, db.Create(&license).Error)
			context, err := model.RegisterWorkbenchContext(&license, strings.Repeat("b", 64), "wechat", "Sales WeChat", now)
			require.NoError(t, err)
			assert.Equal(t, 7, context.UserID)
			repeated, err := model.RegisterWorkbenchContext(&license, strings.Repeat("b", 64), "wechat", "Renamed sales", now)
			require.NoError(t, err)
			assert.Equal(t, context.ID, repeated.ID)
			other, err := model.RegisterWorkbenchContext(&license, strings.Repeat("c", 64), "wechat", "Support WeChat", now)
			require.NoError(t, err)
			assert.NotEqual(t, context.ID, other.ID)
			content := model.WorkbenchPackageContent{Name: "Sales consultation", Prompt: "Synthetic enterprise-specific prompt", Documents: []model.WorkbenchDocument{{Name: "manual.md", Text: strings.Repeat("synthetic long text material ", 4000)}}}
			first, err := model.PublishWorkbenchPackage(context.ID, "", 0, content, identity, now)
			require.NoError(t, err)
			assert.Equal(t, 1, first.Revision)
			require.Greater(t, len(first.Payload), 65535, "MySQL must use LongText for materials")
			content.Prompt = "Updated synthetic enterprise prompt"
			second, err := model.PublishWorkbenchPackage(context.ID, first.SeriesID, 1, content, identity, now)
			require.NoError(t, err)
			assert.Equal(t, 2, second.Revision)
			_, err = model.PublishWorkbenchPackage(context.ID, first.SeriesID, 1, content, identity, now)
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "stale editors cannot overwrite a new revision")
			_, err = model.PublishWorkbenchPackage(other.ID, first.SeriesID, 2, content, identity, now)
			assert.ErrorIs(t, err, model.ErrWorkbenchDenied, "a series cannot move to another WeChat")
			rows, err := model.CurrentWorkbenchPackages(context.ID)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, second.ID, rows[0].ID)
			var kept model.WorkbenchPackage
			require.NoError(t, db.First(&kept, first.ID).Error)
			assert.Contains(t, string(kept.Payload), "Synthetic enterprise-specific prompt", "old versions are retained")
			for range 2 {
				require.NoError(t, db.AutoMigrate(&model.WorkbenchContext{}, &model.WorkbenchPackage{}))
			}
			require.NoError(t, db.First(&kept, first.ID).Error)
			bad := content
			bad.Documents = []model.WorkbenchDocument{{Name: "../script.py", Text: "not a supported material"}}
			_, err = bad.Encode()
			assert.Error(t, err)
			bad.Documents = []model.WorkbenchDocument{{Name: "script.exe", Text: "not a supported material"}}
			_, err = bad.Encode()
			assert.Error(t, err)
		})
	}
}

func TestWorkbenchPackagePublishingProofAndDownloadOwnership(t *testing.T) {
	t.Setenv("WORKBENCH_PRODUCT_ONLY", "true")
	t.Setenv("WORKBENCH_LICENSE_SIGNING_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	t.Setenv("WORKBENCH_PUBLIC_ORIGIN", "https://activation.example.test")
	db, _ := setupPhoneAuthRecovery(t)
	identity, credential := manualPhoneOperator(t, db)
	require.NoError(t, db.AutoMigrate(&model.WorkbenchContext{}, &model.WorkbenchPackage{}, &model.WorkbenchLicense{}))
	require.NoError(t, db.AutoMigrate(&model.WorkbenchModuleAccess{}))
	require.NoError(t, db.Create(&model.WorkbenchModuleAccess{UserID: 7, Modules: `["wechat"]`, Revision: 1}).Error)
	context := model.WorkbenchContext{UserID: 7, WechatHash: strings.Repeat("a", 64), Alias: "Synthetic sales", Platform: "wechat"}
	require.NoError(t, db.Create(&context).Error)
	content := model.WorkbenchPackageContent{Name: "Synthetic scene", Prompt: "Only this enterprise and this WeChat", Documents: []model.WorkbenchDocument{{Name: "guide.md", Text: "Synthetic locally received reference material."}}}
	data, err := content.Encode()
	require.NoError(t, err)
	binding := service.WorkbenchPackagePublishContext{ContextID: context.ID, ExpectedRevision: 0, ContentHash: model.WorkbenchDigest(string(data))}
	encoded, err := common.Marshal(binding)
	require.NoError(t, err)
	proof := issueSecurityEnrollmentProof(t, identity, service.VerificationOperation{Scope: service.VerificationScopeWorkbenchPackagePublish, Context: encoded}, service.VerificationMethodPassword)
	app := gin.New()
	app.POST("/api/wechat-service/packages", middleware.RootAuth(), PublishWorkbenchPackage)
	publish := func(value model.WorkbenchPackageContent, proof string) *httptest.ResponseRecorder {
		body, err := common.Marshal(gin.H{"binding": binding, "content": value})
		require.NoError(t, err)
		request := httptest.NewRequest("POST", "https://console.test/api/wechat-service/packages", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+credential)
		request.Header.Set("X-Security-Proof", proof)
		response := httptest.NewRecorder()
		app.ServeHTTP(response, request)
		return response
	}
	assert.Equal(t, 403, publish(content, "").Code)
	altered := content
	altered.Prompt = "Tampered after verification"
	assert.GreaterOrEqual(t, publish(altered, proof).Code, 400)
	response := publish(content, proof)
	require.Equal(t, 200, response.Code)
	assert.Equal(t, 403, publish(content, proof).Code)
	var published struct {
		Data model.WorkbenchPackage `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &published))
	download := func(uid int) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		body, err := common.Marshal(gin.H{"context_id": context.ID, "package_id": published.Data.ID})
		require.NoError(t, err)
		c.Request = httptest.NewRequest("POST", "/download", bytes.NewReader(body))
		c.Request.Header.Set("X-Workbench-Nonce", "synthetic_nonce_download")
		c.Set("workbench_license", &model.WorkbenchLicense{UserID: uid})
		DownloadWorkbenchPackage(c)
		return recorder
	}
	assert.Equal(t, 401, download(8).Code)
	accepted := download(7)
	require.Equal(t, 200, accepted.Code)
	require.NoError(t, db.Model(&model.WorkbenchModuleAccess{}).Where("user_id = ?", 7).Update("modules", "[]").Error)
	assert.Equal(t, http.StatusForbidden, download(7).Code, "revoked platforms cannot download new scene material")
	var envelope struct {
		Data struct {
			Package map[string]string `json:"package"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(accepted.Body.Bytes(), &envelope))
	payload, err := base64.StdEncoding.DecodeString(envelope.Data.Package["payload"])
	require.NoError(t, err)
	sig, err := base64.StdEncoding.DecodeString(envelope.Data.Package["signature"])
	require.NoError(t, err)
	key, err := service.WorkbenchSigningKey()
	require.NoError(t, err)
	assert.True(t, ed25519.Verify(key.Public().(ed25519.PublicKey), payload, sig))
	assert.Contains(t, string(payload), "synthetic_nonce_download")
	assert.Contains(t, string(payload), "local-business-package")
}

func TestWorkbenchBossKnowledgeAccountAndPositionIsolation(t *testing.T) {
	f := newCloudKnowledgeFixture(t)
	scope := model.WorkbenchKnowledgeScope{SubjectType: "account", SubjectID: strings.Repeat("b", 64), SceneID: strings.Repeat("1", 32)}
	request := gin.H{"scope": scope, "query": "岗位", "mode": "keyword"}
	assert.Equal(t, http.StatusForbidden, f.request(t, "boss", "search", request).Code, "commerce grants cannot open recruitment knowledge")
	require.NoError(t, f.db.Model(&model.WorkbenchModuleAccess{}).Where("user_id = ?", f.user.Id).Update("modules", `["wechat","boss"]`).Error)
	assert.Empty(t, cloudKnowledgeData(t, f.request(t, "boss", "subjects", gin.H{}))["items"], "recruitment has no commerce shops")
	spaceID, err := model.WorkbenchKnowledgeSpaceID(f.user.Id, "boss", scope)
	require.NoError(t, err)
	space := model.WorkbenchKnowledgeSpace{ID: spaceID, UserID: f.user.Id, Module: "boss", SubjectType: scope.SubjectType, SubjectID: scope.SubjectID, SceneID: scope.SceneID, Revision: 1}
	require.NoError(t, f.db.Create(&space).Error)
	version := model.WorkbenchKnowledgeVersion{ID: model.WorkbenchDigest(spaceID + "version1"), SpaceID: spaceID, Revision: 1, Status: "ready", EmbeddingModel: "synthetic-embedding", Documents: `[]`}
	require.NoError(t, f.db.Create(&version).Error)
	chunk := model.WorkbenchKnowledgeChunk{ID: model.WorkbenchDigest(spaceID + "chunk1"), VersionID: version.ID, DocumentID: model.WorkbenchDigest("position.md"), Source: "position.md", Text: "岗位工作地点：杭州。", Vector: `[1,0]`}
	require.NoError(t, f.db.Create(&chunk).Error)
	result := cloudKnowledgeData(t, f.request(t, "boss", "search", request))
	assert.Equal(t, true, result["matched"])
	assert.Contains(t, fmt.Sprint(result["excerpts"]), "杭州")
	for _, otherScope := range []model.WorkbenchKnowledgeScope{
		{SubjectType: "account", SubjectID: scope.SubjectID, SceneID: strings.Repeat("2", 32)},
		{SubjectType: "account", SubjectID: strings.Repeat("c", 64), SceneID: scope.SceneID},
	} {
		isolated := cloudKnowledgeData(t, f.request(t, "boss", "search", gin.H{"scope": otherScope, "query": "岗位", "mode": "keyword"}))
		assert.Equal(t, false, isolated["matched"], "other positions and recruitment identities must start empty")
		assert.NotEqual(t, spaceID, isolated["space_id"])
	}
	wechat := cloudKnowledgeData(t, f.request(t, "wechat", "search", request))
	assert.Equal(t, false, wechat["matched"], "the same digest and position cannot share another platform's documents")
	otherUserID, err := model.WorkbenchKnowledgeSpaceID(f.user.Id+1, "boss", scope)
	require.NoError(t, err)
	assert.NotEqual(t, spaceID, otherUserID, "the server-authenticated account owns the namespace")
	for _, invalid := range []model.WorkbenchKnowledgeScope{
		{SubjectType: "shop", SubjectID: scope.SubjectID, SceneID: scope.SceneID},
		{SubjectType: "account", SubjectID: "raw-boss-account", SceneID: scope.SceneID},
		{SubjectType: "account", SubjectID: scope.SubjectID, SceneID: "raw-job-id"},
	} {
		assert.Equal(t, http.StatusBadRequest, f.request(t, "boss", "status", gin.H{"scope": invalid}).Code)
	}
	auth := model.WorkbenchKnowledgeJob{LicenseID: f.license.ID, LicenseVersion: f.license.Version, SessionID: f.session.ID}
	_, _, err = model.AuthorizeWorkbenchKnowledge(auth, space, time.Now().Unix())
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&model.WorkbenchModuleAccess{}).Where("user_id = ?", f.user.Id).Update("modules", `["wechat"]`).Error)
	assert.Equal(t, http.StatusForbidden, f.request(t, "boss", "search", request).Code)
	_, _, err = model.AuthorizeWorkbenchKnowledge(auth, space, time.Now().Unix())
	assert.ErrorIs(t, err, model.ErrWorkbenchModuleDenied, "revocation also stops background embedding/rerank admission")
	var retained model.User
	require.NoError(t, f.db.First(&retained, f.user.Id).Error)
	assert.Equal(t, f.user.Quota, retained.Quota, "keyword retrieval and platform permissions do not alter wallets")
}
