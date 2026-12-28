package controller

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func XiaoshuOk(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func XiaoshuEmptyObject(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{})
}

func XiaoshuNull(c *gin.Context) {
	c.JSON(http.StatusOK, nil)
}

func XiaoshuTicketAction(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"ok": true, "status": "UNKNOWN"})
}

func XiaoshuTicketTodoCount(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"count": 0, "todoCount": 0})
}

func XiaoshuTicketCreate(c *gin.Context) {
	company := XiaoshuCompany(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil || len(raw) == 0 {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	title := xiaoshuText(body["title"])
	if title == "" {
		title = xiaoshuText(body["operationCode"])
	}
	if title == "" {
		title = xiaoshuText(body["ticketTitle"])
	}
	buffer := make([]byte, 4)
	_, _ = rand.Read(buffer)
	ticketNo := fmt.Sprintf("XT%d%s", time.Now().Unix(), hex.EncodeToString(buffer))
	ticket, err := model.CreateXiaoshuTicket(company, ticketNo, title, string(raw))
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "创建失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"id": ticket.Id, "ticketId": ticket.Id, "ticketNo": ticket.TicketNo,
		"status": ticket.Status, "title": ticket.Title,
		"createdAt": ticket.CreatedAt, "updatedAt": ticket.UpdatedAt,
	})
}

func xiaoshuPageParams(c *gin.Context) (int, int) {
	page, pageSize := 1, 20
	if value, err := strconv.Atoi(c.Query("p")); err == nil && value > 0 {
		page = value
	} else if value, err := strconv.Atoi(c.Query("currentPage")); err == nil && value > 0 {
		page = value
	}
	if value, err := strconv.Atoi(c.Query("page_size")); err == nil && value > 0 {
		pageSize = value
	} else if value, err := strconv.Atoi(c.Query("pageSize")); err == nil && value > 0 {
		pageSize = value
	}
	return page, pageSize
}

func XiaoshuTicketQuery(c *gin.Context) {
	company := XiaoshuCompany(c)
	page, pageSize := xiaoshuPageParams(c)
	tickets, total, err := model.ListXiaoshuTickets(company, page, pageSize)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "查询失败，请稍后重试")
		return
	}
	items := make([]gin.H, 0, len(tickets))
	for _, ticket := range tickets {
		items = append(items, gin.H{
			"id": ticket.Id, "ticketId": ticket.Id, "ticketNo": ticket.TicketNo,
			"status": ticket.Status, "title": ticket.Title,
			"createdAt": ticket.CreatedAt, "updatedAt": ticket.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"list": items, "total": total, "currentPage": page, "pageSize": pageSize})
}

// XiaoshuEmptyList is the shared empty page envelope for list endpoints that
// have no local data yet.
func XiaoshuEmptyList(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"list": []any{}, "total": 0, "currentPage": 1, "pageSize": 0})
}
