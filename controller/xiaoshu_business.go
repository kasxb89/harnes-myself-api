package controller

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

var xiaoshuPlatformCatalog = []gin.H{
	{"id": 1, "name": "抖音", "code": "douyin", "yiBoId": 0, "hidden": false},
	{"id": 2, "name": "淘宝", "code": "taobao", "yiBoId": 7, "hidden": false},
	{"id": 3, "name": "视频号", "code": "shipinhao", "yiBoId": 5, "hidden": false},
	{"id": 4, "name": "快手", "code": "kuaishou", "yiBoId": 1, "hidden": false},
	{"id": 5, "name": "小红书", "code": "xiaohongshu", "yiBoId": 18, "hidden": false},
	{"id": 6, "name": "拼多多", "code": "pinduoduo", "yiBoId": 9, "hidden": false},
	{"id": 7, "name": "微店", "code": "weidian", "yiBoId": 14, "hidden": true},
	{"id": 8, "name": "京东", "code": "jingdong", "yiBoId": 19, "hidden": false},
	{"id": 9, "name": "1688", "code": "1688", "yiBoId": 8, "hidden": false},
}

var xiaoshuPlatformIdByCode = map[string]int{
	"dd": 1, "qn": 2, "wx": 3, "ks": 4, "xhs": 5, "pdd": 6, "jd": 8, "ali1688": 9,
}

var xiaoshuBatchPath = regexp.MustCompile(`^/admin/([a-z0-9]+)(Shop|Chat|ShopRecord|ShopScore|StaffRecord|Product|Material)/`)

var xiaoshuUploadName = regexp.MustCompile(`^[a-f0-9]{32}\.[a-z0-9]{1,5}$`)

func XiaoshuCompany(c *gin.Context) int {
	return c.GetInt("xiaoshu_user_id")
}

func XiaoshuGetPlatformList(c *gin.Context) {
	if common.WorkbenchProductOnly() {
		grant, err := model.WorkbenchModuleGrants(model.DB, XiaoshuCompany(c))
		if err != nil {
			xiaoshuAuthError(c, http.StatusServiceUnavailable, "平台权限读取失败")
			return
		}
		items := make([]gin.H, 0)
		for _, platform := range xiaoshuPlatformCatalog {
			module := platform["code"].(string)
			if module == "1688" {
				module = "ali1688"
			}
			if slices.Contains(grant.Modules, module) {
				items = append(items, platform)
			}
		}
		c.JSON(http.StatusOK, gin.H{"list": items})
		return
	}
	c.JSON(http.StatusOK, gin.H{"list": xiaoshuPlatformCatalog})
}

func xiaoshuShopRows(company int) ([]gin.H, error) {
	items := make([]gin.H, 0)
	for code, platformId := range xiaoshuPlatformIdByCode {
		if err := model.RequireWorkbenchModule(model.DB, company, model.WorkbenchModuleForPlatform(code)); err != nil {
			if err == model.ErrWorkbenchModuleDenied {
				continue
			}
			return nil, err
		}
		documents, err := model.ListXiaoshuDocuments(company, "shop:"+code)
		if err != nil {
			return nil, err
		}
		for _, document := range documents {
			var row map[string]any
			if common.UnmarshalJsonStr(document.Payload, &row) != nil {
				continue
			}
			id := xiaoshuText(row["id"])
			name := xiaoshuText(row["name"])
			if id == "" {
				id = document.DocKey
			}
			if name == "" {
				name = id
			}
			items = append(items, gin.H{
				"id": document.Id, "name": name, "shopName": name,
				"platformId": platformId, "platformShopId": id, "canceled": 0,
			})
		}
	}
	return items, nil
}

func XiaoshuQueryShops(c *gin.Context) {
	items, err := xiaoshuShopRows(XiaoshuCompany(c))
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "店铺读取失败，请刷新")
		return
	}
	c.JSON(http.StatusOK, gin.H{"list": items, "total": len(items), "currentPage": 1, "pageSize": len(items)})
}

