package i18n

// Durable video queue responses retain separate, localizable failure reasons.
const (
	MsgVideoQueueInvalidRequest     = "video_queue.invalid_request"
	MsgVideoQueueUnavailable        = "video_queue.unavailable"
	MsgVideoQueueConflict           = "video_queue.conflict"
	MsgVideoQueueFull               = "video_queue.full"
	MsgVideoQueueCreateRate         = "video_queue.create_rate"
	MsgVideoQueueDisabled           = "video_queue.disabled"
	MsgVideoQueueNotFound           = "video_queue.not_found"
	MsgVideoQueueAlreadyDispatching = "video_queue.already_dispatching"
)

// Free video estimate errors never include provider responses.
const (
	MsgVideoQuoteInvalidRequest = "video_quote.invalid_request"
	MsgVideoQuoteUnavailable    = "video_quote.unavailable"
	MsgVideoQuoteAccessDenied   = "video_quote.access_denied"
	MsgVideoQuoteInvalidAPIKey  = "video_quote.invalid_api_key"
)

// Message keys of i18n/locales/*.yaml, for text the backend translates itself:
// errors returned to AI clients, emails and notifications. Web console messages
// are not listed here; the web console translates them (see common.Message).

// Errors returned to AI clients
const (
	MsgDatabaseError          = "common.database_error"
	MsgAuthUserBanned         = "auth.user_banned"
	MsgTokenGetInfoFailed     = "token.get_info_failed"
	MsgTokenInvalid           = "token.invalid"
	MsgTokenNotProvided       = "token.not_provided"
	MsgTokenStatusUnavailable = "token.status_unavailable"

	MsgAuthClientIPUnresolved     = "auth.client_ip_unresolved"
	MsgAuthTokenIPNotAllowed      = "auth.token_ip_not_allowed"
	MsgAuthTokenGroupForbidden    = "auth.token_group_forbidden"
	MsgAuthTokenGroupDeprecated   = "auth.token_group_deprecated"
	MsgAuthChannelSelectForbidden = "auth.channel_select_forbidden"

	MsgRateLimitReached      = "rate_limit.reached"
	MsgRateLimitTotalReached = "rate_limit.total_reached"

	MsgDistributorInvalidRequest               = "distributor.invalid_request"
	MsgDistributorInvalidChannelId             = "distributor.invalid_channel_id"
	MsgDistributorChannelDisabled              = "distributor.channel_disabled"
	MsgDistributorTokenNoModelAccess           = "distributor.token_no_model_access"
	MsgDistributorTokenModelForbidden          = "distributor.token_model_forbidden"
	MsgDistributorModelNameRequired            = "distributor.model_name_required"
	MsgDistributorInvalidPlayground            = "distributor.invalid_playground_request"
	MsgDistributorGroupAccessDenied            = "distributor.group_access_denied"
	MsgDistributorGetChannelFailed             = "distributor.get_channel_failed"
	MsgDistributorModelNotFound                = "distributor.model_not_found"
	MsgDistributorNoAvailableChannel           = "distributor.no_available_channel"
	MsgDistributorNoAvailableChannelTaskPlugin = "distributor.no_available_channel_task_plugin"
	MsgDistributorInvalidParseModel            = "distributor.invalid_request_parse_model"

	MsgQuotaUserInsufficient             = "quota.user_insufficient"
	MsgQuotaPreConsumeInsufficient       = "quota.pre_consume_insufficient"
	MsgQuotaSubscriptionInsufficient     = "quota.subscription_insufficient"
	MsgRelayModelPriceNotConfigured      = "relay.model_price_not_configured"
	MsgRelayModelPriceNotConfiguredAdmin = "relay.model_price_not_configured_admin"
	MsgRelayTaskUsagePriceUnsupported    = "relay.task_usage_price_unsupported"
	MsgRelaySharedTaskPriceNeedsOverride = "relay.shared_task_price_needs_override"
	MsgRelayTaskPriceNotConfigured       = "relay.task_price_not_configured"
	MsgRelayTaskChannelDisabled          = "relay.task_channel_disabled"
	MsgRelayGroupSaturated               = "relay.group_saturated"
	MsgRelayGroupUpstreamSaturated       = "relay.group_upstream_saturated"
	MsgRelayRetryGetChannelFailed        = "relay.retry_get_channel_failed"
	MsgRelayRetryNoAvailableChannel      = "relay.retry_no_available_channel"
	MsgRelayAccessTokenUnsupported       = "relay.access_token_unsupported"

	MsgReferenceImageUploadKeyRequired            = "reference_image_upload.key_required"
	MsgReferenceImageUploadCompressedUnsupported  = "reference_image_upload.compressed_unsupported"
	MsgReferenceImageUploadChannelSelectForbidden = "reference_image_upload.channel_select_forbidden"
	MsgReferenceImageUploadFieldsOnly             = "reference_image_upload.fields_only"
	MsgReferenceImageUploadRateLimited            = "reference_image_upload.rate_limited"
	MsgReferenceImageUploadConcurrencyLimited     = "reference_image_upload.concurrency_limited"
	MsgReferenceImageUploadModelForbidden         = "reference_image_upload.model_forbidden"
	MsgReferenceImageUploadUnavailable            = "reference_image_upload.unavailable"
	MsgReferenceImageUploadTooLarge               = "reference_image_upload.too_large"
	MsgReferenceImageUploadUnsupportedType        = "reference_image_upload.unsupported_type"
	MsgReferenceImageUploadTimeout                = "reference_image_upload.timeout"
	MsgReferenceImageUploadBusy                   = "reference_image_upload.busy"
	MsgReferenceImageUploadInvalidRequest         = "reference_image_upload.invalid_request"
	MsgReferenceImageUploadUpstreamError          = "reference_image_upload.upstream_error"
	MsgRelayRequestRejected                       = "relay.request_rejected"
	MsgRelayRequestPluginFailed                   = "relay.request_plugin_failed"
	MsgRelayResponseRejected                      = "relay.response_rejected"
)

