package middleware

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
)

type accessTokenRuleKind int

const (
	// accessTokenRuleScope requires the token to carry scope.
	accessTokenRuleScope accessTokenRuleKind = iota + 1
	// accessTokenRuleAny accepts every valid scoped token; the handler applies
	// its own checks.
	accessTokenRuleAny
	// accessTokenRuleSession rejects every access token, legacy ones included.
	accessTokenRuleSession
)

type accessTokenRouteRule struct {
	kind  accessTokenRuleKind
	scope string
}

var (
	accessTokenAnyRule     = accessTokenRouteRule{kind: accessTokenRuleAny}
	accessTokenSessionRule = accessTokenRouteRule{kind: accessTokenRuleSession}
)

func accessTokenScopeRule(scope string) accessTokenRouteRule {
	return accessTokenRouteRule{kind: accessTokenRuleScope, scope: scope}
}

// accessTokenRouteRules declares the token rule of every dashboard route that
// is not guarded by RequirePermission, keyed by method and gin full path.
// Casbin-guarded routes declare themselves through
// DeclareAccessTokenPermissionRoute when they are registered.
var accessTokenRouteRules = map[string]accessTokenRouteRule{
	// Product workflows and sensitive administrator settings remain session-only.
	"DELETE /api/forum-management/comments/:comment_id":                                  accessTokenSessionRule,
	"DELETE /api/forum-management/posts/:post_id":                                        accessTokenSessionRule,
	"GET /api/community-demand-management/config":                                        accessTokenSessionRule,
	"GET /api/community-demand-management/orders":                                        accessTokenSessionRule,
	"GET /api/community-demand-management/orders/:id":                                    accessTokenSessionRule,
	"GET /api/community-demand-management/orders/:id/audit":                              accessTokenSessionRule,
	"GET /api/community-demand-management/orders/:id/messages":                           accessTokenSessionRule,
	"GET /api/community-demand-management/uploads/:upload_id":                            accessTokenSessionRule,
	"GET /api/demand-management/customer-profiles":                                       accessTokenSessionRule,
	"GET /api/demand-management/email-notifications/config":                              accessTokenSessionRule,
	"GET /api/demand-management/email-notifications/deliveries":                          accessTokenSessionRule,
	"GET /api/demand-management/email-notifications/test-receipts/:client_action_id":     accessTokenSessionRule,
	"GET /api/demand-management/service-media/uploads/:upload_id":                        accessTokenSessionRule,
	"GET /api/demand-management/service-profiles":                                        accessTokenSessionRule,
	"GET /api/demand-management/service-profiles/:profile_id/media":                      accessTokenSessionRule,
	"GET /api/demand-showcase-management":                                                accessTokenSessionRule,
	"GET /api/demand-showcase-management/:showcase_id":                                   accessTokenSessionRule,
	"GET /api/demand-showcase-management/uploads/:upload_id":                             accessTokenSessionRule,
	"GET /api/forum-management/audit":                                                    accessTokenSessionRule,
	"GET /api/forum-management/comments":                                                 accessTokenSessionRule,
	"GET /api/forum-management/config":                                                   accessTokenSessionRule,
	"GET /api/forum-management/posts":                                                    accessTokenSessionRule,
	"GET /api/forum-management/posts/:post_id":                                           accessTokenSessionRule,
	"GET /api/option/model_catalog":                                                      accessTokenSessionRule,
	"GET /api/option/model_catalog/parameter_review":                                     accessTokenSessionRule,
	"GET /api/option/phone_login_grants":                                                 accessTokenSessionRule,
	"GET /api/product/community-demands/config":                                          accessTokenSessionRule,
	"GET /api/product/community-demands/listings":                                        accessTokenSessionRule,
	"GET /api/product/community-demands/listings/:id":                                    accessTokenSessionRule,
	"GET /api/product/community-demands/orders":                                          accessTokenSessionRule,
	"GET /api/product/community-demands/orders/:id":                                      accessTokenSessionRule,
	"GET /api/product/community-demands/orders/:id/messages":                             accessTokenSessionRule,
	"GET /api/product/community-demands/uploads/:upload_id":                              accessTokenSessionRule,
	"GET /api/product/demands/service-profiles":                                          accessTokenSessionRule,
	"GET /api/product/demands/service-profiles/:profile_id/media":                        accessTokenSessionRule,
	"GET /api/product/forum/config":                                                      accessTokenSessionRule,
	"GET /api/product/forum/me/comments":                                                 accessTokenSessionRule,
	"GET /api/product/forum/me/posts":                                                    accessTokenSessionRule,
	"GET /api/product/forum/notifications":                                               accessTokenSessionRule,
	"GET /api/product/forum/notifications/unread":                                        accessTokenSessionRule,
	"GET /api/product/forum/posts":                                                       accessTokenSessionRule,
	"GET /api/product/forum/posts/:post_id":                                              accessTokenSessionRule,
	"GET /api/product/forum/posts/:post_id/comments":                                     accessTokenSessionRule,
	"GET /api/product/forum/posts/:post_id/comments/:comment_id":                         accessTokenSessionRule,
	"GET /api/product/forum/profile":                                                     accessTokenSessionRule,
	"GET /api/product/forum/profile/avatar/uploads/:upload_id":                           accessTokenSessionRule,
	"GET /api/product/forum/receipts":                                                    accessTokenSessionRule,
	"GET /api/product/forum/uploads/:upload_id":                                          accessTokenSessionRule,
	"PATCH /api/product/forum/profile":                                                   accessTokenSessionRule,
	"POST /api/community-demand-management/attachments/:attachment_id/link":              accessTokenSessionRule,
	"POST /api/community-demand-management/orders":                                       accessTokenSessionRule,
	"POST /api/community-demand-management/orders/:id/actions":                           accessTokenSessionRule,
	"POST /api/community-demand-management/orders/:id/messages":                          accessTokenSessionRule,
	"POST /api/community-demand-management/orders/:id/read":                              accessTokenSessionRule,
	"POST /api/community-demand-management/uploads":                                      accessTokenSessionRule,
	"POST /api/community-demand-management/uploads/:upload_id/complete":                  accessTokenSessionRule,
	"POST /api/demand-management/:id/messages":                                           accessTokenSessionRule,
	"POST /api/demand-management/:id/read":                                               accessTokenSessionRule,
	"POST /api/demand-management/customer-profiles":                                      accessTokenSessionRule,
	"POST /api/demand-management/email-notifications/test":                               accessTokenSessionRule,
	"POST /api/demand-management/profile-import":                                         accessTokenSessionRule,
	"POST /api/demand-management/profile-presets":                                        accessTokenSessionRule,
	"POST /api/demand-management/service-media/uploads":                                  accessTokenSessionRule,
	"POST /api/demand-management/service-media/uploads/:upload_id/complete":              accessTokenSessionRule,
	"POST /api/demand-management/service-profiles":                                       accessTokenSessionRule,
	"POST /api/demand-management/service-profiles/:profile_id/media/:attachment_id/link": accessTokenSessionRule,
	"POST /api/demand-showcase-management":                                               accessTokenSessionRule,
	"POST /api/demand-showcase-management/uploads":                                       accessTokenSessionRule,
	"POST /api/demand-showcase-management/uploads/:upload_id/complete":                   accessTokenSessionRule,
	"POST /api/forum-management/attachments/:attachment_id/link":                         accessTokenSessionRule,
	"POST /api/forum-management/posts":                                                   accessTokenSessionRule,
	"POST /api/option/model_catalog/publish":                                             accessTokenSessionRule,
	"POST /api/option/phone_login_grants":                                                accessTokenSessionRule,
	"POST /api/product/community-demands/attachments/:attachment_id/link":                accessTokenSessionRule,
	"POST /api/product/community-demands/orders":                                         accessTokenSessionRule,
	"POST /api/product/community-demands/orders/:id/accept":                              accessTokenSessionRule,
	"POST /api/product/community-demands/orders/:id/actions":                             accessTokenSessionRule,
	"POST /api/product/community-demands/orders/:id/messages":                            accessTokenSessionRule,
	"POST /api/product/community-demands/orders/:id/read":                                accessTokenSessionRule,
	"POST /api/product/community-demands/uploads":                                        accessTokenSessionRule,
	"POST /api/product/community-demands/uploads/:upload_id/complete":                    accessTokenSessionRule,
	"POST /api/product/demands/service-profiles/:profile_id/media/:attachment_id/link":   accessTokenSessionRule,
	"POST /api/product/forum/attachments/:attachment_id/link":                            accessTokenSessionRule,
	"POST /api/product/forum/notifications/read":                                         accessTokenSessionRule,
	"POST /api/product/forum/posts":                                                      accessTokenSessionRule,
	"POST /api/product/forum/posts/:post_id/comments":                                    accessTokenSessionRule,
	"POST /api/product/forum/profile/avatar/uploads":                                     accessTokenSessionRule,
	"POST /api/product/forum/profile/avatar/uploads/:upload_id/complete":                 accessTokenSessionRule,
	"POST /api/product/forum/uploads":                                                    accessTokenSessionRule,
	"POST /api/product/forum/uploads/:upload_id/complete":                                accessTokenSessionRule,
	"PUT /api/community-demand-management/config":                                        accessTokenSessionRule,
	"PUT /api/community-demand-management/uploads/:upload_id/content":                    accessTokenSessionRule,
	"PUT /api/demand-management/customer-profiles/:profile_id":                           accessTokenSessionRule,
	"PUT /api/demand-management/email-notifications/config":                              accessTokenSessionRule,
	"PUT /api/demand-management/service-media/uploads/:upload_id/chunks":                 accessTokenSessionRule,
	"PUT /api/demand-management/service-profiles/:profile_id":                            accessTokenSessionRule,
	"PUT /api/demand-management/service-profiles/:profile_id/media":                      accessTokenSessionRule,
	"PUT /api/demand-showcase-management/:showcase_id":                                   accessTokenSessionRule,
	"PUT /api/demand-showcase-management/uploads/:upload_id/chunks":                      accessTokenSessionRule,
	"PUT /api/forum-management/comments/:comment_id/review":                              accessTokenSessionRule,
	"PUT /api/forum-management/config":                                                   accessTokenSessionRule,
	"PUT /api/forum-management/posts/:post_id/review":                                    accessTokenSessionRule,
	"PUT /api/option/model_catalog/draft":                                                accessTokenSessionRule,
	"PUT /api/product/community-demands/uploads/:upload_id/content":                      accessTokenSessionRule,
	"PUT /api/product/forum/posts/:post_id/like":                                         accessTokenSessionRule,
	"PUT /api/product/forum/profile/avatar":                                              accessTokenSessionRule,
	"PUT /api/product/forum/profile/avatar/uploads/:upload_id/chunks":                    accessTokenSessionRule,
	"PUT /api/product/forum/uploads/:upload_id/chunks":                                   accessTokenSessionRule,

	// Demand messages and staff operations require a live interactive session.
	"GET /api/product/demands":                                    accessTokenSessionRule,
	"GET /api/product/demands/unread":                             accessTokenSessionRule,
	"GET /api/product/demands/:id":                                accessTokenSessionRule,
	"GET /api/product/demands/:id/messages":                       accessTokenSessionRule,
	"POST /api/product/demands/:id/messages":                      accessTokenSessionRule,
	"POST /api/product/demands/:id/read":                          accessTokenSessionRule,
	"POST /api/product/demands/:id/actions":                       accessTokenSessionRule,
	"GET /api/product/demands/config":                             accessTokenSessionRule,
	"GET /api/product/demands/engineers":                          accessTokenSessionRule,
	"POST /api/product/demands":                                   accessTokenSessionRule,
	"POST /api/product/demands/uploads":                           accessTokenSessionRule,
	"GET /api/product/demands/uploads/:upload_id":                 accessTokenSessionRule,
	"PUT /api/product/demands/uploads/:upload_id/chunks":          accessTokenSessionRule,
	"POST /api/product/demands/uploads/:upload_id/complete":       accessTokenSessionRule,
	"POST /api/product/demands/attachments/:attachment_id/link":   accessTokenSessionRule,
	"GET /api/engineer/demands":                                   accessTokenSessionRule,
	"GET /api/engineer/demands/unread":                            accessTokenSessionRule,
	"GET /api/engineer/demands/:id":                               accessTokenSessionRule,
	"GET /api/engineer/demands/:id/messages":                      accessTokenSessionRule,
	"POST /api/engineer/demands/:id/messages":                     accessTokenSessionRule,
	"POST /api/engineer/demands/:id/read":                         accessTokenSessionRule,
	"POST /api/engineer/demands/:id/actions":                      accessTokenSessionRule,
	"POST /api/engineer/demands/heartbeat":                        accessTokenSessionRule,
	"GET /api/demand-management":                                  accessTokenSessionRule,
	"GET /api/demand-management/config":                           accessTokenSessionRule,
	"PUT /api/demand-management/config":                           accessTokenSessionRule,
	"GET /api/demand-management/engineers":                        accessTokenSessionRule,
	"POST /api/demand-management/engineers":                       accessTokenSessionRule,
	"PUT /api/demand-management/engineers/:engineer_id":           accessTokenSessionRule,
	"GET /api/demand-management/:id":                              accessTokenSessionRule,
	"GET /api/demand-management/:id/messages":                     accessTokenSessionRule,
	"GET /api/demand-management/:id/audit":                        accessTokenSessionRule,
	"POST /api/demand-management/:id/actions":                     accessTokenSessionRule,
	"POST /api/demand-management/uploads":                         accessTokenSessionRule,
	"GET /api/demand-management/uploads/:upload_id":               accessTokenSessionRule,
	"PUT /api/demand-management/uploads/:upload_id/chunks":        accessTokenSessionRule,
	"POST /api/demand-management/uploads/:upload_id/complete":     accessTokenSessionRule,
	"POST /api/demand-management/attachments/:attachment_id/link": accessTokenSessionRule,
	// Preview configuration and questionnaire registrations remain interactive-only.
	"GET /api/ycapi/catalog":                 accessTokenSessionRule,
	"GET /api/ycapi/configuration":           accessTokenSessionRule,
	"POST /api/ycapi/quote-preview":          accessTokenSessionRule,
	"GET /api/user/onboarding-survey-config": accessTokenSessionRule,
	"PUT /api/user/onboarding-survey-config": accessTokenSessionRule,
	"GET /api/user/onboarding-surveys":       accessTokenSessionRule,
	// Customer support configuration requires an interactive administrator session.
	"GET /api/announcements":            accessTokenSessionRule,
	"PUT /api/announcements":            accessTokenSessionRule,
	"GET /api/announcements/top-banner": accessTokenSessionRule,
	"PUT /api/announcements/top-banner": accessTokenSessionRule,
	"POST /api/customer-service/assets": accessTokenSessionRule,
	"GET /api/customer-service":         accessTokenSessionRule,
	"PUT /api/customer-service":         accessTokenSessionRule,
	// Client presence and its administration require an interactive login.
	"POST /api/client-activity/workload-snapshot": accessTokenSessionRule,
	"POST /api/client-activity/heartbeat":         accessTokenSessionRule,
	"GET /api/client-activity/summary":            accessTokenSessionRule,
	"GET /api/client-activity/sessions":           accessTokenSessionRule,
	"GET /api/client-activity/sessions/:id":       accessTokenSessionRule,
	"POST /api/client-errors":                     accessTokenSessionRule,
	"GET /api/client-errors":                      accessTokenSessionRule,
	"GET /api/media-operations":                   accessTokenSessionRule,
	"GET /api/media-concurrency":                  accessTokenSessionRule,
	"PUT /api/media-concurrency":                  accessTokenSessionRule,
	"POST /api/media-concurrency/refresh":         accessTokenSessionRule,
	"GET /api/video-usage":                        accessTokenSessionRule,
	// Creation operations require an administrator browser session, including for legacy tokens.
	"GET /api/creation/admin/content": accessTokenSessionRule,
	"PUT /api/creation/admin/content": accessTokenSessionRule,
	"POST /api/creation/admin/assets": accessTokenSessionRule,
	// Client model display preferences are changed through an administrator login.
	"GET /api/client-model-config":                accessTokenSessionRule,
	"PUT /api/client-model-config":                accessTokenSessionRule,
	"GET /api/client-model-config/models":         accessTokenSessionRule,
	"GET /api/client-model-config/media-defaults": accessTokenSessionRule,
	"PUT /api/client-model-config/media-defaults": accessTokenSessionRule,
	"GET /api/client-model-config/presentation":   accessTokenSessionRule,
	"PUT /api/client-model-config/presentation":   accessTokenSessionRule,
	// Operational finance is managed interactively. Existing AdminAuth/RootAuth
	// still decides the role; neither legacy nor scoped tokens grant this access.
	"GET /api/balance-ledger/":         accessTokenSessionRule,
	"GET /api/model-profit/":           accessTokenSessionRule,
	"GET /api/model-profit/cost-rules": accessTokenSessionRule,
	"GET /api/model-pricebook":         accessTokenSessionRule,
	"PUT /api/model-profit/cost-rules": accessTokenSessionRule,
	"GET /api/operations/overview":     accessTokenSessionRule,
	"GET /api/operations/server-load":  accessTokenSessionRule,
	"GET /api/upstream-topup/":         accessTokenSessionRule,
	"POST /api/upstream-topup/":        accessTokenSessionRule,
	"PUT /api/upstream-topup/:id":      accessTokenSessionRule,
	"DELETE /api/upstream-topup/:id":   accessTokenSessionRule,
	"POST /api/wechat/reconcile":       accessTokenSessionRule,

	// router/api-router.go: top level
	"GET /api/models":                     accessTokenScopeRule("profile:read"),
	"GET /api/status/test":                accessTokenScopeRule("log:read"),
	"GET /api/pricing":                    accessTokenAnyRule,
	"GET /api/perf-metrics/summary":       accessTokenAnyRule,
	"GET /api/perf-metrics":               accessTokenAnyRule,
	"GET /api/rankings":                   accessTokenAnyRule,
	"POST /api/oauth/state":               accessTokenSessionRule,
	"POST /api/oauth/email/bind/start":    accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind/resend":   accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind":          accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/wechat/bind":         accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/telegram/bind/start": accessTokenSessionRule,
	"GET /api/oauth/:provider":            accessTokenSessionRule,
	"GET /api/verify/methods":             accessTokenAnyRule,
	"POST /api/verify":                    accessTokenAnyRule,

	// router/api-router.go: /api/user (self)
	"GET /api/user/onboarding-survey":              accessTokenSessionRule,
	"POST /api/user/onboarding-survey":             accessTokenSessionRule,
	"POST /api/user/onboarding-survey/defer":       accessTokenSessionRule,
	"GET /api/user/sessions":                       accessTokenSessionRule,
	"DELETE /api/user/sessions/:sid":               accessTokenSessionRule,
	"POST /api/user/sessions/revoke-others":        accessTokenSessionRule,
	"GET /api/user/self/groups":                    accessTokenScopeRule("profile:read"),
	"GET /api/user/self":                           accessTokenScopeRule("profile:read"),
	"GET /api/user/models":                         accessTokenScopeRule("profile:read"),
	"PUT /api/user/self":                           accessTokenScopeRule("profile:write"),
	"DELETE /api/user/self":                        accessTokenScopeRule("account_security:write"),
	"GET /api/user/access_tokens":                  accessTokenSessionRule,
	"GET /api/user/access_tokens/catalog":          accessTokenSessionRule,
	"GET /api/user/access_tokens/scopes":           accessTokenSessionRule,
	"POST /api/user/access_tokens":                 accessTokenSessionRule,
	"PATCH /api/user/access_tokens/:id":            accessTokenSessionRule,
	"DELETE /api/user/access_tokens/:id":           accessTokenSessionRule,
	"DELETE /api/user/access_tokens/legacy":        accessTokenSessionRule,
	"GET /api/user/passkey":                        accessTokenScopeRule("account_security:read"),
	"POST /api/user/passkey/register/begin":        accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/register/finish":       accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/verify/begin":          accessTokenAnyRule,
	"POST /api/user/passkey/verify/finish":         accessTokenAnyRule,
	"DELETE /api/user/passkey":                     accessTokenScopeRule("account_security:write"),
	"GET /api/user/aff":                            accessTokenScopeRule("wallet:read"),
	"GET /api/user/topup/info":                     accessTokenScopeRule("wallet:read"),
	"GET /api/user/wechat/order":                   accessTokenScopeRule("wallet:read"),
	"POST /api/user/wechat/native":                 accessTokenScopeRule("wallet:write"),
	"GET /api/user/topup/self":                     accessTokenScopeRule("wallet:read"),
	"POST /api/user/topup":                         accessTokenScopeRule("wallet:write"),
	"POST /api/user/pay":                           accessTokenScopeRule("wallet:write"),
	"POST /api/user/amount":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/stripe/pay":                    accessTokenScopeRule("wallet:write"),
	"POST /api/user/stripe/amount":                 accessTokenScopeRule("wallet:read"),
	"POST /api/user/creem/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo/amount":                  accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo-pancake/amount":          accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo-pancake/pay":             accessTokenScopeRule("wallet:write"),
	"POST /api/user/aff_transfer":                  accessTokenScopeRule("wallet:write"),
	"PUT /api/user/setting":                        accessTokenScopeRule("profile:write"),
	"GET /api/user/2fa/status":                     accessTokenScopeRule("account_security:read"),
	"POST /api/user/2fa/setup":                     accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/enable":                    accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/disable":                   accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/backup_codes":              accessTokenScopeRule("account_security:write"),
	"GET /api/user/checkin":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/checkin":                       accessTokenScopeRule("wallet:write"),
	"GET /api/user/oauth/bindings":                 accessTokenScopeRule("account_security:read"),
	"DELETE /api/user/oauth/bindings/:provider_id": accessTokenScopeRule("account_security:write"),

	// router/api-router.go: /api/user (admin)
	"GET /api/user/":                                   accessTokenScopeRule("user:read"),
	"GET /api/user/topup":                              accessTokenScopeRule("billing:read"),
	"POST /api/user/topup/complete":                    accessTokenScopeRule("billing:write"),
	"GET /api/user/search":                             accessTokenScopeRule("user:read"),
	"GET /api/user/:id/oauth/bindings":                 accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/oauth/bindings/:provider_id": accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/bindings/:binding_type":      accessTokenScopeRule("user:write"),
	"GET /api/user/:id":                                accessTokenScopeRule("user:read"),
	"POST /api/user/":                                  accessTokenScopeRule("user:write"),
	"POST /api/user/manage":                            accessTokenScopeRule("user:write"),
	"PUT /api/user/":                                   accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id":                             accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/reset_passkey":               accessTokenScopeRule("user:write"),
	"GET /api/user/2fa/stats":                          accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/2fa":                         accessTokenScopeRule("user:write"),

	// router/api-router.go: /api/subscription
	"GET /api/subscription/plans":                                    accessTokenScopeRule("wallet:read"),
	"GET /api/subscription/self":                                     accessTokenScopeRule("wallet:read"),
	"PUT /api/subscription/self/preference":                          accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/balance/pay":                             accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/epay/pay":                                accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/stripe/pay":                              accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/creem/pay":                               accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/waffo-pancake/pay":                       accessTokenScopeRule("wallet:write"),
	"GET /api/subscription/admin/plans":                              accessTokenScopeRule("billing:read"),
	"POST /api/subscription/admin/plans":                             accessTokenScopeRule("billing:write"),
	"PUT /api/subscription/admin/plans/:id":                          accessTokenScopeRule("billing:write"),
	"PATCH /api/subscription/admin/plans/:id":                        accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/bind":                              accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/plans/:id/subscriptions/reset":     accessTokenScopeRule("billing:write"),
	"GET /api/subscription/admin/users/:id/subscriptions":            accessTokenScopeRule("billing:read"),
	"POST /api/subscription/admin/users/:id/subscriptions":           accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/users/:id/subscriptions/reset":     accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/user_subscriptions/:id/invalidate": accessTokenScopeRule("billing:write"),
	"DELETE /api/subscription/admin/user_subscriptions/:id":          accessTokenScopeRule("billing:write"),

	// router/api-router.go: /api/option
	"GET /api/option/":                                           accessTokenScopeRule("option:read"),
	"GET /api/option/model_capacity":                             accessTokenScopeRule("option:read"),
	"PUT /api/option/model_capacity":                             accessTokenScopeRule("option:write"),
	"GET /api/option/model_capacity/catalog":                     accessTokenScopeRule("option:read"),
	"PATCH /api/option/model_capacity":                           accessTokenScopeRule("option:write"),
	"GET /api/option/request_policy":                             accessTokenScopeRule("option:read"),
	"PATCH /api/option/request_policy":                           accessTokenScopeRule("option:write"),
	"PUT /api/option/":                                           accessTokenScopeRule("option:write"),
	"PUT /api/option/passkey/domains":                            accessTokenScopeRule("option:write"),
	"GET /api/option/model_pricing":                              accessTokenScopeRule("option:read"),
	"GET /api/option/model_pricing/issues":                       accessTokenScopeRule("option:read"),
	"PATCH /api/option/model_pricing":                            accessTokenScopeRule("option:write"),
	"POST /api/option/model_pricing/convert":                     accessTokenScopeRule("option:read"),
	"POST /api/option/model_pricing/preview":                     accessTokenScopeRule("option:read"),
	"POST /api/option/payment_compliance":                        accessTokenSessionRule,
	"GET /api/option/channel_affinity_cache":                     accessTokenScopeRule("option:read"),
	"DELETE /api/option/channel_affinity_cache":                  accessTokenScopeRule("option:write"),
	"POST /api/option/rest_model_ratio":                          accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/catalog":                      accessTokenScopeRule("option:read"),
	"POST /api/option/waffo-pancake/pair":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/save":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/subscription-product":        accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/subscription-product-options": accessTokenScopeRule("option:read"),

	// router/api-router.go: /api/custom-oauth-provider, /api/ratio_sync
	"POST /api/custom-oauth-provider/discovery": accessTokenScopeRule("option:write"),
	"GET /api/custom-oauth-provider/":           accessTokenScopeRule("option:read"),
	"GET /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:read"),
	"POST /api/custom-oauth-provider/":          accessTokenScopeRule("option:write"),
	"PUT /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:write"),
	"DELETE /api/custom-oauth-provider/:id":     accessTokenScopeRule("option:write"),
	"GET /api/ratio_sync/channels":              accessTokenScopeRule("option:read"),
	"POST /api/ratio_sync/fetch":                accessTokenScopeRule("option:write"),

	// router/api-router.go: /api/performance, /api/system-task, /api/system-info
	"GET /api/performance/stats":                   accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/disk_cache":           accessTokenScopeRule("ops:write"),
	"POST /api/performance/reset_stats":            accessTokenScopeRule("ops:write"),
	"POST /api/performance/gc":                     accessTokenScopeRule("ops:write"),
	"GET /api/performance/logs":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/logs":                 accessTokenScopeRule("ops:write"),
	"POST /api/system-task/log-cleanup":            accessTokenScopeRule("ops:write"),
	"GET /api/system-task/list":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/system-task/history":              accessTokenScopeRule("ops:write"),
	"GET /api/system-task/current":                 accessTokenScopeRule("ops:read"),
	"GET /api/system-task/:task_id":                accessTokenScopeRule("ops:read"),
	"GET /api/system-info/instances":               accessTokenScopeRule("ops:read"),
	"GET /api/system-info/sync":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/system-info/stale-instances":      accessTokenScopeRule("ops:write"),
	"DELETE /api/system-info/instances/:node_name": accessTokenScopeRule("ops:write"),

	// router/api-router.go: /api/plugin/task
	"GET /api/plugin/task":                           accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task":                          accessTokenScopeRule("plugin:write"),
	"PUT /api/plugin/task":                           accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/runtime/status":            accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:read"),
	"PUT /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/:key":                      accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/icon":                 accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/versions":             accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task/:key/activate":            accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/status":              accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/dryrun":              accessTokenScopeRule("plugin:write"),
	"DELETE /api/plugin/task/:key/versions/:version": accessTokenScopeRule("plugin:write"),
	// router/api-router.go: /api/request_plugin
	"PUT /api/request_plugin/instances": accessTokenScopeRule("plugin:write"),
	"POST /api/request_plugin/dry_run":  accessTokenScopeRule("plugin:write"),

	// router/channel-router.go: the key route is RootAuth, not Casbin-guarded.
	"POST /api/channel/:id/key": accessTokenScopeRule(service.AccessTokenScopeOf(authz.ChannelSecretView)),

	// router/authz-router.go
	"GET /api/authz/catalog": accessTokenScopeRule("user:read"),

	// router/api-router.go: /api/token
	"GET /api/token/":            accessTokenScopeRule("api_key:read"),
	"GET /api/token/search":      accessTokenScopeRule("api_key:read"),
	"GET /api/token/auto-groups": accessTokenScopeRule("api_key:read"),
	"GET /api/token/:id":         accessTokenScopeRule("api_key:read"),
	"POST /api/token/:id/key":    accessTokenScopeRule("api_key:reveal"),
	"POST /api/token/":           accessTokenScopeRule("api_key:write"),
	"PUT /api/token/":            accessTokenScopeRule("api_key:write"),
	"DELETE /api/token/:id":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch/keys": accessTokenScopeRule("api_key:reveal"),

	// router/api-router.go: /api/redemption
	"GET /api/redemption/":           accessTokenScopeRule("redemption:read"),
	"GET /api/redemption/search":     accessTokenScopeRule("redemption:read"),
	"GET /api/redemption/:id":        accessTokenScopeRule("redemption:read"),
	"POST /api/redemption/":          accessTokenScopeRule("redemption:write"),
	"POST /api/redemption/batch":     accessTokenScopeRule("redemption:write"),
	"PUT /api/redemption/":           accessTokenScopeRule("redemption:write"),
	"DELETE /api/redemption/invalid": accessTokenScopeRule("redemption:write"),
	"DELETE /api/redemption/:id":     accessTokenScopeRule("redemption:write"),

	// router/api-router.go: /api/audit, /api/log, /api/data
	"GET /api/audit/self":                       accessTokenScopeRule("usage:read"),
	"GET /api/log/":                             accessTokenScopeRule("log:read"),
	"GET /api/log/stat":                         accessTokenScopeRule("log:read"),
	"GET /api/log/self/stat":                    accessTokenScopeRule("usage:read"),
	"GET /api/log/channel_affinity_usage_cache": accessTokenScopeRule("log:read"),
	"GET /api/log/search":                       accessTokenScopeRule("log:read"),
	"GET /api/log/self":                         accessTokenScopeRule("usage:read"),
	"POST /api/log/self/batch":                  accessTokenScopeRule("usage:read"),
	"GET /api/log/self/search":                  accessTokenScopeRule("usage:read"),
	"GET /api/log/export":                       accessTokenScopeRule("log:read"),
	"GET /api/log/self/export":                  accessTokenScopeRule("usage:read"),
	"GET /api/data/":                            accessTokenScopeRule("log:read"),
	"GET /api/data/perf-metrics/summary":        accessTokenScopeRule("log:read"),
	"GET /api/data/users":                       accessTokenScopeRule("log:read"),
	"GET /api/data/self":                        accessTokenScopeRule("usage:read"),
	"GET /api/data/flow":                        accessTokenScopeRule("log:read"),
	"GET /api/data/flow/self":                   accessTokenScopeRule("usage:read"),

	// router/api-router.go: /api/group, /api/prefill_group
	"GET /api/group/":               accessTokenScopeRule("group:read"),
	"GET /api/prefill_group/":       accessTokenScopeRule("group:read"),
	"POST /api/prefill_group/":      accessTokenScopeRule("group:write"),
	"PUT /api/prefill_group/":       accessTokenScopeRule("group:write"),
	"DELETE /api/prefill_group/:id": accessTokenScopeRule("group:write"),

	// router/api-router.go: /api/mj, /api/task
	"GET /api/mj/self":                 accessTokenScopeRule("usage:read"),
	"GET /api/mj/":                     accessTokenScopeRule("log:read"),
	"GET /api/task/self":               accessTokenScopeRule("usage:read"),
	"GET /api/task":                    accessTokenScopeRule("log:read"),
	"GET /api/task/:task_id/artifacts": accessTokenScopeRule("usage:read"),

	// router/api-router.go: /api/vendors, /api/models (admin)
	"POST /api/vendors/operations/preview":  accessTokenScopeRule("model:read"),
	"POST /api/vendors/operations":          accessTokenScopeRule("model:write"),
	"GET /api/vendors/":                     accessTokenScopeRule("model:read"),
	"GET /api/vendors/search":               accessTokenScopeRule("model:read"),
	"GET /api/vendors/:id":                  accessTokenScopeRule("model:read"),
	"POST /api/vendors/":                    accessTokenScopeRule("model:write"),
	"PUT /api/vendors/":                     accessTokenScopeRule("model:write"),
	"DELETE /api/vendors/:id":               accessTokenScopeRule("model:write"),
	"GET /api/models/sync_upstream/preview": accessTokenScopeRule("model:read"),
	"POST /api/models/sync_upstream":        accessTokenScopeRule("model:write"),
	"POST /api/models/delete":               accessTokenScopeRule("model:write"),
	"GET /api/models/missing":               accessTokenScopeRule("model:read"),
	"GET /api/models/square_usage":          accessTokenScopeRule("log:read"),
	"GET /api/models/":                      accessTokenScopeRule("model:read"),
	"GET /api/models/search":                accessTokenScopeRule("model:read"),
	"GET /api/models/:id":                   accessTokenScopeRule("model:read"),
	"POST /api/models/":                     accessTokenScopeRule("model:write"),
	"PUT /api/models/":                      accessTokenScopeRule("model:write"),
	"DELETE /api/models/:id":                accessTokenScopeRule("model:write"),

	// router/api-router.go: /api/deployments
	"GET /api/deployments/settings":                     accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/settings/test-connection":    accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/":                             accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/search":                       accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/test-connection":             accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/hardware-types":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/locations":                    accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/available-replicas":           accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/price-estimation":            accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/check-name":                   accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/":                            accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/:id":                          accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/logs":                     accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers/:container_id": accessTokenScopeRule("deployment:read"),
	"PUT /api/deployments/:id":                          accessTokenScopeRule("deployment:write"),
	"PUT /api/deployments/:id/name":                     accessTokenScopeRule("deployment:write"),
	"POST /api/deployments/:id/extend":                  accessTokenScopeRule("deployment:write"),
	"DELETE /api/deployments/:id":                       accessTokenScopeRule("deployment:write"),

	// router/relay-router.go
	"POST /pg/chat/completions": accessTokenSessionRule,
}

