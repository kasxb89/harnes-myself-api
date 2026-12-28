package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func setupXiaoshuBusiness(t *testing.T) (*gin.Engine, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var dialect gorm.Dialector = sqlite.Open(":memory:")
	switch os.Getenv("XIAOSHU_TEST_DIALECT") {
	case "mysql":
		dialect = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
	case "postgres":
		dialect = postgres.Open(os.Getenv("TEST_POSTGRES_DSN"))
	}
	db, err := gorm.Open(dialect, &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	originalType := common.MainDatabaseType()
	model.DB = db
	common.SetMainDatabaseType(common.DatabaseType(db.Dialector.Name()))
	t.Cleanup(func() { model.DB = original; common.SetMainDatabaseType(originalType) })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.XiaoshuDocument{},
		&model.XiaoshuUpload{}, &model.XiaoshuBlacklist{}))
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.XiaoshuDocument{},
		&model.XiaoshuUpload{}, &model.XiaoshuBlacklist{}))
	digest := sha256.Sum256([]byte(t.Name()))
	name := fmt.Sprintf("biz-%x", digest[:6])
	user := model.User{Username: name, Password: "x", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AffCode: name}
	require.NoError(t, db.Create(&user).Error)

	engine := gin.New()
	scoped := func(handler gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set("xiaoshu_user_id", user.Id)
			handler(c)
		}
	}
	engine.POST("/admin/ddShop/batchSave", scoped(XiaoshuBatchSave))
	engine.GET("/admin/company/getCompanyById", scoped(XiaoshuGetCompany))
	engine.POST("/admin/shop/queryShopList", scoped(XiaoshuQueryShops))
	engine.POST("/admin/shopAccount/queryAccountList", scoped(XiaoshuQueryAccounts))
	engine.POST("/admin/shopAccount/autoLinkPlatformIdentity", scoped(XiaoshuAutoLinkPlatformIdentity))
	engine.POST("/admin/unattended/user-config", scoped(XiaoshuUnattendedConfig))
	engine.POST("/admin/unattended/user-config/save", scoped(XiaoshuUnattendedConfig))
	engine.POST("/admin/unattended/claim", scoped(XiaoshuUnattendedClaim))
	engine.POST("/admin/unattended/result", scoped(XiaoshuUnattendedResult))
	engine.POST("/admin/unattended/reconcile", scoped(XiaoshuUnattendedClaim))
	engine.POST("/admin/blacklist/add", scoped(XiaoshuBlacklistAdd))
	engine.DELETE("/admin/blacklist/removeByKey", scoped(XiaoshuBlacklistRemove))
	engine.POST("/admin/image/uploadImage", scoped(XiaoshuUpload))
	engine.GET("/xiaoshu-uploads/:name", XiaoshuServeUpload)
	return engine, user.Id
}

func TestXiaoshuCompanyUsesOnlyTheAuthenticatedAccount(t *testing.T) {
	engine, company := setupXiaoshuBusiness(t)
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", company).Update("display_name", "合成公司工作空间").Error)
	otherName := fmt.Sprintf("co-%d", time.Now().UnixNano())
	other := model.User{Username: otherName, Password: "private-value", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: otherName}
	require.NoError(t, model.DB.Create(&other).Error)
	request := func(query string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/company/getCompanyById"+query, nil))
		return response
	}
	for _, query := range []string{"", fmt.Sprintf("?companyId=%d", company), fmt.Sprintf("?userId=%d", other.Id)} {
		response := request(query)
		require.Equal(t, http.StatusOK, response.Code)
		var data map[string]any
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &data))
		require.Len(t, data, 3)
		require.EqualValues(t, company, data["id"])
		require.Equal(t, "合成公司工作空间", data["name"])
		require.EqualValues(t, 0, data["canceled"])
	}
	for _, query := range []string{fmt.Sprintf("?companyId=%d", other.Id), "?companyId=invalid", "?companyId=0"} {
		response := request(query)
		require.Equal(t, http.StatusForbidden, response.Code)
		require.NotContains(t, response.Body.String(), other.Username)
	}
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", company).Update("status", common.UserStatusDisabled).Error)
	require.Equal(t, http.StatusForbidden, request("").Code)
}