// Emails and the name of the token created at registration, in the
// recipient's language
const (
	MsgUserDefaultTokenName = "user.default_token_name"

	MsgEmailVerificationSubject  = "email.verification.subject"
	MsgEmailVerificationGreeting = "email.verification.greeting"
	MsgEmailVerificationCode     = "email.verification.code"
	MsgEmailVerificationValidity = "email.verification.validity"

	MsgEmailPasswordResetSubject      = "email.password_reset.subject"
	MsgEmailPasswordResetGreeting     = "email.password_reset.greeting"
	MsgEmailPasswordResetLink         = "email.password_reset.link"
	MsgEmailPasswordResetLinkFallback = "email.password_reset.link_fallback"
	MsgEmailPasswordResetValidity     = "email.password_reset.validity"

	MsgEmailBindingSubject     = "email.binding.subject"
	MsgEmailBindingNewIntro    = "email.binding.new_intro"
	MsgEmailBindingOldIntro    = "email.binding.old_intro"
	MsgEmailBindingCode        = "email.binding.code"
	MsgEmailBindingNewValidity = "email.binding.new_validity"
	MsgEmailBindingOldValidity = "email.binding.old_validity"

	MsgEmailSecurityNoticeSubject = "email.security_notice.subject"
	MsgEmailSecurityNoticeChanged = "email.security_notice.changed"
	MsgEmailSecurityNoticeAdvice  = "email.security_notice.advice"

	MsgSecurityEventPasswordUpdated      = "email.security_event.password_updated"
	MsgSecurityEventEmailChangeRequested = "email.security_event.email_change_requested"
	MsgSecurityEventEmailChanged         = "email.security_event.email_changed"
	MsgSecurityEventEmailConfirmed       = "email.security_event.email_confirmed"
	MsgSecurityEventLoginLinked          = "email.security_event.login_linked"
	MsgSecurityEventLoginUnlinked        = "email.security_event.login_unlinked"
	MsgSecurityEventWeChatLinked         = "email.security_event.wechat_linked"
)

