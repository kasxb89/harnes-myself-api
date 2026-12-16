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
import type {
  CLIENT_ERROR_CODES,
  CLIENT_ERROR_STAGES,
  CLIENT_ERROR_TOOLS,
} from './constants'

export type ClientErrorCode = (typeof CLIENT_ERROR_CODES)[number]
export type ClientErrorStage = (typeof CLIENT_ERROR_STAGES)[number]
export type ClientErrorTool = (typeof CLIENT_ERROR_TOOLS)[number]
export interface ClientErrorRecord {
  id: number
  received_at: number
  user_id: number
  username: string
  tool: ClientErrorTool
  model: string
  code: ClientErrorCode
  stage: ClientErrorStage
  source: 'client'
}
export interface ClientErrorFilters {
  p: number
  page_size: number
  start_timestamp?: number
  end_timestamp?: number
  username?: string
  model?: string
  code?: ClientErrorCode
  stage?: ClientErrorStage
}
export interface ClientErrorsResult {
  page: number
  page_size: number
  total: number
  items: ClientErrorRecord[]
}