func TestXiaoshuCompanyDoesNotExposeGeneratedUsername(t *testing.T) {
	engine, company := setupXiaoshuBusiness(t)
	phone := "+8613900000023"
	require.NoError(t, model.DB.Model(&model.User{}).Where("id = ?", company).Updates(map[string]any{"username": "ys8613900000023", "phone_e164": phone, "display_name": ""}).Error)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/admin/company/getCompanyById", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var data map[string]any
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &data))
	require.Equal(t, "13900000023", data["name"])
	require.NotContains(t, response.Body.String(), "ys8613900000023")
}

func TestXiaoshuUnattendedClaimAndDeliveryReceipts(t *testing.T) {
	engine, company := setupXiaoshuBusiness(t)
	post := func(path string, value any, expected int) map[string]any {
		data, err := common.Marshal(value)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data)))
		require.Equal(t, expected, recorder.Code, recorder.Body.String())
		var result map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &result))
		return result
	}
	base := "/admin/unattended/"
	require.Equal(t, false, post(base+"user-config", nil, 200)["enabled"])
	post("/admin/shopAccount/autoLinkPlatformIdentity", gin.H{"platformId": 5, "platformShopId": "synthetic-shop",
		"shopName": "合成店铺", "platformAccountId": "synthetic-agent", "accountName": "合成客服"}, 200)
	var account, shop model.XiaoshuDocument
	require.NoError(t, model.DB.Where("company_id = ? AND kind = ?", company, "account").First(&account).Error)
	require.NoError(t, model.DB.Where("company_id = ? AND kind = ?", company, "shop:xhs").First(&shop).Error)
	config := xiaoshuUnattendedConfig{Enabled: true, WaitSeconds: 5, MessageText: "稍等，我帮您确认一下。", ScopeMode: "SELECTED", SelectedShopIDs: []int{shop.Id, shop.Id}}
	saved := post(base+"user-config/save", config, 200)
	require.Len(t, saved["selectedShopIds"], 1)
	require.Equal(t, saved, post(base+"user-config", nil, 200))
	turn := xiaoshuUnattendedTurn{TaskID: "synthetic-task", ShopID: shop.Id, ShopAccountID: account.Id,
		BuyerID: "synthetic-buyer", ConversationID: "synthetic-room", BuyerMessageID: "synthetic-message", FirstBuyerAt: time.Now().UnixMilli()}
	require.Equal(t, "EARLY", post(base+"claim", turn, 200)["status"])
	turn.FirstBuyerAt -= 6000
	claimed := post(base+"claim", turn, 200)
	require.Equal(t, true, claimed["allowed"])
	require.Equal(t, config.MessageText, claimed["content"])
	require.Len(t, claimed["token"], 64)
	turn.TaskID = "different-task-same-message"
	require.Equal(t, false, post(base+"claim", turn, 200)["allowed"])
	result := gin.H{"recordId": claimed["recordId"], "token": strings.Repeat("0", 64), "status": "SENT", "sentAt": time.Now().UnixMilli(),
		"evidenceType": "PLATFORM_MESSAGE_ID", "evidenceRef": "synthetic-receipt", "platformMessageId": "synthetic-receipt"}
	post(base+"result", result, 404)
	result["token"] = claimed["token"]
	result["evidenceType"] = ""
	post(base+"result", result, 400)
	result["evidenceType"] = "PLATFORM_MESSAGE_ID"
	confirmed := post(base+"result", result, 200)
	require.Equal(t, "SENT", confirmed["status"])
	require.Positive(t, confirmed["replyRecordId"])
	require.Equal(t, confirmed, post(base+"result", result, 200))
	result["status"] = "FAILED"
	require.Equal(t, confirmed, post(base+"result", result, 200))
	require.Equal(t, "SENT", post(base+"claim", turn, 200)["status"])
	// Explicitly disabling affects future claims; it does not discard a real
	// offline delivery receipt being reconciled afterwards.
	config.Enabled = false
	post(base+"user-config/save", config, 200)
	turn.BuyerMessageID = "new-offline-message"
	require.Equal(t, "DISABLED", post(base+"claim", turn, 200)["status"])
	turn.Status, turn.SentAt, turn.Content = "UNKNOWN", time.Now().UnixMilli(), "合成离线话术"
	offline := post(base+"reconcile", turn, 200)
	require.Equal(t, "UNKNOWN", offline["status"])
	require.Equal(t, offline, post(base+"reconcile", turn, 200))
	// A receipt can never be looked up through another authenticated tenant.
	other := model.User{Username: "unattended-other", Password: "x", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AffCode: "unattended-other"}
	require.NoError(t, model.DB.Create(&other).Error)
	engine.POST("/other/result", func(c *gin.Context) { c.Set("xiaoshu_user_id", other.Id); XiaoshuUnattendedResult(c) })
	post("/other/result", result, 404)
}

