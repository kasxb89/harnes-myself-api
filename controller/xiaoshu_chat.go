package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// XiaoshuChat is the kfbot-compatible AI reply entry. It forwards the buyer
// message and history to the gateway's own relay route, which selects the
// DeepSeek channel, bills the account and records X-Xiaoshu-* attribution.
func XiaoshuChat(c *gin.Context) {
	xiaoshuChat(c, c.Param("platform"))
}

// XiaoshuChatPigeon serves the Douyin (飞鸽) msgList contract.
func XiaoshuChatPigeon(c *gin.Context) {
	xiaoshuChat(c, "pigeon")
}

type xiaoshuChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

var xiaoshuChannelByPlatform = map[string]string{
	"dd":        "douyin",
	"pigeon":    "douyin",
	"qn":        "qn",
	"wx":        "wx",
	"ks":        "ks",
	"xhs":       "xhs",
	"pdd":       "pdd",
	"jd":        "jd",
	"ali1688":   "ali1688",
	"wechat":    "wechat",
	"wecom":     "wecom",
	"ecommerce": "douyin",
}

func xiaoshuText(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func xiaoshuTrim(value string, limit int) string {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit])
}

func xiaoshuIsBuyer(item map[string]any) bool {
	if role := xiaoshuText(item["senderRole"]); role != "" {
		return role == "1"
	}
	if fromMe, ok := item["isFromMe"].(bool); ok {
		return !fromMe
	}
	return true
}

// xiaoshuQuestion picks the latest buyer message from the platform payloads.
func xiaoshuQuestion(body map[string]any) string {
	if message, ok := body["message"].(map[string]any); ok {
		if text := xiaoshuText(message["content"]); text != "" {
			return text
		}
	}
	if list, ok := body["msgList"].([]any); ok {
		for index := len(list) - 1; index >= 0; index-- {
			item, _ := list[index].(map[string]any)
			if item == nil || !xiaoshuIsBuyer(item) {
				continue
			}
			if text := xiaoshuText(item["content"]); text != "" {
				return text
			}
		}
	}
	if list, ok := body["historyList"].([]any); ok {
		for index := len(list) - 1; index >= 0; index-- {
			item, _ := list[index].(map[string]any)
			if item == nil {
				continue
			}
			if text := xiaoshuText(item["content"]); text != "" {
				return text
			}
		}
	}
	return xiaoshuText(body["content"])
}

func xiaoshuHistory(body map[string]any) []xiaoshuChatMessage {
	list, _ := body["historyList"].([]any)
	if len(list) == 0 {
		list, _ = body["msgList"].([]any)
	}
	messages := make([]xiaoshuChatMessage, 0, len(list))
	for _, raw := range list {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		text := xiaoshuText(item["content"])
		if text == "" {
			continue
		}
		role := "user"
		if !xiaoshuIsBuyer(item) {
			role = "assistant"
		}
		messages = append(messages, xiaoshuChatMessage{Role: role, Content: xiaoshuTrim(text, 2000)})
	}
	if len(messages) > 20 {
		messages = messages[len(messages)-20:]
	}
	return messages
}

func xiaoshuShop(body map[string]any) string {
	raw := xiaoshuText(body["shopAccountId"])
	if raw == "" {
		raw = xiaoshuText(body["shopId"])
	}
	if len(raw) > 128 {
		return ""
	}
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':':
		default:
			return ""
		}
	}
	return raw
}

func xiaoshuRelayURL() string {
	if custom := strings.TrimSpace(os.Getenv("XIAOSHU_RELAY_URL")); custom != "" {
		return custom
	}
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "3000"
	}
	return "http://127.0.0.1:" + port + "/xiaoshu-relay/v1/chat/completions"
}

func xiaoshuChatModel() string {
	if custom := strings.TrimSpace(os.Getenv("XIAOSHU_CHAT_MODEL")); custom != "" {
		return custom
	}
	return "deepseek-v4-pro-none"
}

func xiaoshuSystemPrompt() string {
	if custom := strings.TrimSpace(os.Getenv("XIAOSHU_SYSTEM_PROMPT")); custom != "" {
		return custom
	}
	return "你是电商店铺的 AI 客服，用简体中文简洁、礼貌地回复买家。只依据本会话中明确出现的信息回答，不要编造订单、物流、金额或承诺；信息不足时先询问，无法确认时引导买家等待人工客服。"
}

func xiaoshuCallRelay(c *gin.Context, userId int, messages []xiaoshuChatMessage, channel, shop string) (string, error) {
	relayKey, err := model.EnsureXiaoshuRelayToken(userId)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(gin.H{
		"model":       xiaoshuChatModel(),
		"messages":    messages,
		"stream":      false,
		"max_tokens":  800,
		"temperature": 0.3,
	})
	if err != nil {
		return "", err
	}
	timestamp := fmt.Sprintf("%d", time.Now().UnixMilli())
	sessionToken := c.GetHeader("token")
	sign := middleware.XiaoshuSign(sessionToken, timestamp, "/xiaoshu-relay/v1/chat/completions", "")
	request, err := http.NewRequest(http.MethodPost, xiaoshuRelayURL(), bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+relayKey)
	request.Header.Set("token", sessionToken)
	request.Header.Set("timestamp", timestamp)
	request.Header.Set("sign", sign)
	request.Header.Set("X-Xiaoshu-Product", "ecommerce")
	if channel != "" {
		request.Header.Set("X-Xiaoshu-Channel", channel)
	}
	if shop != "" {
		request.Header.Set("X-Xiaoshu-Shop", shop)
	}
	client := &http.Client{Timeout: 120 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("relay status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("empty relay response")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

func xiaoshuChat(c *gin.Context, platform string) {
	userId := c.GetInt("xiaoshu_user_id")
	if userId <= 0 {
		xiaoshuAuthError(c, http.StatusUnauthorized, "登录已失效，请重新登录")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "请求内容无效")
		return
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "请求内容无效")
		return
	}
	question := xiaoshuTrim(xiaoshuQuestion(body), 4000)
	if question == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "缺少买家消息")
		return
	}
	messages := make([]xiaoshuChatMessage, 0, 22)
	messages = append(messages, xiaoshuChatMessage{Role: "system", Content: xiaoshuSystemPrompt()})
	messages = append(messages, xiaoshuHistory(body)...)
	messages = append(messages, xiaoshuChatMessage{Role: "user", Content: question})

	channel := xiaoshuChannelByPlatform[platform]
	reply, err := xiaoshuCallRelay(c, userId, messages, channel, xiaoshuShop(body))
	if err != nil {
		xiaoshuAuthError(c, http.StatusBadGateway, "AI 服务暂时不可用，请稍后重试")
		return
	}
	needHuman := reply == "转人工"
	replies := make([]gin.H, 0, 1)
	if reply != "" && !needHuman {
		replies = append(replies, gin.H{"type": "text", "content": reply})
	}
	c.JSON(http.StatusOK, gin.H{
		"replyList":                   replies,
		"needHuman":                   needHuman,
		"needHumanReason":             "",
		"confidence":                  1,
		"autoSend":                    true,
		"sendAfterManualReplyEnabled": false,
		"fontColor":                   "",
		"intent":                      "",
		"replyReason":                 "",
		"replyObservation":            gin.H{},
		"replyRecordId":               0,
	})
}
