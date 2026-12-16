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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { z } from 'zod'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import viLocale from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route } from '@/routes/_authenticated/client-errors'
import { useAuthStore } from '@/stores/auth-store'

import { ClientErrorsPage } from '..'

const requestedRange = z.object({
  start_timestamp: z.number().int().positive(),
  end_timestamp: z.number().int().positive(),
})
const row = {
  id: 7,
  received_at: 1792627200,
  user_id: 22,
  username: 'alice',
  tool: 'generate_video_project',
  model: 'MiniMax-H3',
  code: 'SHOT_DURATION_UNSUPPORTED',
  stage: 'preflight',
  source: 'client',
}
const clients: QueryClient[] = []
const i18n = createInstance()

beforeEach(async () => {
  await i18n.init({
    lng: 'en',
    fallbackLng: 'en',
    keySeparator: false,
    nsSeparator: false,
    resources: { en },
  })
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: ROLE.ADMIN,
    permissions: { admin_permissions: { diagnostics: { read: true } } },
  })
})
afterEach(() => {
  cleanup()
  clients.splice(0).forEach((client) => client.clear())
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})
function renderPage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <ClientErrorsPage />
      </QueryClientProvider>
    </I18nextProvider>
  )
  return client
}
function mockResult(items: unknown[] = [row], total = items.length) {
  return vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { page: 1, page_size: 20, total, items } },
  })
}

it.each([
  { role: ROLE.USER, read: true },
  { role: ROLE.ADMIN, read: false },
  { role: ROLE.ADMIN, read: undefined },
])(
  'blocks direct access and queries for role $role with diagnostics.read=$read',
  ({ role, read }) => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'other',
      role,
      permissions:
        read === undefined
          ? undefined
          : { admin_permissions: { diagnostics: { read } } },
    })
    const get = mockResult()
    expect(() => (Route.options.beforeLoad as () => void)()).toThrow()
    renderPage()
    expect(screen.getByText('Access denied')).toBeVisible()
    expect(get).not.toHaveBeenCalled()
  }
)

it('marks client reports separately and renders only approved fields without arbitrary raw error content', async () => {
  mockResult([
    {
      ...row,
      request_id: 'request-7',
      task_id: 'task-7',
      message: 'secret raw error',
      prompt: 'private customer prompt',
      stack: '/private/file',
    },
  ])
  renderPage()
  const record = await screen.findByRole('row', { name: /alice/ })
  expect(
    within(record).getByText('Client report (source=client)')
  ).toBeVisible()
  expect(within(record).getByText('SHOT_DURATION_UNSUPPORTED')).toBeVisible()
  expect(
    within(record).getByText('Shot duration is not supported')
  ).toBeVisible()
  expect(within(record).getByText('Preflight')).toBeVisible()
  expect(within(record).getByText('MiniMax-H3')).toBeVisible()
  expect(screen.queryByText('request-7')).not.toBeInTheDocument()
  expect(screen.queryByText('task-7')).not.toBeInTheDocument()
  expect(screen.queryByText('Request ID')).not.toBeInTheDocument()
  expect(screen.queryByText('Task ID')).not.toBeInTheDocument()
  expect(screen.queryByText('secret raw error')).not.toBeInTheDocument()
  expect(screen.queryByText('private customer prompt')).not.toBeInTheDocument()
  expect(screen.queryByText('/private/file')).not.toBeInTheDocument()
  expect(
    screen.getByText(
      'Client reports do not establish an API or upstream failure and are excluded from usage and billing statistics.'
    )
  ).toBeVisible()
})

