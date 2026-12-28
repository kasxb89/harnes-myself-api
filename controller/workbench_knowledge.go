package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type knowledgeRequest struct {
	Scope            model.WorkbenchKnowledgeScope      `json:"scope"`
	ExpectedRevision int                                `json:"expected_revision"`
	Revision         int                                `json:"revision"`
	RequestID        string                             `json:"request_id"`
	EmbeddingModel   string                             `json:"embedding_model"`
	Documents        []model.WorkbenchKnowledgeDocument `json:"documents"`
	Query            string                             `json:"query"`
	TopK             int                                `json:"top_k"`
	Mode             string                             `json:"mode"`
	RerankEnabled    bool                               `json:"rerank_enabled"`
	RerankModel      string                             `json:"rerank_model"`
}

var knowledgeWorkers = make(chan struct{}, 2)
var knowledgeSpaceLocks sync.Map
var knowledgeCached = struct {
	sync.Mutex
	values map[string][]service.KnowledgePassage
}{values: map[string][]service.KnowledgePassage{}}

func RegisterWorkbenchKnowledgeRoutes(group *gin.RouterGroup) {
	for action, handler := range map[string]gin.HandlerFunc{"subjects": knowledgeSubjects, "status": knowledgeStatus, "sync": knowledgeSync, "search": knowledgeSearch, "rollback": knowledgeRollback} {
		group.POST("/:module/knowledge/"+action, func(c *gin.Context) {
			middleware.WorkbenchLicenseAuth("/modules/"+c.Param("module")+"/knowledge/"+action, false)(c)
		}, func(c *gin.Context) {
			license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
			if !middleware.RequireWorkbenchModule(c, license.UserID, c.Param("module")) {
				return
			}
			if _, ok := c.Get("workbench_account_session"); !ok {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"success": false, "code": "ACCOUNT_REQUIRED"})
				return
			}
			c.Next()
		}, handler)
	}
}

func knowledgeError(c *gin.Context, err error) {
	status, code, message := http.StatusServiceUnavailable, "KNOWLEDGE_UNAVAILABLE", "知识库暂时无法处理，请稍后重试"
	if errors.Is(err, model.ErrKnowledgeConflict) {
		status, code, message = http.StatusConflict, "KNOWLEDGE_CONFLICT", "知识库版本或同步任务已变化，请刷新后再试"
	} else if errors.Is(err, model.ErrWorkbenchDenied) || errors.Is(err, model.ErrWorkbenchModuleDenied) {
		status, code, message = http.StatusBadRequest, "KNOWLEDGE_INVALID", "知识空间或请求参数无效"
	}
	c.AbortWithStatusJSON(status, gin.H{"success": false, "code": code, "message": message})
}

func knowledgeRead(c *gin.Context) (knowledgeRequest, model.WorkbenchKnowledgeSpace, bool) {
	var request knowledgeRequest
	if common.UnmarshalBodyReusable(c, &request) != nil {
		knowledgeError(c, model.ErrWorkbenchDenied)
		return request, model.WorkbenchKnowledgeSpace{}, false
	}
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	id, err := model.WorkbenchKnowledgeSpaceID(license.UserID, c.Param("module"), request.Scope)
	if err != nil {
		knowledgeError(c, err)
		return request, model.WorkbenchKnowledgeSpace{}, false
	}
	space := model.WorkbenchKnowledgeSpace{ID: id, UserID: license.UserID, Module: c.Param("module"), SubjectType: request.Scope.SubjectType, SubjectID: request.Scope.SubjectID, SceneID: request.Scope.SceneID}
	var saved model.WorkbenchKnowledgeSpace
	if err = model.DB.First(&saved, "id = ?", id).Error; err == nil {
		space = saved
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		knowledgeError(c, err)
		return request, space, false
	}
	return request, space, true
}

func knowledgeSubjects(c *gin.Context) {
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	items, err := model.WorkbenchKnowledgeSubjects(license.UserID, c.Param("module"))
	if err != nil {
		knowledgeError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"items": items, "embedding_model": knowledgeDefaultModel()})
}

func knowledgeDefaultModel() string {
	if strings.TrimSpace(os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL")) == "" {
		return ""
	}
	if value := strings.TrimSpace(os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_MODEL")); value != "" {
		return value
	}
	return "bge-small-zh-v1.5-int8"
}

