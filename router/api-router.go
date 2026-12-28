package router

import (
	"net/http"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"

	// Import oauth package to register providers via init()
	_ "github.com/QuantumNous/new-api/oauth"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

func SetApiRouter(router *gin.Engine) {
	apiRouter := router.Group("/api")
	apiRouter.Use(middleware.RouteTag("api"))
	apiRouter.Use(gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedPaths([]string{"/api/creation/assets/"})))
	apiRouter.Use(middleware.AccessTokenAudit())
	apiRouter.Use(middleware.BodyStorageCleanup()) // 清理请求体存储
	apiRouter.Use(middleware.GlobalAPIRateLimit())
	anonymousRequestBodyLimit := middleware.AnonymousRequestBodyLimit()
	{
		apiRouter.GET("/setup", controller.GetSetup)
		apiRouter.POST("/setup", anonymousRequestBodyLimit, controller.PostSetup)
		apiRouter.GET("/status", controller.GetStatus)
		workbench := apiRouter.Group("/wechat-service", middleware.DisableCache())
		workbench.GET("/capabilities", controller.WorkbenchCapabilities)
		workbench.POST("/challenge", middleware.WorkbenchActivationAccount(), anonymousRequestBodyLimit, middleware.CriticalRateLimit(), controller.WorkbenchActivationChallenge)
		workbench.POST("/activate", middleware.WorkbenchActivationAccount(), anonymousRequestBodyLimit, middleware.CriticalRateLimit(), controller.WorkbenchActivate)
		account := workbench.Group("/account", middleware.UserAuth(), middleware.WorkbenchAccountAuth())
		account.GET("", controller.GetWorkbenchAccount)
		account.POST("/credentials", middleware.CriticalRateLimit(), controller.SetWorkbenchCredentials)
		account.POST("/redeem", middleware.CriticalRateLimit(), controller.RedeemWorkbenchAccount)
		account.POST("/session", middleware.CriticalRateLimit(), controller.OpenWorkbenchAccountSession)
		account.POST("/xiaoshu-session", middleware.CriticalRateLimit(), controller.XiaoshuHandoff)
		workbench.GET("/check", middleware.WorkbenchLicenseAuth("/license/check", false), controller.CheckWorkbenchLicense)
		workbench.GET("/modules", middleware.WorkbenchLicenseAuth("/modules", false), controller.GetWorkbenchModules)
		controller.RegisterWorkbenchKnowledgeRoutes(workbench.Group("/modules"))
		moduleAdmin := workbench.Group("/module-access", middleware.RootAuth())
		moduleAdmin.GET("", controller.ListWorkbenchUserModules)
		moduleAdmin.POST("", middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("workbench-modules"), controller.UpdateWorkbenchUserModules)
		workbench.POST("/business/context", middleware.WorkbenchLicenseAuth("/business/context", false), controller.RegisterWorkbenchContext)
		workbench.POST("/business/catalog", middleware.WorkbenchLicenseAuth("/business/catalog", false), controller.WorkbenchPackageCatalog)
		workbench.POST("/business/download", middleware.WorkbenchLicenseAuth("/business/download", false), controller.DownloadWorkbenchPackage)
		packages := workbench.Group("/packages", middleware.RootAuth())
		packages.GET("/contexts", controller.ListWorkbenchContexts)
		packages.GET("/context/:context_id", controller.ListWorkbenchPackages)
		packages.GET("/:id", controller.ReadWorkbenchPackage)
		packages.POST("/prepare", middleware.SessionCookieOriginGuard(), middleware.CriticalRateLimit(), controller.PrepareWorkbenchPackage)
		packages.POST("", middleware.SessionCookieOriginGuard(), middleware.CriticalRateLimit(), controller.PublishWorkbenchPackage)
		workbenchAdmin := workbench.Group("/licenses", middleware.RootAuth())
		workbenchAdmin.GET("", controller.ListWorkbenchLicenses)
		workbenchAdmin.GET("/accounts", controller.ListWorkbenchUserLicenses)
		workbenchAdmin.POST("", middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("workbench-license-issue"), controller.IssueWorkbenchLicense)
		workbenchAdmin.POST("/manage", middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("workbench-license-manage"), controller.ManageWorkbenchLicense)
		workbenchStats := workbench.Group("/stats", middleware.RootAuth())
		workbenchStats.GET("/channels", controller.GetXiaoshuChannelStats)
		apiRouter.GET("/client-announcements", controller.GetClientAnnouncements)
		customerServiceRoute := apiRouter.Group("/customer-service", middleware.DisableCache(), middleware.AdminAuth())
		customerServiceRoute.GET("", middleware.RequirePermission(authz.CustomerServiceRead), controller.GetCustomerService)
		customerServiceRoute.PUT("", middleware.RequirePermission(authz.CustomerServiceWrite), middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("customer-service-save"), controller.SaveCustomerService)
		customerServiceRoute.POST("/assets", middleware.RequirePermission(authz.CustomerServiceWrite), middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("customer-service-upload"), controller.UploadCustomerServiceAsset)
		announcementRoute := apiRouter.Group("/announcements", middleware.DisableCache(), middleware.AdminAuth())
		announcementRoute.GET("", middleware.RequirePermission(authz.AnnouncementsRead), controller.GetAdminAnnouncements)
		announcementRoute.PUT("", middleware.RequirePermission(authz.AnnouncementsWrite), middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("announcements-save"), controller.SaveAdminAnnouncements)
		creationRoute := apiRouter.Group("/creation")
		{
			creationRoute.GET("/content", controller.GetCreationContent)
			creationRoute.GET("/assets/:id", controller.GetCreationAsset)
			creationRoute.HEAD("/assets/:id", controller.GetCreationAsset)
			creationAdmin := creationRoute.Group("/admin", middleware.AdminAuth())
			creationAdmin.GET("/content", middleware.RequirePermission(authz.CreationContentRead), controller.GetAdminCreationContent)
			creationAdmin.PUT("/content", middleware.RequirePermission(authz.CreationContentWrite), middleware.SessionCookieOriginGuard(), controller.SaveCreationContent)
			creationAdmin.POST("/assets", middleware.RequirePermission(authz.CreationContentWrite), middleware.SessionCookieOriginGuard(), controller.UploadCreationAsset)
		}

		apiRouter.GET("/uptime/status", controller.GetUptimeKumaStatus)
		apiRouter.GET("/models", middleware.UserAuth(), controller.DashboardListModels)
		clientModelRoute := apiRouter.Group("/client-model-config", middleware.DisableCache(), middleware.AdminAuth())
		{
			clientModelRoute.GET("", middleware.RequirePermission(authz.ClientModelConfigRead), controller.GetClientModelConfig)
			clientModelRoute.PUT("", middleware.RequirePermission(authz.ClientModelConfigWrite), middleware.SessionCookieOriginGuard(), controller.SaveClientModelConfig)
			clientModelRoute.GET("/media-defaults", middleware.RequirePermission(authz.ClientModelConfigRead), controller.GetClientMediaDefaults)
			clientModelRoute.PUT("/media-defaults", middleware.RequirePermission(authz.ClientModelConfigWrite), middleware.SessionCookieOriginGuard(), controller.SaveClientMediaDefaults)
			clientModelRoute.GET("/models", middleware.RequirePermission(authz.ClientModelConfigRead), controller.GetClientModelCandidates)
			clientModelRoute.GET("/presentation", middleware.RequirePermission(authz.ClientModelConfigRead), controller.GetClientModelPresentation)
			clientModelRoute.PUT("/presentation", middleware.RequirePermission(authz.ClientModelConfigWrite), middleware.SessionCookieOriginGuard(), controller.SaveClientModelPresentation)
		}
		apiRouter.GET("/model-pricebook", middleware.DisableCache(), middleware.RootAuth(), controller.GetConfiguredModelPricebook)
		ycapiPreview := apiRouter.Group("/ycapi", middleware.DisableCache(), middleware.RootAuth())
		ycapiPreview.GET("/catalog", controller.GetYcapiCatalog)
		ycapiPreview.GET("/configuration", controller.GetYcapiConfiguration)
		ycapiPreview.POST("/quote-preview", middleware.SessionCookieOriginGuard(), controller.PreviewYcapiQuote)
		apiRouter.GET("/status/test", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.TestStatus)
		apiRouter.GET("/announcements/top-banner", middleware.AdminAuth(), middleware.DisableCache(), middleware.RequirePermission(authz.AnnouncementsRead), controller.GetClientAnnouncementTopBanner)
		apiRouter.PUT("/announcements/top-banner", middleware.AdminAuth(), middleware.RequirePermission(authz.AnnouncementsWrite), middleware.SessionCookieOriginGuard(), controller.SaveClientAnnouncementTopBanner)
		apiRouter.GET("/notice", controller.GetNotice)
		apiRouter.GET("/user-agreement", controller.GetUserAgreement)
		apiRouter.GET("/privacy-policy", controller.GetPrivacyPolicy)
		apiRouter.GET("/about", controller.GetAbout)
		//apiRouter.GET("/midjourney", controller.GetMidjourney)
		apiRouter.GET("/home_page_content", controller.GetHomePageContent)
		apiRouter.GET("/pricing", middleware.HeaderNavModuleAuth("pricing"), controller.GetPricing)
		perfMetricsRoute := apiRouter.Group("/perf-metrics")
		perfMetricsRoute.Use(middleware.HeaderNavModulePublicOrUserAuth("pricing"))
		{
			perfMetricsRoute.GET("/summary", controller.GetPerfMetricsSummary)
			perfMetricsRoute.GET("", controller.GetPerfMetrics)
		}
		apiRouter.GET("/rankings", middleware.HeaderNavModuleAuth("rankings"), controller.GetRankings)
		apiRouter.GET("/verification", middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), controller.SendEmailVerification)
		apiRouter.GET("/reset_password", middleware.CriticalRateLimit(), middleware.TurnstileCheck(), controller.SendPasswordResetEmail)
		apiRouter.POST("/user/reset", middleware.CriticalRateLimit(), anonymousRequestBodyLimit, controller.ResetPassword)
		// OAuth routes - specific routes must come before :provider wildcard
		apiRouter.POST("/oauth/state", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), anonymousRequestBodyLimit, controller.GenerateOAuthCode)
		apiRouter.POST("/oauth/email/bind/start", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindStart)
		apiRouter.POST("/oauth/email/bind/resend", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindResend)
		apiRouter.POST("/oauth/email/bind", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.DisableCache(), controller.EmailBind)
		// WeChat uses its existing authorization-code service.
		apiRouter.GET("/oauth/wechat", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.WeChatAuth)
		apiRouter.POST("/oauth/wechat/bind", middleware.UserAuth(), middleware.CriticalRateLimit(), controller.WeChatBind)
		apiRouter.GET("/oauth/telegram/login", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.POST("/oauth/telegram/bind/start", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.GET("/oauth/telegram/bind/:flow_token", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		// Standard OAuth providers (GitHub, Discord, OIDC, LinuxDO, Telegram) - unified route
		apiRouter.GET("/oauth/:provider", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), controller.HandleOAuth)
		apiRouter.GET("/ratio_config", middleware.CriticalRateLimit(), controller.GetRatioConfig)

		apiRouter.POST("/stripe/webhook", anonymousRequestBodyLimit, controller.StripeWebhook)
		apiRouter.POST("/creem/webhook", anonymousRequestBodyLimit, controller.CreemWebhook)
		apiRouter.POST("/waffo/webhook", anonymousRequestBodyLimit, controller.WaffoWebhook)
		// :env separates test vs prod URLs so the operator can register each
		// in Pancake's matching webhook slot; handler enforces env match.
		apiRouter.POST("/waffo-pancake/webhook/:env", anonymousRequestBodyLimit, controller.WaffoPancakeWebhook)

		// Universal secure verification routes
		apiRouter.GET("/verify/methods", middleware.UserAuth(), middleware.DisableCache(), controller.GetVerificationMethods)
		apiRouter.POST("/verify", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.UniversalVerify)

		userRoute := apiRouter.Group("/user")
		{
			userRoute.POST("/auth/refresh", middleware.SessionCookieOriginGuard(), middleware.AuthRefreshRateLimit(), middleware.DisableCache(), controller.RefreshAuth)
			userRoute.POST("/auth/refresh/recoverable", middleware.SessionCookieOriginGuard(), middleware.AuthRefreshRateLimit(), middleware.DisableCache(), controller.RefreshRecoverableAuth)
			userRoute.POST("/auth/logout", middleware.SessionCookieOriginGuard(), middleware.CriticalRateLimit(), middleware.DisableCache(), controller.AuthLogout)
			userRoute.POST("/register", middleware.CriticalRateLimit(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Register)
			userRoute.GET("/login/encryption-key", middleware.DisableCache(), controller.GetPasswordEncryptionKey)
			userRoute.POST("/login", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Login)
			// Phone sign-in: same rate treatment as password login. The code
			// endpoints carry their own per-number cooldown in the controller.
			userRoute.POST("/phone/challenge", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.SendPhoneLoginCode)
			userRoute.POST("/phone/fixed/challenge", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PrepareWorkbenchFixedPhoneChallenge)
			userRoute.POST("/phone/login", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PhoneLogin)
			userRoute.POST("/login/2fa", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.Verify2FALogin)
			userRoute.POST("/login/verify", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.VerifyLogin)
			userRoute.POST("/login/passkey/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyBegin)
			userRoute.POST("/login/passkey/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyFinish)
			userRoute.POST("/passkey/login/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginBegin)
			userRoute.POST("/passkey/login/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginFinish)
			// WeChat Pay calls this endpoint without a session; authenticity comes
			// from the platform signature over the raw body.
			userRoute.POST("/wechat/notify", anonymousRequestBodyLimit, controller.WechatPayNotify)
			//userRoute.POST("/tokenlog", middleware.CriticalRateLimit(), controller.TokenLog)
			userRoute.POST("/epay/notify", anonymousRequestBodyLimit, controller.EpayNotify)
			userRoute.GET("/epay/notify", controller.EpayNotify)
			userRoute.GET("/groups", controller.GetUserGroups)

			selfRoute := userRoute.Group("/")
			selfRoute.Use(middleware.DisableCache(), middleware.UserAuth())
			{
				selfRoute.GET("/sessions", middleware.DisableCache(), controller.GetLoginSessions)
				selfRoute.DELETE("/sessions/:sid", middleware.DisableCache(), controller.DeleteLoginSession)
				selfRoute.POST("/sessions/revoke-others", middleware.DisableCache(), controller.RevokeOtherLoginSessions)
				selfRoute.GET("/self/groups", controller.GetUserGroups)
				selfRoute.GET("/self", controller.GetSelf)
				selfRoute.GET("/onboarding-survey", controller.GetUserOnboardingSurvey)
				selfRoute.POST("/onboarding-survey", middleware.UserCriticalRateLimit("onboarding-survey"), controller.SubmitUserOnboardingSurvey)
				selfRoute.POST("/onboarding-survey/defer", middleware.UserCriticalRateLimit("onboarding-survey"), controller.DeferUserOnboardingSurvey)
				selfRoute.GET("/models", controller.GetUserModels)
				selfRoute.PUT("/self", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.UpdateSelf)
				selfRoute.DELETE("/self", middleware.DisableCache(), controller.DeleteSelf)
				accessTokenRoute := selfRoute.Group("/access_tokens")
				accessTokenRoute.Use(middleware.DisableCache())
				{
					accessTokenRoute.GET("", controller.ListAccessTokens)
					accessTokenRoute.GET("/catalog", controller.GetAccessTokenCatalog)
					accessTokenRoute.GET("/scopes", controller.GetAccessTokenScopes)
					accessTokenRoute.POST("", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.CreateAccessToken)
					accessTokenRoute.PATCH("/:id", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.UpdateAccessToken)
					accessTokenRoute.DELETE("/:id", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.DeleteAccessToken)
					accessTokenRoute.DELETE("/legacy", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.RevokeLegacyAccessToken)
				}
				selfRoute.GET("/passkey", controller.PasskeyStatus)
				selfRoute.POST("/passkey/register/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterBegin)
				selfRoute.POST("/passkey/register/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterFinish)
				selfRoute.POST("/passkey/verify/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyBegin)
				selfRoute.POST("/passkey/verify/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyFinish)
				selfRoute.DELETE("/passkey", middleware.DisableCache(), controller.PasskeyDelete)
				selfRoute.GET("/aff", controller.GetAffCode)
				selfRoute.GET("/topup/info", controller.GetTopUpInfo)
				// WeChat Pay Native top-up: request a QR payload, then poll it.
				selfRoute.POST("/wechat/native", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.RequestWechatNativePay)
				selfRoute.GET("/wechat/order", middleware.DisableCache(), controller.GetWechatTopUpStatus)
				selfRoute.GET("/topup/self", controller.GetUserTopUps)
				selfRoute.POST("/topup", middleware.CriticalRateLimit(), controller.TopUp)
				selfRoute.POST("/pay", middleware.CriticalRateLimit(), controller.RequestEpay)
				selfRoute.POST("/amount", controller.RequestAmount)
				selfRoute.POST("/stripe/pay", middleware.CriticalRateLimit(), controller.RequestStripePay)
				selfRoute.POST("/stripe/amount", controller.RequestStripeAmount)
				selfRoute.POST("/creem/pay", middleware.CriticalRateLimit(), controller.RequestCreemPay)
				selfRoute.POST("/waffo/amount", controller.RequestWaffoAmount)
				selfRoute.POST("/waffo/pay", middleware.CriticalRateLimit(), controller.RequestWaffoPay)
				selfRoute.POST("/waffo-pancake/amount", controller.RequestWaffoPancakeAmount)
				selfRoute.POST("/waffo-pancake/pay", middleware.CriticalRateLimit(), controller.RequestWaffoPancakePay)
				selfRoute.POST("/aff_transfer", middleware.UserCriticalRateLimit("aff-transfer"), controller.TransferAffQuota)
				selfRoute.PUT("/setting", controller.UpdateUserSetting)

				// 2FA routes
				selfRoute.GET("/2fa/status", controller.Get2FAStatus)
				selfRoute.POST("/2fa/setup", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Setup2FA)
				selfRoute.POST("/2fa/enable", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Enable2FA)
				selfRoute.POST("/2fa/disable", middleware.DisableCache(), controller.Disable2FA)
				selfRoute.POST("/2fa/backup_codes", middleware.DisableCache(), controller.RegenerateBackupCodes)

				// Check-in routes
				selfRoute.GET("/checkin", controller.GetCheckinStatus)
				selfRoute.POST("/checkin", middleware.TurnstileCheck(), controller.DoCheckin)

				// Custom OAuth bindings
				selfRoute.GET("/oauth/bindings", controller.GetUserOAuthBindings)
				selfRoute.DELETE("/oauth/bindings/:provider_id", controller.UnbindCustomOAuth)
			}

			adminRoute := userRoute.Group("/")
			adminRoute.Use(middleware.AdminAuth())
			{
				adminRoute.GET("/", controller.GetAllUsers)
				adminRoute.GET("/topup", controller.GetAllTopUps)
				adminRoute.POST("/topup/complete", controller.AdminCompleteTopUp)
				adminRoute.GET("/search", controller.SearchUsers)
				adminRoute.GET("/onboarding-surveys", middleware.DisableCache(), middleware.RequirePermission(authz.UserSurveysRead), controller.ListUserOnboardingSurveys)
				adminRoute.GET("/onboarding-survey-config", middleware.DisableCache(), middleware.RequirePermission(authz.UserSurveysRead), controller.GetOnboardingSurveyConfiguration)
				adminRoute.PUT("/onboarding-survey-config", middleware.DisableCache(), middleware.RequirePermission(authz.UserSurveysWrite), middleware.UserCriticalRateLimit("survey-config"), controller.SaveOnboardingSurveyConfiguration)
				adminRoute.GET("/:id/oauth/bindings", controller.GetUserOAuthBindingsByAdmin)
				adminRoute.DELETE("/:id/oauth/bindings/:provider_id", controller.UnbindCustomOAuthByAdmin)
				adminRoute.DELETE("/:id/bindings/:binding_type", controller.AdminClearUserBinding)
				adminRoute.GET("/:id", controller.GetUser)
				adminRoute.POST("/", controller.CreateUser)
				adminRoute.POST("/manage", controller.ManageUser)
				adminRoute.PUT("/", controller.UpdateUser)
				adminRoute.DELETE("/:id", controller.DeleteUser)
				adminRoute.DELETE("/:id/reset_passkey", controller.AdminResetPasskey)

				// Admin 2FA routes
				adminRoute.GET("/2fa/stats", controller.Admin2FAStats)
				adminRoute.DELETE("/:id/2fa", controller.AdminDisable2FA)
			}
		}

		// Subscription billing (plans, purchase, admin management)
		subscriptionRoute := apiRouter.Group("/subscription")
		subscriptionRoute.Use(middleware.UserAuth())
		{
			subscriptionRoute.GET("/plans", controller.GetSubscriptionPlans)
			subscriptionRoute.GET("/self", controller.GetSubscriptionSelf)
			subscriptionRoute.PUT("/self/preference", controller.UpdateSubscriptionPreference)
			subscriptionRoute.POST("/balance/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestBalancePay)
			subscriptionRoute.POST("/epay/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestEpay)
			subscriptionRoute.POST("/stripe/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestStripePay)
			subscriptionRoute.POST("/creem/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestCreemPay)
			subscriptionRoute.POST("/waffo-pancake/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestWaffoPancakePay)
		}
		subscriptionAdminRoute := apiRouter.Group("/subscription/admin")
		subscriptionAdminRoute.Use(middleware.AdminAuth())
		{
			subscriptionAdminRoute.GET("/plans", controller.AdminListSubscriptionPlans)
			subscriptionAdminRoute.POST("/plans", controller.AdminCreateSubscriptionPlan)
			subscriptionAdminRoute.PUT("/plans/:id", controller.AdminUpdateSubscriptionPlan)
			subscriptionAdminRoute.PATCH("/plans/:id", controller.AdminUpdateSubscriptionPlanStatus)
			subscriptionAdminRoute.POST("/bind", controller.AdminBindSubscription)
			subscriptionAdminRoute.POST("/plans/:id/subscriptions/reset", controller.AdminResetPlanSubscriptions)

			// User subscription management (admin)
			subscriptionAdminRoute.GET("/users/:id/subscriptions", controller.AdminListUserSubscriptions)
			subscriptionAdminRoute.POST("/users/:id/subscriptions", controller.AdminCreateUserSubscription)
			subscriptionAdminRoute.POST("/users/:id/subscriptions/reset", controller.AdminResetUserSubscriptionsByPlan)
			subscriptionAdminRoute.POST("/user_subscriptions/:id/invalidate", controller.AdminInvalidateUserSubscription)
			subscriptionAdminRoute.DELETE("/user_subscriptions/:id", controller.AdminDeleteUserSubscription)
		}

		// Subscription payment callbacks (no auth)
		apiRouter.POST("/subscription/epay/notify", anonymousRequestBodyLimit, controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/notify", controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/return", controller.SubscriptionEpayReturn)
		apiRouter.POST("/subscription/epay/return", anonymousRequestBodyLimit, controller.SubscriptionEpayReturn)
		optionRoute := apiRouter.Group("/option")
		optionRoute.Use(middleware.RootAuth())
		{
			optionRoute.GET("/", controller.GetOptions)
			optionRoute.GET("/phone_login_grants", middleware.DisableCache(), controller.ListPhoneLoginGrants)
			optionRoute.POST("/phone_login_grants", middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("phone-grants"), controller.ManagePhoneLoginGrant)
			optionRoute.GET("/model_catalog", controller.GetModelConfiguration)
			optionRoute.PUT("/model_catalog/draft", middleware.SessionCookieOriginGuard(), controller.SaveModelConfigurationDraft)
			optionRoute.POST("/model_catalog/publish", middleware.SessionCookieOriginGuard(), controller.PublishModelConfiguration)
			optionRoute.GET("/model_capacity", controller.GetModelCapacity)
			optionRoute.PUT("/model_capacity", middleware.SessionCookieOriginGuard(), controller.SaveModelCapacity)
			optionRoute.GET("/model_capacity/catalog", controller.GetModelCapacityCatalog)
			optionRoute.PATCH("/model_capacity", middleware.SessionCookieOriginGuard(), controller.PatchModelCapacity)
			optionRoute.GET("/request_policy", controller.GetRequestPolicy)
			optionRoute.PATCH("/request_policy", controller.UpdateRequestPolicy)
			optionRoute.PUT("/", controller.UpdateOption)
			optionRoute.PUT("/passkey/domains", controller.UpdatePasskeyDomains)
			optionRoute.GET("/model_pricing", controller.GetModelPricingConfig)
			optionRoute.PATCH("/model_pricing", controller.UpdateModelPricingConfig)
			optionRoute.POST("/model_pricing/convert", controller.PreviewModelPricingConversion)
			optionRoute.POST("/model_pricing/preview", controller.PreviewModelPricing)
			optionRoute.POST("/payment_compliance", controller.ConfirmPaymentCompliance)
			optionRoute.GET("/channel_affinity_cache", controller.GetChannelAffinityCacheStats)
			optionRoute.DELETE("/channel_affinity_cache", controller.ClearChannelAffinityCache)
			optionRoute.POST("/rest_model_ratio", controller.ResetModelRatio)
			optionRoute.GET("/waffo-pancake/catalog", controller.ListWaffoPancakeCatalog)
			optionRoute.POST("/waffo-pancake/pair", controller.CreateWaffoPancakePair)
			optionRoute.POST("/waffo-pancake/save", controller.SaveWaffoPancake)
			optionRoute.POST("/waffo-pancake/subscription-product", controller.CreateWaffoPancakeSubscriptionProduct)
			optionRoute.GET("/waffo-pancake/subscription-product-options", controller.ListWaffoPancakeSubscriptionProductOptions)
		}

		// Custom OAuth provider management (root only)
		customOAuthRoute := apiRouter.Group("/custom-oauth-provider")
		customOAuthRoute.Use(middleware.RootAuth())
		{
			customOAuthRoute.POST("/discovery", controller.FetchCustomOAuthDiscovery)
			customOAuthRoute.GET("/", controller.GetCustomOAuthProviders)
			customOAuthRoute.GET("/:id", controller.GetCustomOAuthProvider)
			customOAuthRoute.POST("/", controller.CreateCustomOAuthProvider)
			customOAuthRoute.PUT("/:id", controller.UpdateCustomOAuthProvider)
			customOAuthRoute.DELETE("/:id", controller.DeleteCustomOAuthProvider)
		}
		performanceRoute := apiRouter.Group("/performance")
		performanceRoute.Use(middleware.RootAuth())
		{
			performanceRoute.GET("/stats", controller.GetPerformanceStats)
			performanceRoute.DELETE("/disk_cache", controller.ClearDiskCache)
			performanceRoute.POST("/reset_stats", controller.ResetPerformanceStats)
			performanceRoute.POST("/gc", controller.ForceGC)
			performanceRoute.GET("/logs", controller.GetLogFiles)
			performanceRoute.DELETE("/logs", controller.CleanupLogFiles)
		}
		// Operators can force one WeChat settlement sweep when a payment
		// notification is believed to be lost.
		wechatAdminRoute := apiRouter.Group("/wechat")
		wechatAdminRoute.Use(middleware.RootAuth())
		{
			wechatAdminRoute.POST("/reconcile", controller.TriggerWechatReconcile)
		}
		ratioSyncRoute := apiRouter.Group("/ratio_sync")
		ratioSyncRoute.Use(middleware.RootAuth())
		{
			ratioSyncRoute.GET("/channels", controller.GetSyncableChannels)
			ratioSyncRoute.POST("/fetch", controller.FetchUpstreamRatios)
		}
		taskPluginRoute := apiRouter.Group("/plugin/task")
		taskPluginRoute.Use(middleware.RootAuth())
		{
			taskPluginRoute.GET("", controller.ListTaskPlugins)
			taskPluginRoute.POST("", controller.UploadTaskPlugin)
			taskPluginRoute.PUT("", controller.UploadTaskPlugin)
			taskPluginRoute.GET("/runtime/status", controller.GetTaskPluginRuntime)
			taskPluginRoute.GET("/marketplace/sources", controller.GetTaskPluginMarketplaceSources)
			taskPluginRoute.PUT("/marketplace/sources", controller.UpdateTaskPluginMarketplaceSources)
			taskPluginRoute.GET("/:key", controller.GetTaskPlugin)
			taskPluginRoute.GET("/:key/icon", controller.GetTaskPluginIcon)
			taskPluginRoute.GET("/:key/versions", controller.GetTaskPluginVersions)
			taskPluginRoute.POST("/:key/activate", controller.ActivateTaskPlugin)
			taskPluginRoute.POST("/:key/status", controller.SetTaskPluginStatus)
			taskPluginRoute.POST("/:key/dryrun", controller.DryRunTaskPlugin)
			taskPluginRoute.DELETE("/:key/versions/:version", controller.DeleteTaskPluginVersion)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.AdminAuth()), http.MethodGet, "/task_plugin_options", authz.TaskPluginBind, controller.GetTaskPluginOptions)
		registerChannelRoutes(apiRouter)
		registerAuthzRoutes(apiRouter)
		tokenRoute := apiRouter.Group("/token")
		tokenRoute.Use(middleware.UserAuth())
		tokenRoute.Use(middleware.TokenOperationAudit())
		{
			tokenRoute.GET("/", controller.GetAllTokens)
			tokenRoute.GET("/search", middleware.SearchRateLimit(), controller.SearchTokens)
			tokenRoute.GET("/auto-groups", controller.GetTokenAutoGroups)
			tokenRoute.GET("/:id", controller.GetToken)
			tokenRoute.POST("/:id/key", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKey)
			tokenRoute.POST("/", controller.AddToken)
			tokenRoute.PUT("/", controller.UpdateToken)
			tokenRoute.DELETE("/:id", controller.DeleteToken)
			tokenRoute.POST("/batch", controller.DeleteTokenBatch)
			tokenRoute.POST("/batch/keys", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKeysBatch)
		}

		usageRoute := apiRouter.Group("/usage")
		usageRoute.Use(middleware.CORS(), middleware.CriticalRateLimit())
		{
			tokenUsageRoute := usageRoute.Group("/token")
			tokenUsageRoute.Use(middleware.TokenAuthReadOnly())
			{
				tokenUsageRoute.GET("/", controller.GetTokenUsage)
			}
		}

		apiRouter.GET("/operations/overview", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.OperationsRead), controller.GetOperationsOverview)
		apiRouter.GET("/operations/server-load", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.GetServerLoad)
		apiRouter.GET("/balance-ledger/", middleware.AdminAuth(), middleware.RequirePermission(authz.BalanceLedgerRead), controller.GetBalanceLedger)
		apiRouter.GET("/model-profit/", middleware.AdminAuth(), middleware.RequirePermission(authz.ModelProfitsRead), controller.GetModelProfits)
		apiRouter.GET("/model-profit/cost-rules", middleware.AdminAuth(), middleware.RequirePermission(authz.ModelProfitsRead), controller.GetModelProfitCostRules)
		apiRouter.PUT("/model-profit/cost-rules", middleware.RootAuth(), controller.SaveModelProfitCostRules)

		upstreamTopupRoute := apiRouter.Group("/upstream-topup")
		upstreamTopupRoute.Use(middleware.DisableCache(), middleware.AdminAuth())
		{
			upstreamTopupRoute.GET("/", middleware.RequirePermission(authz.UpstreamTopupsRead), controller.GetUpstreamTopups)
			upstreamTopupRoute.POST("/", middleware.RequirePermission(authz.UpstreamTopupsWrite), middleware.SessionCookieOriginGuard(), controller.AddUpstreamTopup)
			upstreamTopupRoute.PUT("/:id", middleware.RequirePermission(authz.UpstreamTopupsWrite), middleware.SessionCookieOriginGuard(), controller.UpdateUpstreamTopup)
			upstreamTopupRoute.DELETE("/:id", middleware.RequirePermission(authz.UpstreamTopupsWrite), middleware.SessionCookieOriginGuard(), controller.DeleteUpstreamTopup)
		}

		redemptionRoute := apiRouter.Group("/redemption")
		redemptionRoute.Use(middleware.AdminAuth())
		{
			redemptionRoute.GET("/", controller.GetAllRedemptions)
			redemptionRoute.GET("/search", controller.SearchRedemptions)
			redemptionRoute.GET("/:id", controller.GetRedemption)
			redemptionRoute.POST("/", controller.AddRedemption)
			redemptionRoute.POST("/batch", controller.DeleteRedemptionBatch)
			redemptionRoute.PUT("/", controller.UpdateRedemption)
			redemptionRoute.DELETE("/invalid", controller.DeleteInvalidRedemption)
			redemptionRoute.DELETE("/:id", controller.DeleteRedemption)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.DisableCache(), middleware.AdminAuth()), http.MethodGet, "/audit", authz.AuditRead, controller.GetAuditLogs)
		apiRouter.GET("/audit/self", middleware.DisableCache(), middleware.UserAuth(), controller.GetAuditLogs)
		clientActivityRoute := apiRouter.Group("/client-activity")
		clientActivityRoute.Use(middleware.DisableCache())
		{
			clientActivityRoute.POST("/workload-snapshot", middleware.UserAuth(), middleware.ClientWorkloadRateLimit(), controller.ClientActivityWorkloadSnapshot)
			clientActivityRoute.POST("/heartbeat", middleware.UserAuth(), middleware.ClientActivityRateLimit(), controller.ClientActivityHeartbeat)
			clientActivityRoute.GET("/summary", middleware.AdminAuth(), middleware.RequirePermission(authz.UserActivityRead), controller.GetClientActivitySummary)
			clientActivityRoute.GET("/sessions", middleware.AdminAuth(), middleware.RequirePermission(authz.UserActivityRead), controller.GetClientActivitySessions)
			clientActivityRoute.GET("/sessions/:id", middleware.AdminAuth(), middleware.RequirePermission(authz.UserActivityRead), controller.GetClientActivitySession)
		}

		apiRouter.GET("/media-operations", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.MediaOperationsRead), middleware.SearchRateLimit(), controller.GetMediaOperations)
		mediaConcurrency := apiRouter.Group("/media-concurrency", middleware.DisableCache())
		{
			mediaConcurrency.GET("", middleware.AdminAuth(), middleware.RequirePermission(authz.MediaOperationsRead), middleware.SearchRateLimit(), controller.GetMediaConcurrency)
			mediaConcurrency.PUT("", middleware.RootAuth(), middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("media-concurrency"), controller.SaveMediaConcurrency)
			mediaConcurrency.POST("/refresh", middleware.RootAuth(), middleware.SessionCookieOriginGuard(), middleware.UserCriticalRateLimit("media-concurrency-refresh"), controller.RefreshMediaConcurrency)
		}
		apiRouter.GET("/video-usage", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.VideoUsageRead), middleware.SearchRateLimit(), controller.GetVideoUsage)

		logRoute := apiRouter.Group("/log")
		logRoute.GET("/", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.GetAllLogs)
		logRoute.GET("/stat", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.GetLogsStat)
		logRoute.GET("/self/stat", middleware.UserAuth(), controller.GetLogsSelfStat)
		logRoute.GET("/channel_affinity_usage_cache", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.GetChannelAffinityUsageCacheStats)
		logRoute.GET("/search", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.SearchAllLogs)
		logRoute.GET("/self", middleware.UserAuth(), controller.GetUserLogs)
		logRoute.POST("/self/batch", middleware.DisableCache(), middleware.UserAuth(), controller.GetUserLogReceipts)
		logRoute.GET("/export", middleware.AdminAuth(), middleware.RequirePermission(authz.DiagnosticsRead), controller.ExportAllLogs)
		logRoute.GET("/self/export", middleware.UserAuth(), controller.ExportUserLogs)
		logRoute.GET("/self/search", middleware.UserAuth(), middleware.SearchRateLimit(), controller.SearchUserLogs)

		systemTaskRoute := apiRouter.Group("/system-task")
		systemTaskRoute.Use(middleware.RootAuth())
		{
			systemTaskRoute.POST("/log-cleanup", controller.CreateLogCleanupSystemTask)
			systemTaskRoute.GET("/list", controller.ListSystemTasks)
			systemTaskRoute.DELETE("/history", controller.DeleteSystemTaskHistory)
			systemTaskRoute.GET("/current", controller.GetCurrentSystemTask)
			systemTaskRoute.GET("/:task_id", controller.GetSystemTask)
		}
		systemInfoRoute := apiRouter.Group("/system-info")
		systemInfoRoute.Use(middleware.RootAuth())
		{
			systemInfoRoute.GET("/instances", controller.ListSystemInstances)
			systemInfoRoute.DELETE("/stale-instances", controller.DeleteStaleSystemInstances)
			systemInfoRoute.DELETE("/instances/:node_name", controller.DeleteStaleSystemInstance)
		}

		dataRoute := apiRouter.Group("/data")
		dataRoute.GET("/", middleware.AdminAuth(), middleware.RequirePermission(authz.OperationsRead), controller.GetAllQuotaDates)
		dataRoute.GET("/users", middleware.AdminAuth(), middleware.RequirePermission(authz.OperationsRead), controller.GetQuotaDatesByUser)
		dataRoute.GET("/self", middleware.UserAuth(), controller.GetUserQuotaDates)
		dataRoute.GET("/flow", middleware.AdminAuth(), middleware.RequirePermission(authz.OperationsRead), controller.GetAllFlowQuotaDates)
		dataRoute.GET("/flow/self", middleware.UserAuth(), controller.GetUserFlowQuotaDates)

		logRoute.Use(middleware.CORS(), middleware.CriticalRateLimit())
		{
			logRoute.GET("/token", middleware.TokenAuthReadOnly(), controller.GetLogByKey)
		}
		groupRoute := apiRouter.Group("/group")
		groupRoute.Use(middleware.AdminAuth())
		{
			groupRoute.GET("/", controller.GetGroups)
		}

		prefillGroupRoute := apiRouter.Group("/prefill_group")
		prefillGroupRoute.Use(middleware.AdminAuth())
		{
			prefillGroupRoute.GET("/", controller.GetPrefillGroups)
			prefillGroupRoute.POST("/", controller.CreatePrefillGroup)
			prefillGroupRoute.PUT("/", controller.UpdatePrefillGroup)
			prefillGroupRoute.DELETE("/:id", controller.DeletePrefillGroup)
		}

		mjRoute := apiRouter.Group("/mj")
		mjRoute.GET("/self", middleware.UserAuth(), controller.GetUserMidjourney)
		mjRoute.GET("/", middleware.AdminAuth(), controller.GetAllMidjourney)

		taskRoute := apiRouter.Group("/task")
		{
			taskRoute.GET("/self", middleware.UserAuth(), controller.GetUserTask)
			taskRoute.GET("", middleware.AdminAuth(), controller.GetAllTask)
			taskRoute.GET("/:task_id/artifacts", middleware.UserAuth(), controller.GetDashboardTaskArtifacts)
		}

		vendorRoute := apiRouter.Group("/vendors")
		vendorRoute.Use(middleware.AdminAuth())
		{
			vendorRoute.POST("/operations/preview", controller.PreviewVendorOperation)
			vendorRoute.POST("/operations", controller.ApplyVendorOperation)
			vendorRoute.GET("/", controller.GetAllVendors)
			vendorRoute.GET("/search", controller.SearchVendors)
			vendorRoute.GET("/:id", controller.GetVendorMeta)
			vendorRoute.POST("/", controller.CreateVendorMeta)
			vendorRoute.PUT("/", controller.UpdateVendorMeta)
			vendorRoute.DELETE("/:id", controller.DeleteVendorMeta)
		}

		modelsRoute := apiRouter.Group("/models")
		modelsRoute.Use(middleware.AdminAuth())
		{
			modelsRoute.GET("/sync_upstream/preview", controller.SyncUpstreamPreview)
			modelsRoute.POST("/sync_upstream", controller.SyncUpstreamModels)
			modelsRoute.POST("/delete", controller.BatchDeleteModelMeta)
			modelsRoute.GET("/missing", controller.GetMissingModels)
			modelsRoute.GET("/", controller.GetAllModelsMeta)
			modelsRoute.GET("/search", controller.SearchModelsMeta)
			modelsRoute.GET("/:id", controller.GetModelMeta)
			modelsRoute.POST("/", controller.CreateModelMeta)
			modelsRoute.PUT("/", controller.UpdateModelMeta)
			modelsRoute.DELETE("/:id", controller.DeleteModelMeta)
		}

		// Deployments (model deployment management)
		deploymentsRoute := apiRouter.Group("/deployments")
		deploymentsRoute.Use(middleware.AdminAuth())
		{
			deploymentsRoute.GET("/settings", controller.GetModelDeploymentSettings)
			deploymentsRoute.POST("/settings/test-connection", controller.TestIoNetConnection)
			deploymentsRoute.GET("/", controller.GetAllDeployments)
			deploymentsRoute.GET("/search", controller.SearchDeployments)
			deploymentsRoute.POST("/test-connection", controller.TestIoNetConnection)
			deploymentsRoute.GET("/hardware-types", controller.GetHardwareTypes)
			deploymentsRoute.GET("/locations", controller.GetLocations)
			deploymentsRoute.GET("/available-replicas", controller.GetAvailableReplicas)
			deploymentsRoute.POST("/price-estimation", controller.GetPriceEstimation)
			deploymentsRoute.GET("/check-name", controller.CheckClusterNameAvailability)
			deploymentsRoute.POST("/", controller.CreateDeployment)

			deploymentsRoute.GET("/:id", controller.GetDeployment)
			deploymentsRoute.GET("/:id/logs", controller.GetDeploymentLogs)
			deploymentsRoute.GET("/:id/containers", controller.ListDeploymentContainers)
			deploymentsRoute.GET("/:id/containers/:container_id", controller.GetContainerDetails)
			deploymentsRoute.PUT("/:id", controller.UpdateDeployment)
			deploymentsRoute.PUT("/:id/name", controller.UpdateDeploymentName)
			deploymentsRoute.POST("/:id/extend", controller.ExtendDeployment)
			deploymentsRoute.DELETE("/:id", controller.DeleteDeployment)
		}
	}
}
