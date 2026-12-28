package router

import (
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

var xiaoshuPlatformCodes = []string{"dd", "qn", "wx", "ks", "xhs", "pdd", "jd", "ali1688"}

// SetXiaoshuRouter mounts the desktop client's compatibility surface. The
// client calls /auth/* while signing in, /admin/* for business APIs and
// /xiaoshu-relay/* for model calls; everything still bills the same account.
func SetXiaoshuRouter(router *gin.Engine) {
	auth := router.Group("/auth", middleware.DisableCache())
	auth.POST("/sendVerifyCode", controller.XiaoshuSendVerifyCode)
	auth.POST("/signIn", controller.XiaoshuSignIn)
	auth.POST("/signInWithPassword", controller.XiaoshuSignInWithPassword)
	auth.GET("", controller.XiaoshuEmptyObject)
	auth.POST("", controller.XiaoshuEmptyObject)
	auth.POST("/refreshToken", controller.XiaoshuRefreshToken)

	admin := router.Group("/admin", middleware.DisableCache(), middleware.XiaoshuAuth(), middleware.XiaoshuModuleAccess())
	admin.POST("/user/updatePassword", controller.XiaoshuUpdatePassword)
	admin.GET("/company/getCompanyById", controller.XiaoshuGetCompany)
	admin.POST("/:platform/chat", controller.XiaoshuChat)
	admin.POST("/pigeon/chatV2", controller.XiaoshuChatPigeon)

	admin.GET("", controller.XiaoshuEmptyObject)
	admin.POST("", controller.XiaoshuEmptyObject)
	admin.GET("/platform/getPlatformList", controller.XiaoshuGetPlatformList)
	admin.GET("/platformSoftware/queryList", controller.XiaoshuPlatformSoftwareList)
	admin.POST("/platformSoftware/queryList", controller.XiaoshuPlatformSoftwareList)
	admin.GET("/platformSoftware/queryLatest", controller.XiaoshuPlatformSoftwareLatest)
	admin.POST("/platformSoftware/queryLatest", controller.XiaoshuPlatformSoftwareLatest)
	admin.POST("/shop/queryShopList", controller.XiaoshuQueryShops)
	admin.POST("/shop/transferRouting/resolve", controller.XiaoshuEmptyObject)
	admin.POST("/shopAccount/queryAccountList", controller.XiaoshuQueryAccounts)
	admin.POST("/shopAccount/autoLinkPlatformIdentity", controller.XiaoshuAutoLinkPlatformIdentity)
	admin.POST("/shopAccount/syncPlatformRoster", controller.XiaoshuOk)
	admin.POST("/unattended/user-config", controller.XiaoshuUnattendedConfig)
	admin.POST("/unattended/user-config/save", controller.XiaoshuUnattendedConfig)
	admin.POST("/unattended/claim", controller.XiaoshuUnattendedClaim)
	admin.POST("/unattended/result", controller.XiaoshuUnattendedResult)
	admin.POST("/unattended/reconcile", controller.XiaoshuUnattendedClaim)
	admin.POST("/followup/attempt-result", controller.XiaoshuOk)
	admin.POST("/followup/configs", controller.XiaoshuEmptyList)
	admin.POST("/appVersion/saveAppVersion", controller.XiaoshuSaveAppVersion)
	admin.POST("/dataCollect/task/progress", controller.XiaoshuAck)
	admin.POST("/dataCollect/heartbeat", controller.XiaoshuAck)
	admin.POST("/blacklist/add", controller.XiaoshuBlacklistAdd)
	admin.DELETE("/blacklist/removeByKey", controller.XiaoshuBlacklistRemove)
	admin.POST("/image/uploadImage", controller.XiaoshuUpload)
	admin.POST("/file/uploadFile", controller.XiaoshuUpload)
	admin.POST("/task/config/uploadImage", controller.XiaoshuUpload)
	admin.GET("/image/uploadImageByUri", controller.XiaoshuUploadByUri)
	admin.POST("/sso/web/createTicket", controller.XiaoshuEmptyObject)
	admin.GET("/consult/group/members", controller.XiaoshuEmptyList)
	admin.POST("/consult/group/members", controller.XiaoshuEmptyList)

	admin.POST("/ticket/create", controller.XiaoshuTicketCreate)
	admin.POST("/ticket/queryPage", controller.XiaoshuTicketQuery)
	admin.GET("/ticket/queryPage", controller.XiaoshuTicketQuery)
	admin.POST("/ticket/getOrderDetailSlim", controller.XiaoshuEmptyObject)
	admin.GET("/ticket/handlers", controller.XiaoshuEmptyList)
	admin.POST("/ticket/handlers", controller.XiaoshuEmptyList)
	admin.POST("/ticket/smartDraft", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/template/queryPage", controller.XiaoshuEmptyList)
	admin.POST("/ticket/automation/page", controller.XiaoshuEmptyList)
	admin.POST("/ticket/automation/byIdempotency", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/automation/todoCount", controller.XiaoshuTicketTodoCount)
	admin.POST("/ticket/automation/previewDraftGroup", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/automation/previewManualGroup", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/automation/:e/review", controller.XiaoshuEmptyObject)
	admin.GET("/ticket/executionPolicy/effective", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/executionPolicy/effective", controller.XiaoshuEmptyObject)
	admin.GET("/ticket/order-remark/flags", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/order-remark/flags", controller.XiaoshuEmptyObject)
	admin.POST("/ticket/action/revise", controller.XiaoshuTicketAction)
	admin.POST("/ticket/action/byTicket/:t", controller.XiaoshuTicketAction)
	admin.POST("/ticket/action/group-resend/:t", controller.XiaoshuTicketAction)
	admin.POST("/ticket/action/:t/outlet-candidates", controller.XiaoshuEmptyList)
	admin.POST("/ticket/action/:t/:n", controller.XiaoshuTicketAction)
	admin.POST("/ticket/direct-check/*path", controller.XiaoshuEmptyObject)

	admin.POST("/workbench/text-task/tasks/import-excel", controller.XiaoshuOk)
	admin.POST("/workbench/text-task/tasks/review/import-orders", controller.XiaoshuOk)
	admin.POST("/workbench/text-task/tasks/import-issues/export", controller.XiaoshuOk)
	admin.POST("/workbench/text-task/tasks/review/import-issues/export", controller.XiaoshuOk)
	admin.GET("/workbench/text-task/tasks/import-issues/export", controller.XiaoshuOk)

	admin.POST("/ddChat/saveBuyerTalk", controller.XiaoshuBatchSave)
	admin.POST("/ddChat/saveBuyerTalkList", controller.XiaoshuBatchSave)
	admin.POST("/ddProduct/initSizeInfo", controller.XiaoshuAck)
	admin.POST("/qnChat/prepareSessionHistory", controller.XiaoshuEmptyObject)
	admin.POST("/qnChat/saveSessionHistory", controller.XiaoshuBatchSave)
	admin.POST("/qnProduct/markCollectFailed", controller.XiaoshuAck)
	admin.POST("/jdShopScore/queryList", controller.XiaoshuEmptyList)
	admin.GET("/jdShopScore/queryList", controller.XiaoshuEmptyList)

	for _, platform := range xiaoshuPlatformCodes {
		for _, kind := range []string{"Shop", "Chat", "ShopRecord", "ShopScore", "StaffRecord"} {
			admin.POST("/"+platform+kind+"/batchSave", controller.XiaoshuBatchSave)
		}
		admin.POST("/"+platform+"Product/batchSaveForCollect", controller.XiaoshuBatchSave)
		admin.POST("/"+platform+"Material/batchSaveForCollect", controller.XiaoshuBatchSave)
		admin.POST("/"+platform+"Chat/saveSessionHistoryList", controller.XiaoshuBatchSave)
	}

	router.GET("/xiaoshu-uploads/:name", controller.XiaoshuServeUpload)

	// Legacy root paths some renderer builds probe before deciding the backend
	// capabilities. They only answer for an authenticated desktop session.
	router.GET("/consult/group/members", middleware.XiaoshuAuth(), controller.XiaoshuEmptyList)
	router.POST("/consult/group/members", middleware.XiaoshuAuth(), controller.XiaoshuEmptyList)
	for _, path := range []string{"/consult", "/superAdmin"} {
		router.GET(path, middleware.XiaoshuAuth(), controller.XiaoshuEmptyObject)
		router.POST(path, middleware.XiaoshuAuth(), controller.XiaoshuEmptyObject)
	}

	relay := router.Group("/xiaoshu-relay/v1", middleware.DisableCache(), middleware.XiaoshuAuth(), middleware.XiaoshuModuleAccess())
	relay.POST("/chat/completions",
		middleware.TokenAuth(),
		middleware.XiaoshuTokenOwner(),
		middleware.ModelRequestRateLimit(),
		middleware.Distribute(),
		func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAI)
		},
	)
}
