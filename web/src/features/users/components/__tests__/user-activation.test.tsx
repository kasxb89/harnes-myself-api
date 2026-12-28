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
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, it, vi } from 'vitest'

import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import type { UserActivation } from '../../activation'
import { UserActivationCell } from '../user-activation-cell'
import { UsersProvider } from '../users-provider'

const clients: QueryClient[] = []
const code = `WCS-${'A'.repeat(32)}`
afterEach(() => {
  cleanup()
  clients.splice(0).forEach((client) => client.clear())
})

async function fixture(activation?: UserActivation, language = 'en') {
  const i18n = createInstance()
  await i18n.init({
    lng: language,
    resources: { en: { translation: {} }, zh },
    interpolation: { escapeValue: false },
  })
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        methods: [{ method: 'session', available: true }],
        oauth_providers: [],
        password_encryption_enabled: false,
      },
    },
  })
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/verify'
          ? {
              proof_token: 'synthetic-root-proof',
              expires_at: Math.floor(Date.now() / 1000) + 600,
              scope: 'admin.workbench_license.issue',
              method: 'session',
            }
          : { activation_code: code },
    },
  }))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  const user = userEvent.setup()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <UsersProvider>
          <UserActivationCell
            user={{ id: 7, username: 'phone-customer' }}
            activation={activation}
          />
        </UsersProvider>
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { user, post }
}

it('shows the full code only after opening details and returns keyboard focus when closed', async () => {
  const { user } = await fixture({
    id: 1,
    user_id: 7,
    code,
    status: 'enabled',
    duration_days: 7,
    bound_at: 1,
    expires_at: Math.floor(Date.now() / 1000) + 86400,
  })
  expect(screen.queryByText(code)).not.toBeInTheDocument()
  expect(screen.queryByText(/Expires at:/)).not.toBeInTheDocument()
  const trigger = screen.getByRole('button', { name: 'View details' })
  trigger.focus()
  await user.keyboard('{Enter}')
  const dialog = await screen.findByRole('dialog', {
    name: 'Activation code details',
  })
  expect(within(dialog).getByText(code)).toBeVisible()
  expect(screen.getByText(code)).toHaveClass('whitespace-normal')
  expect(
    screen.getByRole('button', { name: 'Copy activation code' }).parentElement
  ).toHaveClass('grid')
  expect(screen.getByText('7 days')).toBeVisible()
  expect(screen.getByText(/Expires at:/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Copy activation code' }))
  expect(await navigator.clipboard.readText()).toBe(code)
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(trigger).toHaveFocus()
})

it('generates a bound reset proof from the current login without asking for a password', async () => {
  const { user, post } = await fixture({
    id: 1,
    user_id: 7,
    code,
    status: 'pending',
    duration_days: 7,
    bound_at: 0,
    expires_at: 0,
  })
  const storage = vi.spyOn(Storage.prototype, 'setItem')
  await user.click(screen.getByRole('button', { name: 'View details' }))
  expect(screen.getByText('Duration starts on activation')).toBeVisible()
  await user.click(
    screen.getByRole('button', {
      name: 'Reset activation code for phone-customer',
    })
  )
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByRole('spinbutton')).toHaveValue(7)
  expect(within(dialog).getByRole('spinbutton')).toHaveFocus()
  expect(
    within(dialog).getByText(/immediately invalidates the old code/)
  ).toBeVisible()
  await user.clear(within(dialog).getByRole('spinbutton'))
  await user.type(within(dialog).getByRole('spinbutton'), '45')
  await user.click(
    within(dialog).getByRole('button', { name: 'Reset activation code' })
  )
  const request = {
    name: '',
    token_id: 0,
    expires_at: 0,
    user_id: 7,
    duration_days: 45,
  }
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/wechat-service/licenses',
      request,
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'synthetic-root-proof' },
      })
    )
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      method: 'session',
      scope: 'admin.workbench_license.issue',
      context: request,
    }),
    expect.anything()
  )
  expect(
    screen.queryByLabelText('Password', { selector: 'input' })
  ).not.toBeInTheDocument()
  expect(
    post.mock.calls.filter(([url]) => url === '/api/wechat-service/licenses')
  ).toHaveLength(1)
  expect(
    storage.mock.calls.some((call) => JSON.stringify(call).includes(code))
  ).toBe(false)
})

it('renders account activation controls and validation in Chinese', async () => {
  const { user, post } = await fixture(undefined, 'zh')
  expect(screen.getByText('未激活')).toBeVisible()
  expect(screen.queryByText('Not activated')).not.toBeInTheDocument()
  await user.click(
    screen.getByRole('button', { name: '生成激活码：phone-customer' })
  )
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByLabelText('使用时长（天）')).toHaveValue(30)
  await user.clear(within(dialog).getByRole('spinbutton'))
  await user.click(within(dialog).getByRole('button', { name: '生成激活码' }))
  expect(await within(dialog).findByText('请输入 1–3650 天。')).toBeVisible()
  expect(post).not.toHaveBeenCalled()
})

it('does not issue a code when the operator cancels the duration form', async () => {
  const { user, post } = await fixture()
  await user.click(
    screen.getByRole('button', {
      name: 'Generate activation code for phone-customer',
    })
  )
  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByRole('spinbutton')).toHaveAttribute('min', '1')
  expect(within(dialog).getByRole('spinbutton')).toHaveAttribute('max', '3650')
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }))
  expect(post).not.toHaveBeenCalled()
})