func XiaoshuQueryAccounts(c *gin.Context) {
	company := XiaoshuCompany(c)
	items := make([]gin.H, 0)
	shops, err := xiaoshuShopRows(company)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "店铺读取失败，请刷新")
		return
	}
	shopIDs := make(map[string]int, len(shops))
	for _, shop := range shops {
		shopIDs[xiaoshuText(shop["platformId"])+"\x00"+xiaoshuText(shop["platformShopId"])] = shop["id"].(int)
	}
	documents, err := model.ListXiaoshuDocuments(company, "account")
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "客服账号读取失败，请刷新")
		return
	}
	for _, document := range documents {
		var row map[string]any
		if common.UnmarshalJsonStr(document.Payload, &row) != nil {
			continue
		}
		shopID := shopIDs[xiaoshuText(row["platformId"])+"\x00"+xiaoshuText(row["platformShopId"])]
		if shopID == 0 {
			continue
		}
		row["id"], row["shopId"], row["creatorId"] = document.Id, shopID, company
		row["name"], row["loginShopName"], row["canceled"] = row["accountName"], row["shopName"], 0
		items = append(items, row)
	}
	c.JSON(http.StatusOK, gin.H{"list": items, "total": len(items), "currentPage": 1, "pageSize": len(items)})
}

// XiaoshuBatchSave stores platform uploads. Shop batches are projected into
// the sho list; every other batch is retained verbatim for later views.
func XiaoshuBatchSave(c *gin.Context) {
	company := XiaoshuCompany(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil || len(raw) == 0 {
		xiaoshuAuthError(c, http.StatusBadRequest, "请求内容无效")
		return
	}
	path := c.Request.URL.Path
	match := xiaoshuBatchPath.FindStringSubmatch(path)
	if match == nil {
		xiaoshuAuthError(c, http.StatusNotFound, "未知接口")
		return
	}
	platform, kind := match[1], match[2]
	if kind == "Shop" {
		if err := model.SaveXiaoshuShopBatch(company, platform, string(raw)); err != nil {
			xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
			return
		}
	} else {
		key := time.Now().Format("20060102150405.000000")
		if err := model.SaveXiaoshuDocument(company, platform+":"+strings.ToLower(kind), key, string(raw)); err != nil {
			xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"saved": true})
}

func XiaoshuSaveAppVersion(c *gin.Context) {
	company := XiaoshuCompany(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "请求内容无效")
		return
	}
	if err := model.SaveXiaoshuDocument(company, "app_version", time.Now().Format("20060102150405.000000"), string(raw)); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"saved": true})
}

func XiaoshuAck(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	_, _ = io.Copy(io.Discard, c.Request.Body)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func xiaoshuExpireAt(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		location = time.Local
	}
	if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", raw, location); err == nil {
		return parsed.Unix()
	}
	return 0
}

