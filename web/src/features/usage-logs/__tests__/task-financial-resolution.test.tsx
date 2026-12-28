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
/**
 * Type definitions for usage logs
 */
import { render, screen, cleanup } from '@testing-library/react'
import { afterEach, describe, expect, test, vi } from 'vitest'

import { TaskStatusCell } from '../components/task-status-cell'
import type { TaskLog } from '../types'

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}))
afterEach(cleanup)

const original: TaskLog = {
  id: 1,
  user_id: 7,
  platform: 'metaso-h3',
  task_id: 'task_original',
  action: 'GENERATE',
  channel_id: 0,
  group: 'default',
  quota: 0,
  submit_time: 1,
  status: 'UNKNOWN',
  properties: { origin_model_name: 'MiniMax-H3' },
}
const refund: NonNullable<TaskLog['financial_resolution']> = {
  schema_version: 1,
  task_id: original.task_id,
  model: 'MiniMax-H3',
  media_kind: 'video',
  state: 'refunded',
  resolution: 'platform_undelivered_refunded',
  refund_confirmed: true,
  refunded_at: 1798408351,
  funding_sources: ['gift'],
  provider_status_at_refund: 'UNKNOWN',
  automatic_retry: false,
  original_operation_closed: true,
}

describe('task financial resolution display', () => {
  test('verified original refund is visible while upstream status stays unknown', () => {
    render(
      <TaskStatusCell log={{ ...original, financial_resolution: refund }} />
    )
    expect(
      screen.getByText('Credits returned to the original funding source')
    ).toBeTruthy()
    expect(screen.getByText('Upstream result remains unconfirmed')).toBeTruthy()
  })
  test('zero quota alone does not imply a refund', () => {
    render(<TaskStatusCell log={original} />)
    expect(
      screen.queryByText('Credits returned to the original funding source')
    ).toBeNull()
  })
  test('a financial result for another task never displays refunded', () => {
    render(
      <TaskStatusCell
        log={{
          ...original,
          financial_resolution: { ...refund, task_id: 'other' },
        }}
      />
    )
    expect(
      screen.queryByText('Credits returned to the original funding source')
    ).toBeNull()
  })
  test('a mismatched model never displays refunded', () => {
    render(
      <TaskStatusCell
        log={{
          ...original,
          financial_resolution: { ...refund, model: 'other' },
        }}
      />
    )
    expect(
      screen.queryByText('Credits returned to the original funding source')
    ).toBeNull()
  })
  test('an already successful task keeps its result status after financial closure', () => {
    render(
      <TaskStatusCell
        log={{ ...original, status: 'SUCCESS', financial_resolution: refund }}
      />
    )
    expect(
      screen.getByText('Credits returned to the original funding source')
    ).toBeTruthy()
    expect(screen.queryByText('Upstream result remains unconfirmed')).toBeNull()
  })
})