it('pagination and controlled filters use the admin API and reset to the first page', async () => {
  const get = mockResult([row], 50)
  expect(() => (Route.options.beforeLoad as () => void)()).not.toThrow()
  renderPage()
  const user = userEvent.setup()
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Go to next page' })
    ).toBeEnabled()
  )
  await user.click(screen.getByRole('button', { name: 'Go to next page' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/client-errors', {
      params: expect.objectContaining({ p: 2, page_size: 20 }),
    })
  )
  await user.click(screen.getByRole('combobox', { name: 'Error code' }))
  await user.click(
    await screen.findByRole('option', {
      name: 'Could not verify the video request',
    })
  )
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/client-errors', {
      params: expect.objectContaining({
        p: 1,
        code: 'CREATIVE_VIDEO_INTENT_UNAVAILABLE',
      }),
    })
  )
  await user.click(screen.getByRole('button', { name: 'Expand' }))
  fireEvent.change(screen.getByLabelText('Username'), {
    target: { value: 'bob' },
  })
  fireEvent.change(screen.getByLabelText('Model'), {
    target: { value: 'exact-model' },
  })
  await user.click(screen.getByRole('combobox', { name: 'Stage' }))
  await user.click(await screen.findByRole('option', { name: 'Query' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/client-errors', {
      params: expect.objectContaining({
        p: 1,
        username: 'bob',
        model: 'exact-model',
        stage: 'query',
      }),
    })
  )
})

it('invalid dates block queries and expose the maximum 31 day window', async () => {
  const get = mockResult()
  renderPage()
  await screen.findByText('alice')
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: /20\d\d-.*~/ }))
  fireEvent.change(screen.getByLabelText('Start date'), {
    target: { value: '2020-01-01' },
  })
  fireEvent.change(screen.getByLabelText('End date'), {
    target: { value: '2020-03-01' },
  })
  const before = get.mock.calls.length
  await user.click(screen.getByRole('button', { name: 'Confirm' }))
  expect(
    await screen.findByText('Choose a time range of up to 31 days.')
  ).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Search' }))
  expect(get.mock.calls).toHaveLength(before)
  expect(screen.queryByText('No client error reports')).not.toBeInTheDocument()
})

it('a pending query shows loading without claiming there are no reports', async () => {
  vi.spyOn(api, 'get').mockImplementation(() => new Promise(() => {}))
  renderPage()
  expect(
    screen.getByRole('status', { name: 'Loading client error reports' })
  ).toBeVisible()
  expect(screen.queryByText('No client error reports')).not.toBeInTheDocument()
})

it('failed and malformed responses use a safe error state and retry can recover an empty result', async () => {
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      data: { success: false, message: 'private upstream body' },
    })
    .mockResolvedValue({
      data: {
        success: true,
        data: { page: 1, page_size: 20, total: 0, items: [] },
      },
    })
  renderPage()
  expect(
    await screen.findByText('Failed to load client error reports')
  ).toBeVisible()
  expect(screen.queryByText('private upstream body')).not.toBeInTheDocument()
  expect(screen.queryByText('No client error reports')).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(await screen.findByText('No client error reports')).toBeVisible()
})

it.each([
  { source: 'upstream' },
  { code: 'secret arbitrary text' },
  { stage: 'unknown' },
  { tool: 'unknown_tool' },
])(
  'a record containing %o cannot be presented as a client report',
  async (invalid) => {
    mockResult([{ ...row, ...invalid }])
    renderPage()
    expect(
      await screen.findByText('Failed to load client error reports')
    ).toBeVisible()
    expect(screen.queryByText('secret arbitrary text')).not.toBeInTheDocument()
    expect(screen.queryByText('alice')).not.toBeInTheDocument()
  }
)

it('revoking diagnostic read removes loaded records without issuing another query', async () => {
  const get = mockResult()
  renderPage()
  await screen.findByText('alice')
  await act(async () => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  })
  expect(screen.getByText('Access denied')).toBeVisible()
  expect(screen.queryByText('alice')).not.toBeInTheDocument()
  expect(get).toHaveBeenCalledTimes(1)
})

it('a missing optional model stays empty and changing page size resets pagination', async () => {
  const { model: _model, ...minimal } = row
  const get = mockResult([minimal], 80)
  renderPage()
  await screen.findByText('alice')
  expect(screen.queryByText('MiniMax-H3')).not.toBeInTheDocument()
  expect(screen.queryByText('request-7')).not.toBeInTheDocument()
  const first = requestedRange.parse(get.mock.calls[0][1]?.params)
  expect(first.end_timestamp - first.start_timestamp).toBe(7 * 86400)
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: 'Go to next page' }))
  await waitFor(() =>
    expect(get.mock.lastCall?.[1]?.params).toMatchObject({ p: 2 })
  )
  await user.click(screen.getByRole('combobox', { name: '' }))
  await user.click(await screen.findByRole('option', { name: '50' }))
  await waitFor(() =>
    expect(get.mock.lastCall?.[1]?.params).toEqual(
      expect.objectContaining({ p: 1, page_size: 50 })
    )
  )
})