// Low-quota notices, in the recipient's saved language
const (
	MsgNotifyQuotaLowTitle             = "notify.quota_low_title"
	MsgNotifySubscriptionQuotaLowTitle = "notify.subscription_quota_low_title"
	MsgNotifyQuotaLowBark              = "notify.quota_low_bark"
	MsgNotifyQuotaLowGotify            = "notify.quota_low_gotify"
	MsgNotifyQuotaLowEmail             = "notify.quota_low_email"
)

// Channel notices sent to administrators who receive them and to model update
// watchers
const (
	MsgChannelNotifyDisabledSubject  = "channel.notify_disabled_subject"
	MsgChannelNotifyDisabledContent  = "channel.notify_disabled_content"
	MsgChannelNotifyEnabledSubject   = "channel.notify_enabled_subject"
	MsgChannelNotifyEnabledContent   = "channel.notify_enabled_content"
	MsgChannelNotifyScheduledSubject = "channel.notify_scheduled_subject"
	MsgChannelTestCompletedSubject   = "channel.test_completed_subject"
	MsgChannelTestCompletedContent   = "channel.test_completed_content"
	MsgChannelResponseTimeExceeded   = "channel.response_time_exceeded"

	MsgChannelUpstreamUpdateNotifySubject   = "channel.upstream_update_notify_subject"
	MsgChannelUpstreamUpdateSummary         = "channel.upstream_update_summary"
	MsgChannelUpstreamUpdateChangedChannels = "channel.upstream_update_changed_channels"
	MsgChannelUpstreamUpdateMoreChannels    = "channel.upstream_update_more_channels"
	MsgChannelUpstreamUpdateAddedModels     = "channel.upstream_update_added_models"
	MsgChannelUpstreamUpdateRemovedModels   = "channel.upstream_update_removed_models"
	MsgChannelUpstreamUpdateFailedChannels  = "channel.upstream_update_failed_channels"
	MsgChannelUpstreamUpdateMoreOmitted     = "channel.upstream_update_more_omitted"
)

// Exact public model capacity failures.
const (
	MsgCapacityConfigUnavailable   = "model_capacity.ConfigUnavailable"
	MsgCapacityNoVerifiedRoute     = "model_capacity.NoVerifiedRoute"
	MsgCapacityOutputBudget        = "model_capacity.OutputBudget"
	MsgCapacityContextExceeded     = "model_capacity.ContextExceeded"
	MsgCapacityReadParameters      = "model_capacity.ReadParameters"
	MsgCapacityNormalizeParameters = "model_capacity.NormalizeParameters"
	MsgCapacityRouteUnverified     = "model_capacity.RouteUnverified"
	MsgCapacityRouteChanged        = "model_capacity.RouteChanged"
	MsgCapacityJsonRequired        = "model_capacity.JsonRequired"
	MsgCapacityNestedBudget        = "model_capacity.NestedBudget"
)

// Verified model-route capability failures returned to AI clients.
const (
	MsgCapabilityConfigUnavailable         = "model_capability.config_unavailable"
	MsgCapabilityRouteUnavailable          = "model_capability.route_unavailable"
	MsgCapabilityRouteOverrideForbidden    = "model_capability.route_override_forbidden"
	MsgCapabilityToolsUnavailable          = "model_capability.tools_unavailable"
	MsgCapabilityReasoningUnavailable      = "model_capability.reasoning_unavailable"
	MsgCapabilityModalityUnavailable       = "model_capability.modality_unavailable"
	MsgCapabilityInputSizeUnknown          = "model_capability.input_size_unknown"
	MsgCapabilityLegacyInputLimit          = "model_capability.legacy_input_limit"
	MsgCapabilityOutboundMismatch          = "model_capability.outbound_mismatch"
	MsgCapabilityUpstreamRejected          = "model_capability.upstream_rejected"
	MsgCapabilitySelectedRouteUnavailable  = "model_capability.selected_route_unavailable"
	MsgCapabilityUpstreamInsufficientFunds = "model_capability.upstream_insufficient_funds"
	MsgCapabilityImageUnsupported          = "model_capability.image_unsupported"
	MsgCapabilityImageUnavailable          = "model_capability.image_unavailable"
	MsgCapabilityModelExcluded             = "model_capability.model_excluded"
)
