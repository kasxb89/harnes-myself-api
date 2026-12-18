/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { t } from 'i18next'

import type { PricingValues } from '@/features/model-pricing/pricing'
import type { ApiResponse } from '@/features/profile/types'
import { api } from '@/lib/api'
import { createServerError } from '@/lib/server-error-message'

export type UnifiedModelRoute = {
  channel_id: number
  group: string
  upstream_model: string
  enabled: boolean
  text_protocol?: 'openai' | 'ycapi_fixed_lane' | 'legacy' | ''
}
export type OfficialPriceReference = {
  schema_version: 1
  official_cny: string
  currency: 'CNY'
  model: string
  unit: string
  source_url: string
  checked_at: string
  conditions: string
  source_currency: 'CNY' | 'USD'
  usd_cny?: string
  official_total_cny?: string
}
export type OfficialReferenceRow = {
  params: Record<string, string | number | boolean | null>
  direction?: 'input' | 'output'
  unit: string
  official_reference?: OfficialPriceReference
}
export type OfficialReferenceConfiguration = {
  mode: 'inherit' | 'override' | 'disabled'
  rows?: OfficialReferenceRow[]
}
// Host-owned qualification evidence. The editor preserves this binding rather
// than treating it as an editable generation parameter or a pricing rule.
export type UnifiedModelMediaExecution = {
  schema_version: number
  lane_id: string
  intents: string[]
  qualification_sha256: string
  contract_sha256: string
  checked_at: string
  [key: string]: unknown
}
export type UnifiedModelDefinition = {
  model_name: string
  kind: 'text' | 'image' | 'video'
  display_name: string
  enabled: boolean
  routes: UnifiedModelRoute[]
  context_window?: number
  max_output_tokens?: number
  default_output_tokens?: number
  budget_field?: string
  parameters?: Record<string, unknown>
  pricing: PricingValues
  cost_rules?: Record<string, unknown>[]
  official_references?: OfficialReferenceConfiguration
  media_execution?: UnifiedModelMediaExecution
  source: string
}
export type UnifiedModelEntry = {
  model_name: string
  base_version: string
  definition: UnifiedModelDefinition
  legacy_parameters?: Record<string, unknown>
  reference_specifications?: OfficialReferenceRow[]
  published?: {
    version: string
    published_at: number
    definition: UnifiedModelDefinition
  }
  draft?: { base_version: string; definition: UnifiedModelDefinition }
}
export type UnifiedModelSnapshot = {
  schema_version: 1
  revision: string
  entries: UnifiedModelEntry[]
  channels: {
    id: number
    name: string
    type: number
    status: number
    groups: string[]
  }[]
  history: { model_name: string; version: string; published_at: number }[]
}

async function configurationResponse(response: {
  data: ApiResponse<UnifiedModelSnapshot>
}) {
  const value = response.data.data
  if (
    !response.data.success ||
    value?.schema_version !== 1 ||
    !Array.isArray(value.entries)
  ) {
    throw createServerError(
      response.data,
      t('Failed to load unified model configuration')
    )
  }
  return value
}

export async function getUnifiedModelConfiguration(model = '') {
  return configurationResponse(
    await api.get('/api/option/model_catalog', {
      params: model ? { model } : undefined,
    })
  )
}
export async function saveUnifiedModelDraft(
  revision: string,
  baseVersion: string,
  definition: UnifiedModelDefinition,
  responseModel?: string
) {
  const body = {
    revision,
    base_version: baseVersion,
    definition,
  }
  return configurationResponse(
    responseModel
      ? await api.put('/api/option/model_catalog/draft', body, {
          params: { model: responseModel },
        })
      : await api.put('/api/option/model_catalog/draft', body)
  )
}
export async function publishUnifiedModels(
  revision: string,
  models: string[],
  rollbackVersion?: string
) {
  return configurationResponse(
    await api.post('/api/option/model_catalog/publish', {
      revision,
      models,
      rollback_version: rollbackVersion ?? '',
    })
  )
}

export type ModelParameterReviewEntry = {
  model_name: string
  base_version: string
  action: 'update_parameters' | 'disable_unavailable'
  original_sha256: string
  candidate_sha256: string
  definition: UnifiedModelDefinition
  review: {
    retained_historical_example_ids: string[]
    inapplicable_example_ids: string[]
  }
  draft_state: 'missing' | 'reusable'
}

export type ModelParameterReview = {
  schema_version: 1
  revision: string
  review_sha256: string
  checked_at: string
  ready: boolean
  producer: { current_sha256: string; required_sha256: string }
  entries: ModelParameterReviewEntry[]
  unchanged: string[]
  blocked: { model_name: string; code: string; detail?: string }[]
}

export async function getModelParameterReview(): Promise<ModelParameterReview> {
  const response = await api.get<ApiResponse<ModelParameterReview>>(
    '/api/option/model_catalog/parameter_review'
  )
  const value = response.data.data
  if (
    !response.data.success ||
    value?.schema_version !== 1 ||
    !Array.isArray(value.entries) ||
    value.entries.length > 128 ||
    !Array.isArray(value.blocked)
  ) {
    throw createServerError(
      response.data,
      t('Failed to review model parameter updates')
    )
  }
  return value
}

function sameParameterReviewDefinition(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true
  if (Array.isArray(left) && Array.isArray(right)) {
    return (
      left.length === right.length &&
      left.every((value, index) =>
        sameParameterReviewDefinition(value, right[index])
      )
    )
  }
  if (
    !left ||
    !right ||
    typeof left !== 'object' ||
    typeof right !== 'object'
  ) {
    return false
  }
  const a = left as Record<string, unknown>
  const b = right as Record<string, unknown>
  return (
    Object.keys(a).length === Object.keys(b).length &&
    Object.entries(a).every(
      ([key, value]) =>
        Object.hasOwn(b, key) && sameParameterReviewDefinition(value, b[key])
    )
  )
}

// Normal draft API only. A lost acknowledgement stops the sequence; a fresh
// explicit review may recognize the exact persisted draft without repeating it.
export async function saveModelParameterReviewDrafts(
  plan: ModelParameterReview,
  onSaved: (count: number) => void
) {
  if (!plan.ready || plan.blocked.length || !plan.entries.length) {
    throw new Error(t('Review the current model parameters before saving'))
  }
  let revision = plan.revision
  let saved = 0
  for (const entry of plan.entries) {
    if (entry.draft_state === 'reusable') {
      onSaved(++saved)
      continue
    }
    const result = await saveUnifiedModelDraft(
      revision,
      entry.base_version,
      entry.definition,
      entry.model_name
    )
    const current = result.entries.find(
      (record) => record.model_name === entry.model_name
    )
    if (
      !current ||
      !current.draft ||
      current.base_version !== entry.base_version ||
      current.draft.base_version !== entry.base_version ||
      !sameParameterReviewDefinition(current.draft.definition, entry.definition)
    ) {
      throw new Error(t('Saved parameter draft does not match this review'))
    }
    revision = result.revision
    onSaved(++saved)
  }
}