func TestXiaoshuUnattendedConcurrentClaimAndShopScope(t *testing.T) {
	engine, company := setupXiaoshuBusiness(t)
	sqlDB, err := model.DB.DB()
	require.NoError(t, err)
	if model.DB.Dialector.Name() == "sqlite" {
		sqlDB.SetMaxOpenConns(1)
	}
	require.NoError(t, model.SaveXiaoshuDocument(company, "shop:xhs", "concurrent-shop", `{"id":"concurrent-shop","name":"合成店铺"}`))
	require.NoError(t, model.SaveXiaoshuDocument(company, "account", "concurrent-account", `{"platformId":5,"platformShopId":"concurrent-shop"}`))
	var shop, account model.XiaoshuDocument
	require.NoError(t, model.DB.Where("company_id = ? AND kind = ?", company, "shop:xhs").First(&shop).Error)
	require.NoError(t, model.DB.Where("company_id = ? AND kind = ?", company, "account").First(&account).Error)
	config := xiaoshuUnattendedConfig{Enabled: true, WaitSeconds: 5, MessageText: "合成话术", ScopeMode: "ALL", SelectedShopIDs: []int{}}
	encoded, err := common.Marshal(config)
	require.NoError(t, err)
	require.NoError(t, model.SaveXiaoshuDocument(company, "unattended-config", "user", string(encoded)))
	turn := xiaoshuUnattendedTurn{TaskID: "synthetic-concurrent", ShopID: shop.Id, ShopAccountID: account.Id,
		BuyerID: "buyer", ConversationID: "room", BuyerMessageID: "message", FirstBuyerAt: time.Now().UnixMilli() - 6000}
	encoded, err = common.Marshal(turn)
	require.NoError(t, err)
	var work sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 6)
	for range 6 {
		work.Go(func() {
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/admin/unattended/claim", bytes.NewReader(encoded)))
			results <- recorder
		})
	}
	work.Wait()
	close(results)
	allowed := 0
	for recorder := range results {
		require.Equal(t, 200, recorder.Code, recorder.Body.String())
		var result map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &result))
		if result["allowed"] == true {
			allowed++
		}
	}
	require.Equal(t, 1, allowed)
	var count int64
	require.NoError(t, model.DB.Model(&model.XiaoshuDocument{}).Where("company_id = ? AND kind = ?", company, "unattended-record").Count(&count).Error)
	require.EqualValues(t, 1, count)
	config.ScopeMode, config.SelectedShopIDs = "SELECTED", []int{shop.Id + 100}
	encoded, err = common.Marshal(config)
	require.NoError(t, err)
	require.NoError(t, model.SaveXiaoshuDocument(company, "unattended-config", "user", string(encoded)))
	turn.BuyerMessageID = "excluded-message"
	encoded, err = common.Marshal(turn)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/admin/unattended/claim", bytes.NewReader(encoded)))
	require.Contains(t, recorder.Body.String(), `"status":"DISABLED"`)
}

