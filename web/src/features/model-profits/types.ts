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
export interface ProfitTotals {
  requests: number
  billing_events?: number
  revenue_cny: number
  known_cost_revenue_cny: number
  upstream_cost_cny: number | null
  gross_profit_cny: number | null
  profit_margin: number | null
  known_cost_requests: number
  unknown_cost_requests: number
  known_cost_events: number
  unknown_cost_events: number
  cost_coverage: number
  pending_requests: number
  pending_billing_events?: number
  pending_revenue_cny: number
  refund_cny: number
  cash_revenue_cny?: number | null
  gift_consumed_cny?: number | null
  cash_profit_cny?: number | null
  funding_status?: string
  funding_unknown_events?: number
  funding_coverage?: number
  funding_policy?: 'fifo'
  confirmed_cash_revenue_cny?: number | null
  confirmed_paid_consumed_cny?: number | null
  confirmed_gift_consumed_cny?: number | null
  unknown_funding_consumed_cny?: number | null
  unknown_cost_reasons?: Record<string, number>
  unconfirmed_funding_reasons?: Record<string, number>
}

export interface ModelProfitRow extends ProfitTotals {
  model_name: string
  customer_average_price_cny?: number | null
  upstream_average_cost_cny?: number | null
  average_price_unit?: 'request'
}

export interface ModelProfitTrendPoint extends ProfitTotals {
  bucket_start: number
}

export interface ModelProfitResult {
  rows: ModelProfitRow[]
  summary: ProfitTotals
  model_options?: string[]
  trend?: ModelProfitTrendPoint[]
  trend_granularity?: 'day'
  timezone: string
  currency: string
  start_timestamp: number
  end_timestamp: number
  consumption_logging_enabled?: boolean
  cash_profit_basis?: string
  funding_collection_status?: string
  funding_policy?: 'fifo'
}

export interface ProfitFilters {
  start_timestamp: number
  end_timestamp: number
  model_name?: string
}

export interface CostRule {
  channel_id: number
  model_name: string
  effective_from: number
  effective_until?: number
  kind:
    | 'request'
    | 'second'
    | 'image'
    | 'image_resolution'
    | 'image_resolution_request'
    | 'h3_video'
    | 'token'
  unit_cost_cny?: number
  resolution_costs_cny?: Partial<
    Record<'1k' | '2k' | '4k' | '480P' | '768P' | '1080P' | '2K', number>
  >
  extra_image_cost_cny?: number
  free_input_images?: number
  long_video_multiplier?: 2
  input_cost_per_million_cny?: number
  cache_cost_per_million_cny?: number
  output_cost_per_million_cny?: number
  deepseek_peak_multiplier?: 2
  source: string
  failure_refunded: boolean
}

export interface CostRules {
  schema_version: 1
  revision: number
  rules: CostRule[]
}