func knowledgeStatusPayload(space model.WorkbenchKnowledgeSpace) (gin.H, error) {
	result := gin.H{"space_id": space.ID, "revision": space.Revision, "content_hash": "", "embedding_model": knowledgeDefaultModel(), "documents": []gin.H{}, "job": nil, "revisions": []gin.H{}}
	if space.Revision > 0 {
		var version model.WorkbenchKnowledgeVersion
		if err := model.DB.Where("space_id = ? AND revision = ? AND status = ?", space.ID, space.Revision, "ready").First(&version).Error; err != nil {
			return nil, err
		}
		var documents []model.WorkbenchKnowledgeDocument
		if err := common.UnmarshalJsonStr(string(version.Documents), &documents); err != nil {
			return nil, err
		}
		var chunks []model.WorkbenchKnowledgeChunk
		if err := model.DB.Select("document_id").Where("version_id = ?", version.ID).Find(&chunks).Error; err != nil {
			return nil, err
		}
		counts := map[string]int{}
		for _, chunk := range chunks {
			counts[chunk.DocumentID]++
		}
		rows := []gin.H{}
		for _, doc := range documents {
			rows = append(rows, gin.H{"id": doc.ID, "name": doc.Name, "text": doc.Text, "sha256": doc.SHA256, "chars": utf8.RuneCountInString(doc.Text), "chunks": counts[doc.ID]})
		}
		result["content_hash"], result["embedding_model"], result["documents"] = version.ContentHash, version.EmbeddingModel, rows
	}
	if space.JobID != "" {
		var job model.WorkbenchKnowledgeJob
		if err := model.DB.First(&job, "id = ?", space.JobID).Error; err != nil {
			return nil, err
		}
		result["job"] = job
	}
	var versions []model.WorkbenchKnowledgeVersion
	if err := model.DB.Select("revision", "content_hash", "embedding_model").Where("space_id = ? AND status = ?", space.ID, "ready").Order("revision DESC").Find(&versions).Error; err != nil {
		return nil, err
	}
	for _, version := range versions {
		result["revisions"] = append(result["revisions"].([]gin.H), gin.H{"revision": version.Revision, "content_hash": version.ContentHash, "embedding_model": version.EmbeddingModel})
	}
	return result, nil
}

func knowledgeStatus(c *gin.Context) {
	_, space, ok := knowledgeRead(c)
	if !ok {
		return
	}
	result, err := knowledgeStatusPayload(space)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

func knowledgeSync(c *gin.Context) {
	request, space, ok := knowledgeRead(c)
	if !ok {
		return
	}
	if request.ExpectedRevision < 0 || len(request.RequestID) < 8 || len(request.RequestID) > 128 || strings.ContainsAny(request.RequestID, "\r\n\x00") {
		knowledgeError(c, model.ErrWorkbenchDenied)
		return
	}
	documents, err := model.NormalizeWorkbenchKnowledgeDocuments(request.Documents)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	request.EmbeddingModel = strings.TrimSpace(request.EmbeddingModel)
	if fixed := knowledgeDefaultModel(); fixed != "" {
		if request.EmbeddingModel == "" {
			request.EmbeddingModel = fixed
		}
		if request.EmbeddingModel != fixed {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"success": false, "code": "KNOWLEDGE_MODEL_CHANGED", "message": "请选择后台向量模型：" + fixed})
			return
		}
	}
	if len(request.EmbeddingModel) > 200 || len(documents) > 0 && request.EmbeddingModel == "" {
		knowledgeError(c, model.ErrWorkbenchDenied)
		return
	}
	encoded, err := common.Marshal(gin.H{"documents": documents, "embedding_model": request.EmbeddingModel, "algorithm": "structure800-bm25-rrf-v1"})
	if err != nil {
		knowledgeError(c, err)
		return
	}
	contentHash := model.WorkbenchDigest(string(encoded))
	fingerprint := model.WorkbenchDigest(fmt.Sprintf("%d\n%s", request.ExpectedRevision, contentHash))
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	session := c.MustGet("workbench_account_session").(*model.WorkbenchSession)
	lock, _ := knowledgeSpaceLocks.LoadOrStore(space.ID, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	job, created, err := model.CreateWorkbenchKnowledgeJob(space, request.ExpectedRevision, request.RequestID, fingerprint, contentHash, request.EmbeddingModel, documents, len(knowledgeSplit(documents, 0)), license, session)
	mutex.Unlock()
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if created {
		go runKnowledgeJob(job.ID)
	}
	common.ApiSuccess(c, gin.H{"space_id": space.ID, "revision": space.Revision, "job_id": job.ID, "job": job})
}

