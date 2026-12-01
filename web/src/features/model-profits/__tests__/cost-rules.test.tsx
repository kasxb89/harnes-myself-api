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
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { CostRulesTable } from '@/features/client-model-config/components/cost-rules-table'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CostRuleForm } from '../components/cost-rule-form'
import { CostRulesDialog } from '../components/cost-rules-dialog'
import type { CostRule } from '../types'

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})

function setup(role: number) {
  useAuthStore.getState().auth.setUser({ id: 1, username: 'fixture', role })
  const root = createRootRoute({ component: CostRulesDialog })
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  render(<RouterProvider router={router} />)
}

it('routes procurement editing to the single unified module without fetching or writing a second cost form', async () => {
  const get = vi.spyOn(api, 'get')
  const put = vi.spyOn(api, 'put')
  setup(ROLE.SUPER_ADMIN)
  const entry = await screen.findByRole('link', {
    name: 'Configure upstream costs',
  })
  expect(entry).toHaveAttribute('href', '/client-model-config?tab=unified')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(get).not.toHaveBeenCalled()
  expect(put).not.toHaveBeenCalled()
})

it('keeps the root-only cost editor entry unavailable to regular admins', async () => {
  setup(ROLE.ADMIN)
  expect(
    screen.queryByRole('link', { name: 'Configure upstream costs' })
  ).toBeNull()
})

it('adds resolution-based request costs through CNY inputs and keeps the table unit per request', async () => {
  const save = vi.fn(async (_rule: CostRule) => {})
  const view = render(
    <CostRuleForm
      modelName='yunshu-internal-gpt-image-2'
      channelId={18}
      saving={false}
      onSave={save}
    />
  )
  await userEvent.click(screen.getByRole('button', { name: 'Open' }))
  await userEvent.click(
    await screen.findByRole('option', {
      name: 'Per request by image resolution',
    })
  )
  for (const [label, value] of [
    ['1K image cost (CNY per request)', '0.1095'],
    ['2K image cost (CNY per request)', '0.146'],
    ['4K image cost (CNY per request)', '0.1825'],
    ['Supplier price source', 'Current account per-request tariff'],
  ] as const) {
    fireEvent.change(screen.getByLabelText(label), { target: { value } })
  }
  await userEvent.click(
    screen.getByRole('button', { name: 'Add cost version' })
  )
  await waitFor(() => expect(save).toHaveBeenCalledOnce())
  expect(save.mock.calls[0]?.[0]).toMatchObject({
    channel_id: 18,
    kind: 'image_resolution_request',
    resolution_costs_cny: { '1k': 0.1095, '2k': 0.146, '4k': 0.1825 },
  })
  view.unmount()
  const change = vi.fn((_value: string) => {})
  render(
    <CostRulesTable
      value={JSON.stringify([save.mock.calls[0]?.[0]])}
      onChange={change}
      modelName='yunshu-internal-gpt-image-2'
    />
  )
  expect(screen.getAllByText('¥/request')).toHaveLength(3)
  expect(screen.queryByText('¥/image')).not.toBeInTheDocument()
  fireEvent.change(screen.getByLabelText('Procurement cost #18 · 2k'), {
    target: { value: '0.15' },
  })
  expect(JSON.parse(change.mock.calls[0]?.[0])).toEqual([
    expect.objectContaining({
      kind: 'image_resolution_request',
      resolution_costs_cny: { '1k': 0.1095, '2k': 0.15, '4k': 0.1825 },
    }),
  ])
})