func TestXiaoshuUnattendedOvernightPeriod(t *testing.T) {
	config := xiaoshuUnattendedConfig{Enabled: true, ActivePeriod: &xiaoshuUnattendedPeriod{Start: "22:00", End: "08:00"}}
	for _, sample := range []struct {
		clock     string
		effective bool
	}{{"23:59", true}, {"00:00", true}, {"07:59", true}, {"08:00", false}, {"21:59", false}, {"22:00", true}} {
		value, err := time.ParseInLocation("2006-01-02 15:04", "2026-11-12 "+sample.clock, time.FixedZone("Beijing", 8*60*60))
		require.NoError(t, err)
		require.Equal(t, sample.effective, config.effective(value.UnixMilli()), sample.clock)
	}
}

func TestXiaoshuShopBatchSaveProjectsIntoQueryList(t *testing.T) {
	engine, _ := setupXiaoshuBusiness(t)
	body := []byte(`[{"id":"123","name":"测试店铺"}]`)
	request := httptest.NewRequest(http.MethodPost, "/admin/ddShop/batchSave", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	query := httptest.NewRequest(http.MethodPost, "/admin/shop/queryShopList", bytes.NewReader([]byte(`[]`)))
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, query)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		List []struct {
			Id             int64  `json:"id"`
			Name           string `json:"name"`
			ShopName       string `json:"shopName"`
			PlatformId     int    `json:"platformId"`
			Canceled       int    `json:"canceled"`
			PlatformShopId string `json:"platformShopId"`
		} `json:"list"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.List, 1)
	require.Positive(t, response.List[0].Id)
	require.Equal(t, "123", response.List[0].PlatformShopId)
	require.Equal(t, "测试店铺", response.List[0].ShopName)
	require.Equal(t, 1, response.List[0].PlatformId)
	require.Equal(t, 0, response.List[0].Canceled)
}

func TestXiaoshuPlatformLinkRoundTrip(t *testing.T) {
	engine, company := setupXiaoshuBusiness(t)
	post := func(path, body string) map[string]any {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var value map[string]any
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &value))
		return value
	}
	identity := `{"platformId":4,"platformShopId":"test-ks-shop","shopName":"测试店铺","platformAccountId":"test-agent","accountName":"客服"}`
	// Upgrade the raw identity saved by the previous release on ordinary refresh.
	require.NoError(t, model.SaveXiaoshuDocument(company, "shop:ks", "test-ks-shop", `{"id":"test-ks-shop","name":"测试店铺"}`))
	require.NoError(t, model.SaveXiaoshuDocument(company, "account", "test-ks-shop", identity))
	accounts := post("/admin/shopAccount/queryAccountList", `[]`)["list"].([]any)
	require.Len(t, accounts, 1)
	account := accounts[0].(map[string]any)
	require.Positive(t, account["id"])
	require.Positive(t, account["shopId"])
	require.Equal(t, float64(company), account["creatorId"])
	firstID := account["id"]
	post("/admin/shopAccount/autoLinkPlatformIdentity", identity)
	post("/admin/shopAccount/autoLinkPlatformIdentity", identity)
	shops := post("/admin/shop/queryShopList", `[]`)["list"].([]any)
	accounts = post("/admin/shopAccount/queryAccountList", `[]`)["list"].([]any)
	require.Len(t, shops, 1)
	require.Len(t, accounts, 1)
	account = accounts[0].(map[string]any)
	require.Equal(t, firstID, account["id"])
	require.Equal(t, shops[0].(map[string]any)["id"], account["shopId"])
	require.Equal(t, "test-ks-shop", account["platformShopId"])
	require.Equal(t, "test-agent", account["platformAccountId"])
	post("/admin/shopAccount/autoLinkPlatformIdentity", strings.ReplaceAll(identity, `"platformId":4`, `"platformId":5`))
	require.Len(t, post("/admin/shopAccount/queryAccountList", `[]`)["list"], 2)
	other := model.XiaoshuDocument{CompanyId: company + 1, Kind: "account", DocKey: "other", Payload: identity}
	require.NoError(t, model.DB.Create(&other).Error)
	require.Len(t, post("/admin/shopAccount/queryAccountList?companyId=999", `[{"key":"creatorId","value":999}]`)["list"], 2)
}

func TestXiaoshuBlacklistAddAndRemove(t *testing.T) {
	engine, _ := setupXiaoshuBusiness(t)
	body := []byte(`{"shopAccountId":"9","buyerId":"buyer-1","buyerName":"张三","scope":"all","expireTime":"2030-01-01 00:00:00"}`)
	request := httptest.NewRequest(http.MethodPost, "/admin/blacklist/add", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var count int64
	require.NoError(t, model.DB.Model(&model.XiaoshuBlacklist{}).Count(&count).Error)
	require.Equal(t, int64(1), count)

	remove := httptest.NewRequest(http.MethodDelete, "/admin/blacklist/removeByKey?shopAccountId=9&buyerId=buyer-1", nil)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, remove)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NoError(t, model.DB.Model(&model.XiaoshuBlacklist{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestXiaoshuUploadReturnsFetchableURL(t *testing.T) {
	t.Setenv("XIAOSHU_UPLOAD_DIR", t.TempDir())
	engine, _ := setupXiaoshuBusiness(t)

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("imageFile", "photo.png")
	require.NoError(t, err)
	_, err = part.Write([]byte("\x89PNG\r\n\x1a\nfakepng"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	request := httptest.NewRequest(http.MethodPost, "/admin/image/uploadImage", &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response struct {
		Url string `json:"url"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.True(t, strings.Contains(response.Url, "/xiaoshu-uploads/"), response.Url)

	name := response.Url[strings.LastIndex(response.Url, "/")+1:]
	fetch := httptest.NewRequest(http.MethodGet, "/xiaoshu-uploads/"+name, nil)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, fetch)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "\x89PNG\r\n\x1a\nfakepng", recorder.Body.String())
}

func TestXiaoshuTicketCreateAndQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	original := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = original })
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.XiaoshuTicket{}))
	user := model.User{Username: "ticket-user", Password: "x", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", AffCode: "ticket-aff"}
	require.NoError(t, db.Create(&user).Error)

	engine := gin.New()
	engine.POST("/admin/ticket/create", func(c *gin.Context) {
		c.Set("xiaoshu_user_id", user.Id)
		XiaoshuTicketCreate(c)
	})
	engine.POST("/admin/ticket/queryPage", func(c *gin.Context) {
		c.Set("xiaoshu_user_id", user.Id)
		XiaoshuTicketQuery(c)
	})

	create := httptest.NewRequest(http.MethodPost, "/admin/ticket/create",
		bytes.NewReader([]byte(`{"title":"修改收货地址","operationCode":"ADDRESS_UPDATE"}`)))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, create)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var created struct {
		Id       int    `json:"id"`
		TicketNo string `json:"ticketNo"`
		Status   string `json:"status"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &created))
	require.Positive(t, created.Id)
	require.NotEmpty(t, created.TicketNo)
	require.Equal(t, "PENDING", created.Status)

	query := httptest.NewRequest(http.MethodPost, "/admin/ticket/queryPage?p=1&page_size=10", nil)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, query)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var listed struct {
		List  []map[string]any `json:"list"`
		Total int64            `json:"total"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &listed))
	require.Equal(t, int64(1), listed.Total)
	require.Len(t, listed.List, 1)
	require.Equal(t, "修改收货地址", listed.List[0]["title"])
}