func knowledgeSplit(documents []model.WorkbenchKnowledgeDocument, revision int) []service.KnowledgePassage {
	sources := make([]service.KnowledgeSource, 0, len(documents))
	for _, doc := range documents {
		sources = append(sources, service.KnowledgeSource{ID: doc.ID, Name: doc.Name, Text: doc.Text})
	}
	return service.SplitKnowledgeDocuments(sources, revision)
}

func knowledgeJobActive(job model.WorkbenchKnowledgeJob) bool {
	var count int64
	return model.DB.Model(&model.WorkbenchKnowledgeJob{}).Where("id = ? AND status = ?", job.ID, "running").Count(&count).Error == nil && count == 1
}

func runKnowledgeJob(id string) {
	knowledgeWorkers <- struct{}{}
	defer func() { <-knowledgeWorkers }()
	if result := model.DB.Model(&model.WorkbenchKnowledgeJob{}).Where("id = ? AND status = ?", id, "queued").Updates(map[string]any{"status": "running", "updated_at": time.Now().Unix()}); result.Error != nil || result.RowsAffected != 1 {
		return
	}
	var job model.WorkbenchKnowledgeJob
	var space model.WorkbenchKnowledgeSpace
	var version model.WorkbenchKnowledgeVersion
	fail := func(message string) {
		model.DB.Model(&model.WorkbenchKnowledgeJob{}).Where("id = ? AND status = ?", id, "running").Updates(map[string]any{"status": "failed", "error": message, "updated_at": time.Now().Unix()})
	}
	if model.DB.First(&job, "id = ?", id).Error != nil || model.DB.First(&space, "id = ?", job.SpaceID).Error != nil || model.DB.First(&version, "id = ?", job.VersionID).Error != nil {
		fail("索引任务资料无法读取，旧版本保留")
		return
	}
	var documents []model.WorkbenchKnowledgeDocument
	if common.UnmarshalJsonStr(string(version.Documents), &documents) != nil {
		fail("索引资料格式无效，旧版本保留")
		return
	}
	passages := knowledgeSplit(documents, version.Revision)
	cache := map[string][]float64{}
	if space.Revision > 0 {
		var previous model.WorkbenchKnowledgeVersion
		if model.DB.Where("space_id = ? AND revision = ? AND embedding_model = ? AND status = ?", space.ID, space.Revision, version.EmbeddingModel, "ready").First(&previous).Error == nil {
			if rows, err := knowledgePassages(previous); err == nil {
				for _, row := range rows {
					cache[row.Text] = row.Vector
				}
			}
		}
	}
	for start := 0; start < len(passages); start += 8 {
		if !knowledgeJobActive(job) {
			return
		}
		if _, _, err := model.AuthorizeWorkbenchKnowledge(job, space, time.Now().Unix()); err != nil {
			fail("账户、平台或店铺授权已变化，索引停止")
			return
		}
		end := min(start+8, len(passages))
		texts := []string{}
		missing := []int{}
		for i := start; i < end; i++ {
			if vector, found := cache[passages[i].Text]; found {
				passages[i].Vector = vector
			} else {
				texts = append(texts, passages[i].Text)
				missing = append(missing, i)
			}
		}
		if len(texts) > 0 {
			vectors, err := knowledgeEmbed(context.Background(), job, space, version.EmbeddingModel, texts, "document")
			if err != nil {
				fail("向量化服务未完成，本次未重试；旧版本保留")
				return
			}
			for i, index := range missing {
				passages[index].Vector = vectors[i]
				cache[passages[index].Text] = vectors[i]
			}
		}
		if result := model.DB.Model(&model.WorkbenchKnowledgeJob{}).Where("id = ? AND status = ?", id, "running").Updates(map[string]any{"completed": end, "updated_at": time.Now().Unix()}); result.Error != nil || result.RowsAffected != 1 {
			return
		}
	}
	if _, _, err := model.AuthorizeWorkbenchKnowledge(job, space, time.Now().Unix()); err != nil {
		fail("账户、平台或店铺授权已变化，索引停止")
		return
	}
	chunks := make([]model.WorkbenchKnowledgeChunk, 0, len(passages))
	dimension := 0
	for i, passage := range passages {
		if dimension != 0 && len(passage.Vector) != dimension {
			fail("向量维度不一致，旧版本保留")
			return
		}
		dimension = len(passage.Vector)
		data, err := common.Marshal(passage.Vector)
		if err != nil {
			fail("向量保存未完成，旧版本保留")
			return
		}
		chunks = append(chunks, model.WorkbenchKnowledgeChunk{ID: model.WorkbenchDigest(version.ID + passage.ChunkID), VersionID: version.ID, DocumentID: passage.DocumentID, Source: passage.Source, Ordinal: i, Text: model.LongText(passage.Text), Vector: model.LongText(data)})
	}
	if err := model.CompleteWorkbenchKnowledgeJob(id, chunks); err != nil {
		fail("索引版本已变化或保存失败，旧版本保留")
	}
}