func XiaoshuBlacklistAdd(c *gin.Context) {
	company := XiaoshuCompany(c)
	var request struct {
		ShopAccountId string `json:"shopAccountId"`
		BuyerId       string `json:"buyerId"`
		BuyerName     string `json:"buyerName"`
		Scope         string `json:"scope"`
		ExpireTime    string `json:"expireTime"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if json.NewDecoder(c.Request.Body).Decode(&request) != nil || request.BuyerId == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	if err := model.AddXiaoshuBlacklist(company, request.ShopAccountId, request.BuyerId, xiaoshuExpireAt(request.ExpireTime)); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func XiaoshuBlacklistRemove(c *gin.Context) {
	company := XiaoshuCompany(c)
	shopAccountId := strings.TrimSpace(c.Query("shopAccountId"))
	buyerId := strings.TrimSpace(c.Query("buyerId"))
	if buyerId == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	if err := model.RemoveXiaoshuBlacklist(company, shopAccountId, buyerId); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "解除失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func xiaoshuUploadDir() string {
	if custom := strings.TrimSpace(os.Getenv("XIAOSHU_UPLOAD_DIR")); custom != "" {
		return custom
	}
	return filepath.Join(".", "xiaoshu-uploads")
}

func XiaoshuUpload(c *gin.Context) {
	company := XiaoshuCompany(c)
	field := "file"
	if strings.HasSuffix(c.Request.URL.Path, "/uploadImage") {
		field = "imageFile"
	}
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "上传内容无效")
		return
	}
	file, header, err := c.Request.FormFile(field)
	if err != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "缺少上传文件")
		return
	}
	defer file.Close()
	if header.Size <= 0 || header.Size > 20<<20 {
		xiaoshuAuthError(c, http.StatusBadRequest, "文件大小超出限制")
		return
	}
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "上传失败，请稍后重试")
		return
	}
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if len(ext) > 6 || !regexp.MustCompile(`^\.[a-z0-9]{1,5}$`).MatchString(ext) {
		ext = ".bin"
	}
	name := hex.EncodeToString(buffer) + ext
	dir := xiaoshuUploadDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "上传失败，请稍后重试")
		return
	}
	target := filepath.Join(dir, name)
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "上传失败，请稍后重试")
		return
	}
	written, copyErr := io.Copy(out, io.LimitReader(file, 20<<20))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(target)
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "上传失败，请稍后重试")
		return
	}
	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if err := model.DB.Create(&model.XiaoshuUpload{CompanyId: company, Name: name, Size: written,
		ContentType: contentType, CreatedAt: time.Now().Unix()}).Error; err != nil {
		_ = os.Remove(target)
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "上传失败，请稍后重试")
		return
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	url := scheme + "://" + c.Request.Host + "/xiaoshu-uploads/" + name
	c.JSON(http.StatusOK, gin.H{"url": url, "ossUrl": url})
}

func XiaoshuUploadByUri(c *gin.Context) {
	uri := strings.TrimSpace(c.Query("uri"))
	if uri == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": uri, "ossUrl": uri})
}

func XiaoshuServeUpload(c *gin.Context) {
	name := c.Param("name")
	if !xiaoshuUploadName.MatchString(name) {
		c.Status(http.StatusNotFound)
		return
	}
	c.File(filepath.Join(xiaoshuUploadDir(), name))
}

// XiaoshuAutoLinkPlatformIdentity records the linked platform identity the
// desktop registers after connecting a shop account.
func XiaoshuAutoLinkPlatformIdentity(c *gin.Context) {
	company := XiaoshuCompany(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil || len(raw) == 0 {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	var body struct {
		PlatformId        int    `json:"platformId"`
		PlatformShopId    string `json:"platformShopId"`
		PlatformAccountId string `json:"platformAccountId"`
		ShopName          string `json:"shopName"`
		AccountName       string `json:"accountName"`
	}
	if common.Unmarshal(raw, &body) != nil {
		xiaoshuAuthError(c, http.StatusBadRequest, "参数无效")
		return
	}
	platform := ""
	for code, id := range xiaoshuPlatformIdByCode {
		if id == body.PlatformId {
			platform = code
			break
		}
	}
	body.PlatformShopId = strings.TrimSpace(body.PlatformShopId)
	body.PlatformAccountId = strings.TrimSpace(body.PlatformAccountId)
	if platform == "" || body.PlatformShopId == "" || body.PlatformAccountId == "" {
		xiaoshuAuthError(c, http.StatusBadRequest, "尚未读取到店铺和客服账号，请在商家客户端打开店铺后刷新")
		return
	}
	shop, err := common.Marshal(gin.H{"id": body.PlatformShopId, "name": body.ShopName})
	if err == nil {
		err = model.SaveXiaoshuDocument(company, "shop:"+platform, body.PlatformShopId, string(shop))
	}
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
		return
	}
	identity := strconv.Itoa(body.PlatformId) + "\x00" + body.PlatformShopId + "\x00" + body.PlatformAccountId
	digest := sha256.Sum256([]byte(identity))
	key := hex.EncodeToString(digest[:])
	documents, err := model.ListXiaoshuDocuments(company, "account")
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "客服账号读取失败，请刷新")
		return
	}
	for _, document := range documents {
		var existing map[string]any
		if common.UnmarshalJsonStr(document.Payload, &existing) == nil &&
			xiaoshuText(existing["platformId"]) == strconv.Itoa(body.PlatformId) &&
			xiaoshuText(existing["platformShopId"]) == body.PlatformShopId &&
			xiaoshuText(existing["platformAccountId"]) == body.PlatformAccountId {
			key = document.DocKey
			break
		}
	}
	encoded, err := common.Marshal(body)
	if err == nil {
		err = model.SaveXiaoshuDocument(company, "account", key, string(encoded))
	}
	if err != nil {
		xiaoshuAuthError(c, http.StatusServiceUnavailable, "保存失败，请稍后重试")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func XiaoshuQueryEmptyList(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"list": []any{}, "total": 0, "currentPage": 1, "pageSize": 0})
}
