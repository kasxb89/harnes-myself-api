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
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
} from '@tanstack/react-query'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { XiaoshuChannelStats } from '..'

vi.mock(
  '@/components/layout',
  () => import('@/components/layout/components/section-page-layout')
)

const clients: QueryClient[] = []
const initialTime = Date.parse('2026-12-16T10:00:00Z')

function response(calls: number) {
  return {
    data: {
      success: true,
      data: {
        items: calls
          ? [
              {
                channel: 'wechat',
                products: ['wechat'],
                calls,
                quota: calls * 100,
                cost_cny: `${calls}.00`,
                prompt_tokens: calls * 10,
                completion_tokens: calls * 5,
                total_tokens: calls * 15,
                users: 1,
                shops: 0,
              },
            ]
          : [],
        total: {
          calls,
          quota: calls * 100,
          cost_cny: `${calls}.00`,
          prompt_tokens: calls * 10,
          completion_tokens: calls * 5,
          total_tokens: calls * 15,
        },
      },
    },
  }
}

function renderPage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  return render(
    <QueryClientProvider client={client}>
      <XiaoshuChannelStats />
    </QueryClientProvider>
  )
}

async function flush() {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1)
  })
}

beforeEach(() => {
  vi.stubEnv('TZ', 'America/New_York')
  vi.useFakeTimers()
  vi.setSystemTime(initialTime)
  focusManager.setFocused(true)
})

afterEach(() => {
  cleanup()
  clients.splice(0).forEach((client) => client.clear())
  focusManager.setFocused(undefined)
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllEnvs()
})

it('updates an open empty report after a minute using the current time window', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(response(0))
    .mockResolvedValue(response(3))
  renderPage()
  await flush()
  expect(
    screen.queryByRole('row', { name: /WeChat customer service/ })
  ).toBeNull()
  expect(screen.getByText('No data available')).toBeVisible()
  expect(screen.queryByText('Unclassified calls')).toBeNull()

  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000)
  })
  await flush()

  const row = screen.getByRole('row', { name: /WeChat customer service/ })
  expect(within(row).getByRole('cell', { name: '3' })).toBeVisible()
  const end = initialTime / 1000 + 60
  expect(get).toHaveBeenLastCalledWith(
    '/api/wechat-service/stats/channels',
    expect.objectContaining({ params: { start: end - 7 * 86400, end } })
  )
})

it('refreshes immediately with a new time window and disables refresh while loading', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValueOnce(response(1))
  let finish: (() => void) | undefined
  get.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        finish = () => resolve(response(4))
      })
  )
  renderPage()
  await flush()
  vi.setSystemTime(initialTime + 15_000)

  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  await flush()
  expect(screen.getByRole('button', { name: 'Refresh' })).toBeDisabled()
  expect(screen.getByText('Refreshing...')).toBeVisible()
  const end = initialTime / 1000 + 15
  expect(get).toHaveBeenLastCalledWith(
    '/api/wechat-service/stats/channels',
    expect.objectContaining({ params: { start: end - 7 * 86400, end } })
  )

  await act(async () => finish?.())
  await flush()
  const row = screen.getByRole('row', { name: /WeChat customer service/ })
  expect(within(row).getByRole('cell', { name: '4' })).toBeVisible()
  expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled()
})

it('allows a failed read to be retried manually and replaces the failure with usage', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockRejectedValueOnce(new Error('synthetic read failure'))
    .mockResolvedValue(response(2))
  renderPage()
  await flush()
  expect(screen.getByRole('alert')).toHaveTextContent(
    'Failed to load channel usage.'
  )

  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  await flush()

  expect(screen.queryByRole('alert')).toBeNull()
  const row = screen.getByRole('row', { name: /WeChat customer service/ })
  expect(within(row).getByRole('cell', { name: '2' })).toBeVisible()
  expect(get).toHaveBeenCalledTimes(2)
})

it('keeps the selected range when refreshed and exposes which range is selected', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue(response(1))
  renderPage()
  await flush()
  fireEvent.click(screen.getByRole('button', { name: 'Last 30 days' }))
  await flush()
  expect(screen.getByRole('button', { name: 'Last 30 days' })).toHaveAttribute(
    'aria-pressed',
    'true'
  )
  expect(screen.getByRole('button', { name: 'Last 7 days' })).toHaveAttribute(
    'aria-pressed',
    'false'
  )
  vi.setSystemTime(initialTime + 20_000)

  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  await flush()

  const end = initialTime / 1000 + 20
  expect(get).toHaveBeenLastCalledWith(
    '/api/wechat-service/stats/channels',
    expect.objectContaining({ params: { start: end - 30 * 86400, end } })
  )
})

it('queries Today from the browser local day boundary instead of the previous 24 hours', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue(response(1))
  renderPage()
  await flush()

  fireEvent.click(screen.getByRole('button', { name: 'Today' }))
  await flush()

  expect(get).toHaveBeenLastCalledWith(
    '/api/wechat-service/stats/channels',
    expect.objectContaining({
      params: {
        start: Date.parse('2026-12-16T05:00:00Z') / 1000,
        end: initialTime / 1000,
      },
    })
  )
})

it('shows real unattributed consumption without inventing a platform or shop count', async () => {
  const payload = response(2)
  payload.data.data.items[0].channel = 'unattributed'
  payload.data.data.items[0].products = []
  vi.spyOn(api, 'get').mockResolvedValue(payload)
  renderPage()
  await flush()

  const row = screen.getByRole('row', { name: /Unclassified calls/ })
  expect(
    within(row).getByRole('cell', { name: 'Unknown platform' })
  ).toBeVisible()
  expect(within(row).getByRole('cell', { name: '¥2.00' })).toBeVisible()
  expect(within(row).getByRole('cell', { name: '2' })).toBeVisible()
  expect(within(row).getByRole('cell', { name: '1' })).toBeVisible()
  expect(within(row).getByRole('cell', { name: '30' })).toBeVisible()
  expect(within(row).getByRole('cell', { name: '—' })).toBeVisible()
  expect(within(row).queryByRole('cell', { name: '0' })).toBeNull()
  expect(
    within(screen.getByRole('group', { name: 'Channels' })).getByText('0')
  ).toBeVisible()
  expect(
    within(screen.getByRole('group', { name: 'Calls' })).getByText('2')
  ).toBeVisible()
})