func knowledgePassages(version model.WorkbenchKnowledgeVersion) ([]service.KnowledgePassage, error) {
	knowledgeCached.Lock()
	cached, ok := knowledgeCached.values[version.ID]
	knowledgeCached.Unlock()
	if ok {
		return cached, nil
	}
	var chunks []model.WorkbenchKnowledgeChunk
	if err := model.DB.Where("version_id = ?", version.ID).Order("ordinal").Find(&chunks).Error; err != nil {
		return nil, err
	}
	result := make([]service.KnowledgePassage, 0, len(chunks))
	for _, chunk := range chunks {
		var raw []float64
		if err := common.UnmarshalJsonStr(string(chunk.Vector), &raw); err != nil {
			return nil, err
		}
		vector, err := service.NormalizeKnowledgeVector(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, service.KnowledgePassage{DocumentID: chunk.DocumentID, ChunkID: chunk.ID, Version: version.Revision, Source: chunk.Source, Text: string(chunk.Text), Vector: vector})
	}
	knowledgeCached.Lock()
	if len(knowledgeCached.values) >= 64 {
		for key := range knowledgeCached.values {
			delete(knowledgeCached.values, key)
			break
		}
	}
	knowledgeCached.values[version.ID] = result
	knowledgeCached.Unlock()
	return result, nil
}

func knowledgeSearch(c *gin.Context) {
	started := time.Now()
	request, space, ok := knowledgeRead(c)
	if !ok {
		return
	}
	if request.TopK == 0 {
		request.TopK = 4
	}
	if request.Mode == "" {
		request.Mode = "hybrid"
	}
	request.Query = strings.TrimSpace(request.Query)
	if request.TopK < 1 || request.TopK > 8 || len([]rune(request.Query)) > 4000 || (request.Mode != "hybrid" && request.Mode != "keyword" && request.Mode != "semantic") || request.RerankEnabled && (strings.TrimSpace(request.RerankModel) == "" || len(request.RerankModel) > 200) {
		knowledgeError(c, model.ErrWorkbenchDenied)
		return
	}
	response := func(hits []service.KnowledgeHit) {
		common.ApiSuccess(c, gin.H{"space_id": space.ID, "revision": space.Revision, "elapsed_ms": time.Since(started).Milliseconds(), "matched": len(hits) > 0, "excerpts": hits})
	}
	if space.Revision == 0 || request.Query == "" {
		response([]service.KnowledgeHit{})
		return
	}
	var version model.WorkbenchKnowledgeVersion
	if err := model.DB.Where("space_id = ? AND revision = ? AND status = ?", space.ID, space.Revision, "ready").First(&version).Error; err != nil {
		knowledgeError(c, err)
		return
	}
	passages, err := knowledgePassages(version)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	if len(passages) == 0 {
		response([]service.KnowledgeHit{})
		return
	}
	license := c.MustGet("workbench_license").(*model.WorkbenchLicense)
	session := c.MustGet("workbench_account_session").(*model.WorkbenchSession)
	auth := model.WorkbenchKnowledgeJob{LicenseID: license.ID, LicenseVersion: license.Version, SessionID: session.ID}
	var vector []float64
	if request.Mode != "keyword" {
		vectors, err := knowledgeEmbed(c.Request.Context(), auth, space, version.EmbeddingModel, []string{request.Query}, "query")
		if err != nil {
			knowledgeError(c, err)
			return
		}
		vector = vectors[0]
		if len(vector) != len(passages[0].Vector) {
			knowledgeError(c, fmt.Errorf("embedding dimensions changed"))
			return
		}
	}
	limit := request.TopK
	if request.RerankEnabled {
		limit = 20
	}
	hits := service.SearchKnowledge(passages, request.Query, vector, request.Mode, limit)
	if request.RerankEnabled && len(hits) > 0 {
		hits, err = knowledgeRerank(c.Request.Context(), auth, space, request.Query, request.RerankModel, hits, request.TopK)
		if err != nil {
			knowledgeError(c, err)
			return
		}
	}
	if len(hits) > request.TopK {
		hits = hits[:request.TopK]
	}
	if _, _, err := model.AuthorizeWorkbenchKnowledge(auth, space, time.Now().Unix()); err != nil {
		knowledgeError(c, err)
		return
	}
	response(hits)
}