var (
	permissionRouteRulesMu sync.RWMutex
	permissionRouteRules   = map[string]accessTokenRouteRule{}
)

// DeclareAccessTokenPermissionRoute records that the Casbin permission guarding
// a route is also the token scope it requires. It runs while routes are
// registered and panics on conflicting declarations.
func DeclareAccessTokenPermissionRoute(method, fullPath string, permission authz.Permission) {
	key := method + " " + fullPath
	rule := accessTokenScopeRule(service.AccessTokenScopeOf(permission))
	if _, ok := accessTokenRouteRules[key]; ok {
		panic(fmt.Sprintf("access token route %s is declared twice", key))
	}
	permissionRouteRulesMu.Lock()
	defer permissionRouteRulesMu.Unlock()
	if existing, ok := permissionRouteRules[key]; ok && existing != rule {
		panic(fmt.Sprintf("access token route %s is declared with %s and %s", key, existing.scope, rule.scope))
	}
	permissionRouteRules[key] = rule
}

// AccessTokenRouteRule returns the rule for "METHOD /full/path".
func AccessTokenRouteRule(key string) (accessTokenRouteRule, bool) {
	if rule, ok := accessTokenRouteRules[key]; ok {
		return rule, true
	}
	permissionRouteRulesMu.RLock()
	defer permissionRouteRulesMu.RUnlock()
	rule, ok := permissionRouteRules[key]
	return rule, ok
}

// AccessTokenRouteRuleKeys lists every declared route key, sorted.
func AccessTokenRouteRuleKeys() []string {
	permissionRouteRulesMu.RLock()
	keys := slices.Collect(maps.Keys(permissionRouteRules))
	permissionRouteRulesMu.RUnlock()
	keys = slices.AppendSeq(keys, maps.Keys(accessTokenRouteRules))
	slices.Sort(keys)
	return keys
}

// Scope returns the token scope the rule requires, or "" for any/session rules.
func (rule accessTokenRouteRule) Scope() string {
	return rule.scope
}

// Kind names the rule category: "scope", "any" or "session".
func (rule accessTokenRouteRule) Kind() string {
	switch rule.kind {
	case accessTokenRuleScope:
		return "scope"
	case accessTokenRuleAny:
		return "any"
	case accessTokenRuleSession:
		return "session"
	}
	return ""
}