it.each([
  ['en', en],
  ['zh', zh],
  ['zh-TW', zhTW],
  ['fr', fr],
  ['ja', ja],
  ['ru', ru],
  ['vi', viLocale],
] as const)(
  'client provenance and controlled errors are translated in %s',
  async (language, resources) => {
    await i18n.init({
      lng: language,
      fallbackLng: false,
      keySeparator: false,
      nsSeparator: false,
      resources: { [language]: resources },
    })
    mockResult([{ ...row, code: 'CREATIVE_VIDEO_INTENT_UNAVAILABLE' }])
    renderPage()
    const record = await screen.findByRole('row', { name: /alice/ })
    expect(
      within(record).getByText(
        resources.translation['Client report (source=client)']
      )
    ).toBeVisible()
    expect(
      within(record).getByText(
        resources.translation['Could not verify the video request']
      )
    ).toBeVisible()
    expect(
      screen.getByText(resources.translation['Client tool errors'])
    ).toBeVisible()
    expect(
      screen.getByRole('columnheader', { name: resources.translation['Tool'] })
    ).toBeVisible()
    expect(
      screen.getByRole('columnheader', {
        name: resources.translation['Error code'],
      })
    ).toBeVisible()
  }
)

it('mobile records retain provenance and pagination while reusing the shared filter drawer', async () => {
  const matchMedia = window.matchMedia.bind(window)
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
    ...matchMedia(query),
    matches: query === '(max-width: 640px)',
  }))
  mockResult()
  renderPage()
  expect(await screen.findByText('alice')).toBeVisible()
  expect(screen.getByText('Client report (source=client)')).toBeVisible()
  expect(screen.queryByRole('table')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Go to next page' })).toBeVisible()
  expect(screen.getByRole('button', { name: 'Filter' })).toBeVisible()
  expect(
    screen.queryByRole('combobox', { name: 'Error code' })
  ).not.toBeInTheDocument()
})

it('the today preset caps future end-of-day at the current time accepted by the API', async () => {
  const get = mockResult()
  renderPage()
  await screen.findByText('alice')
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: /20\d\d-.*~/ }))
  await user.click(screen.getByRole('button', { name: 'Today' }))
  await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(1))
  const parameters = requestedRange.parse(get.mock.lastCall?.[1]?.params)
  expect(parameters.end_timestamp).toBeLessThanOrEqual(
    Math.floor(Date.now() / 1000)
  )
  expect(parameters.end_timestamp - parameters.start_timestamp).toBeLessThan(
    86400
  )
})

it.each([129, 255])(
  'a valid %i-character model remains visible and filterable',
  async (length) => {
    const model = 'Model'.padEnd(length, 'a')
    const get = mockResult([{ ...row, model }])
    renderPage()
    expect(await screen.findByText(model)).toBeVisible()
    expect(
      screen.queryByText('Failed to load client error reports')
    ).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Expand' }))
    const filter = screen.getByLabelText('Model')
    expect(filter).toHaveAttribute('maxLength', '255')
    fireEvent.change(filter, { target: { value: model } })
    await waitFor(() =>
      expect(get).toHaveBeenLastCalledWith('/api/client-errors', {
        params: expect.objectContaining({ model, p: 1 }),
      })
    )
  }
)

it('a 256-character model is rejected without rendering a malformed record', async () => {
  const model = 'Model'.padEnd(256, 'a')
  mockResult([{ ...row, model }])
  renderPage()
  expect(
    await screen.findByText('Failed to load client error reports')
  ).toBeVisible()
  expect(screen.queryByText(model)).not.toBeInTheDocument()
  expect(screen.queryByText('alice')).not.toBeInTheDocument()
})
