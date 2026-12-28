package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestXiaoshuChatForwardsToRelayAndMapsReply(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}))

	user := model.User{Username: "chat-user", Password: "x", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AffCode: "chat-aff"}
	require.NoError(t, db.Create(&user).Error)

	var captured struct {
		path    string
		headers http.Header
		body    map[string]any
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.path = r.URL.Path
		captured.headers = r.Header.Clone()
		require.NoError(t, json.NewDecoder(r.Body).Decode(&captured.body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"您好，已经发货了。"}}]}`))
	}))
	t.Cleanup(relay.Close)
	t.Setenv("XIAOSHU_RELAY_URL", relay.URL+"/xiaoshu-relay/v1/chat/completions")

	engine := gin.New()
	engine.POST("/admin/:platform/chat", func(c *gin.Context) {
		c.Set("xiaoshu_user_id", user.Id)
		c.Request.Header.Set("token", "session-token-for-sign")
		XiaoshuChat(c)
	})
	payload := map[string]any{
		"shopAccountId": "shop-1",
		"message":       map[string]any{"content": "我的货发了吗"},
		"historyList": []map[string]any{
			{"content": "你好", "senderRole": "1"},
			{"content": "您好，请稍等", "senderRole": "2"},
		},
	}
	body, _ := json.Marshal(payload)
	request := httptest.NewRequest(http.MethodPost, "/admin/dd/chat", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		ReplyList []struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		} `json:"replyList"`
		NeedHuman  bool `json:"needHuman"`
		AutoSend   bool `json:"autoSend"`
		Confidence int  `json:"confidence"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.False(t, response.NeedHuman)
	require.True(t, response.AutoSend)
	require.Equal(t, 1, response.Confidence)
	require.Len(t, response.ReplyList, 1)
	require.Equal(t, "text", response.ReplyList[0].Type)
	require.Equal(t, "您好，已经发货了。", response.ReplyList[0].Content)

	require.Equal(t, "/xiaoshu-relay/v1/chat/completions", captured.path)
	require.Equal(t, "douyin", captured.headers.Get("X-Xiaoshu-Channel"))
	require.Equal(t, "ecommerce", captured.headers.Get("X-Xiaoshu-Product"))
	require.Equal(t, "shop-1", captured.headers.Get("X-Xiaoshu-Shop"))
	require.NotEmpty(t, captured.headers.Get("Authorization"))
	require.NotEmpty(t, captured.headers.Get("sign"))
	require.Equal(t, "deepseek-v4-pro-none", captured.body["model"])
	messages, ok := captured.body["messages"].([]any)
	require.True(t, ok)
	require.GreaterOrEqual(t, len(messages), 4)
	roles := make([]string, 0, len(messages))
	for _, raw := range messages {
		item := raw.(map[string]any)
		roles = append(roles, item["role"].(string))
	}
	require.Equal(t, []string{"system", "user", "assistant", "user"}, roles)
	last := messages[len(messages)-1].(map[string]any)
	require.Equal(t, "我的货发了吗", last["content"])
}

func TestXiaoshuChatTransfersToHumanWhenModelSaysSo(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}))
	user := model.User{Username: "chat-human", Password: "x", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AffCode: "chat-aff-2"}
	require.NoError(t, db.Create(&user).Error)

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"转人工"}}]}`))
	}))
	t.Cleanup(relay.Close)
	t.Setenv("XIAOSHU_RELAY_URL", relay.URL+"/xiaoshu-relay/v1/chat/completions")

	engine := gin.New()
	engine.POST("/admin/:platform/chat", func(c *gin.Context) {
		c.Set("xiaoshu_user_id", user.Id)
		XiaoshuChat(c)
	})
	body, _ := json.Marshal(map[string]any{"message": map[string]any{"content": "我要投诉"}})
	request := httptest.NewRequest(http.MethodPost, "/admin/wx/chat", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		ReplyList []any `json:"replyList"`
		NeedHuman bool  `json:"needHuman"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.NeedHuman)
	require.Empty(t, response.ReplyList)
}

func TestXiaoshuHandoffIssuesSessionForWorkbenchAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.XiaoshuSession{}))
	phone := "+8613700000009"
	user := model.User{Username: "handoff-user", Password: "x", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AffCode: "handoff-aff", PhoneE164: &phone}
	require.NoError(t, db.Create(&user).Error)

	engine := gin.New()
	engine.POST("/api/wechat-service/account/xiaoshu-session", func(c *gin.Context) {
		c.Set("workbench_account", model.AuthSessionIdentity{UserID: user.Id})
		XiaoshuHandoff(c)
	})
	request := httptest.NewRequest(http.MethodPost, "/api/wechat-service/account/xiaoshu-session", nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		Success bool `json:"success"`
		Data    struct {
			Token        string `json:"token"`
			RefreshToken string `json:"refreshToken"`
			LoginUserVo  struct {
				User struct {
					Id int `json:"id"`
				} `json:"user"`
			} `json:"loginUserVo"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, response.Success)
	require.Len(t, response.Data.Token, 64)
	require.Len(t, response.Data.RefreshToken, 64)
	require.Equal(t, user.Id, response.Data.LoginUserVo.User.Id)

	_, err = model.LookupXiaoshuSession(response.Data.Token)
	require.NoError(t, err)
}
