package controller

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// This dispatcher has no listener and accepts no client-selected URL or token.
// It uses the normal gateway authentication, routing and billing pipeline.
func knowledgeRelay(ctx context.Context, auth model.WorkbenchKnowledgeJob, space model.WorkbenchKnowledgeSpace, endpoint string, body gin.H) ([]byte, error) {
	license, token, err := model.AuthorizeWorkbenchKnowledge(auth, space, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	format := relaytypes.RelayFormat(relaytypes.RelayFormatEmbedding)
	if endpoint == "rerank" {
		format = relaytypes.RelayFormatRerank
	} else if endpoint != "embeddings" {
		return nil, fmt.Errorf("unsupported knowledge relay")
	}
	encoded, err := common.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/"+endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.RemoteAddr = "127.0.0.1:0"
	request.RequestURI = "/v1/" + endpoint
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token.Key)
	model.SetWorkbenchAttributionHeaders(request.Header, space.Module)
	if space.SubjectType == "shop" {
		request.Header.Set(model.XiaoshuShopHeader, space.SubjectID)
	}
	engine := gin.New()
	engine.Use(gin.Recovery())
	engine.POST("/v1/"+endpoint, func(c *gin.Context) {
		c.Set("workbench_license", license)
		c.Set(common.RequestIdKey, common.GetUUID())
		c.Next()
	}, middleware.TokenAuth(), middleware.ModelRequestRateLimit(), middleware.Distribute(), func(c *gin.Context) {
		service.GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: c.GetInt("channel_id"), Source: dto.PinSourceOriginTask, Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySingleAttempt})
		Relay(c, format)
	})
	response := &knowledgeResponse{header: http.Header{}}
	engine.ServeHTTP(response, request)
	if response.status != http.StatusOK || response.overflow {
		return nil, fmt.Errorf("knowledge model service did not complete")
	}
	return response.body.Bytes(), nil
}

type knowledgeResponse struct {
	header   http.Header
	body     bytes.Buffer
	status   int
	overflow bool
}

func (w *knowledgeResponse) Header() http.Header { return w.header }
func (w *knowledgeResponse) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
}
func (w *knowledgeResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *knowledgeResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.body.Len()+len(data) > 8<<20 {
		w.overflow = true
		return 0, fmt.Errorf("knowledge response too large")
	}
	return w.body.Write(data)
}

func knowledgeRerank(ctx context.Context, auth model.WorkbenchKnowledgeJob, space model.WorkbenchKnowledgeSpace, query, rerankModel string, hits []service.KnowledgeHit, topK int) ([]service.KnowledgeHit, error) {
	documents := make([]string, len(hits))
	for i, hit := range hits {
		documents[i] = hit.Text
	}
	payload, err := knowledgeRelay(ctx, auth, space, "rerank", gin.H{"model": rerankModel, "query": query, "documents": documents, "top_n": min(topK, len(hits))})
	if err != nil {
		return nil, err
	}
	var response struct {
		Results []struct {
			Index *int     `json:"index"`
			Score *float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if common.Unmarshal(payload, &response) != nil || len(response.Results) < min(topK, len(hits)) || len(response.Results) > len(hits) {
		return nil, fmt.Errorf("rerank response incomplete")
	}
	seen := map[int]bool{}
	for _, row := range response.Results {
		if row.Index == nil || row.Score == nil || *row.Index < 0 || *row.Index >= len(hits) || seen[*row.Index] || math.IsNaN(*row.Score) || math.IsInf(*row.Score, 0) || *row.Score < 0 || *row.Score > 1 {
			return nil, fmt.Errorf("rerank response invalid")
		}
		seen[*row.Index] = true
	}
	sort.SliceStable(response.Results, func(i, j int) bool { return *response.Results[i].Score > *response.Results[j].Score })
	result := []service.KnowledgeHit{}
	for _, row := range response.Results[:min(topK, len(response.Results))] {
		hit := hits[*row.Index]
		hit.Score = *row.Score
		result = append(result, hit)
	}
	return result, nil
}