func knowledgeRollback(c *gin.Context) {
	request, space, ok := knowledgeRead(c)
	if !ok {
		return
	}
	if request.Revision < 1 || request.ExpectedRevision < 1 {
		knowledgeError(c, model.ErrWorkbenchDenied)
		return
	}
	if err := model.RollbackWorkbenchKnowledge(space.ID, request.ExpectedRevision, request.Revision); err != nil {
		knowledgeError(c, err)
		return
	}
	space.Revision = request.Revision
	result, err := knowledgeStatusPayload(space)
	if err != nil {
		knowledgeError(c, err)
		return
	}
	common.ApiSuccess(c, result)
}

func knowledgeEmbed(ctx context.Context, auth model.WorkbenchKnowledgeJob, space model.WorkbenchKnowledgeSpace, embeddingModel string, texts []string, purpose string) ([][]float64, error) {
	if _, _, err := model.AuthorizeWorkbenchKnowledge(auth, space, time.Now().Unix()); err != nil {
		return nil, err
	}
	var payload []byte
	var err error
	if endpoint := strings.TrimSpace(os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_URL")); endpoint != "" {
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil || parsed.Scheme != "http" || parsed.User != nil || !net.ParseIP(parsed.Hostname()).IsLoopback() || parsed.RawQuery != "" || parsed.Fragment != "" || embeddingModel != knowledgeDefaultModel() {
			return nil, fmt.Errorf("server embedding configuration invalid")
		}
		secret := os.Getenv("WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN")
		if secret == "" {
			return nil, fmt.Errorf("server embedding credential missing")
		}
		body, marshalErr := common.Marshal(gin.H{"model": embeddingModel, "input": texts, "purpose": purpose})
		if marshalErr != nil {
			return nil, marshalErr
		}
		req, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if requestErr != nil {
			return nil, requestErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		client := http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, requestErr := client.Do(req)
		if requestErr != nil {
			return nil, fmt.Errorf("server embedding unavailable")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("server embedding failed")
		}
		payload, err = io.ReadAll(io.LimitReader(res.Body, 8<<20))
	} else {
		payload, err = knowledgeRelay(ctx, auth, space, "embeddings", gin.H{"model": embeddingModel, "input": texts})
	}
	if err != nil {
		return nil, err
	}
	var result struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if common.Unmarshal(payload, &result) != nil || len(result.Data) != len(texts) {
		return nil, fmt.Errorf("embedding response incomplete")
	}
	vectors := make([][]float64, len(texts))
	dimension := 0
	for _, row := range result.Data {
		if row.Index == nil || *row.Index < 0 || *row.Index >= len(texts) || vectors[*row.Index] != nil {
			return nil, fmt.Errorf("embedding response indices invalid")
		}
		value, err := service.NormalizeKnowledgeVector(row.Embedding)
		if err != nil {
			return nil, err
		}
		if dimension != 0 && len(value) != dimension {
			return nil, fmt.Errorf("embedding response dimensions invalid")
		}
		dimension = len(value)
		vectors[*row.Index] = value
	}
	return vectors, nil
}
