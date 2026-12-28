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
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { WorkbenchLicenses } from '..'

const license = {
  id: 42,
  name: 'Synthetic customer',
  code_hint: 'ABC234',
  user_id: 7,
  status: 'enabled',
  bound_at: 123,
  hardware_hash: 'a'.repeat(64),
  expires_at: 0,
}

async function fixture(items = [license], accountRequired = true) {
  const i18n = createInstance()
  await i18n.init({
    lng: 'en',
    resources: { en: { translation: {} } },
    interpolation: { escapeValue: false },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope: config?.params?.scope,
            methods: [{ method: 'password', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: {
          items,
          account_required: accountRequired,
          phone_login_ready: false,
          wechat_pay_ready: false,
          total: items.length,
          signing_public_key: 'synthetic-public-key',
        },
      },
    }
  })
  const post = vi.spyOn(api, 'post').mockImplementation(async (url, data) => {
    if (url === '/api/verify') {
      return {
        data: {
          success: true,
          data: {
            proof_token: 'synthetic-step-up',
            expires_at: Math.floor(Date.now() / 1000) + 600,
            scope: (data as { scope: string }).scope,
            method: 'password',
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data:
          url === '/api/wechat-service/licenses'
            ? { license, activation_code: 'WCS-SYNTHETIC-ONCE' }
            : null,
      },
    }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <WorkbenchLicenses />
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { user: userEvent.setup(), post }
}

beforeEach(() => {
  vi.restoreAllMocks()
})

async function verify(user: ReturnType<typeof userEvent.setup>) {
  const dialog = await screen.findByRole('dialog')
  await user.type(
    within(dialog).getByLabelText('Password', { selector: 'input' }),
    'synthetic-operator-password'
  )
  await user.click(within(dialog).getByRole('button', { name: /^Verify$/ }))
}

describe('Software activation license management', () => {
  it('opens a phone account and omits all computer binding actions', async () => {
    const { user } = await fixture()
    expect(await screen.findByText('Account opened')).toBeVisible()
    expect(
      screen.queryByRole('button', { name: 'Unbind computer' })
    ).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Revoke' }))
    expect(
      within(await screen.findByRole('alertdialog')).getByText(
        /The account and wallet are retained/
      )
    ).toBeVisible()
  })
  it('requires a valid name before operator verification', async () => {
    const { user, post } = await fixture([])
    expect(
      await screen.findByText('No software activation codes yet.')
    ).toBeVisible()
    await user.click(
      screen.getByRole('button', { name: 'Generate activation code' })
    )
    expect(post).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() =>
      expect(screen.getByLabelText('License name')).toHaveAttribute(
        'aria-invalid',
        'true'
      )
    )
  })

  it('binds issuance proof to exact license fields and keeps the one-time code out of storage', async () => {
    const { user, post } = await fixture([])
    const storage = vi.spyOn(Storage.prototype, 'setItem')
    await user.type(screen.getByLabelText('License name'), license.name)
    await user.click(
      screen.getByRole('button', { name: 'Generate activation code' })
    )
    expect(post).not.toHaveBeenCalled()
    await verify(user)
    expect(await screen.findByText('WCS-SYNTHETIC-ONCE')).toBeVisible()
    expect(post).toHaveBeenCalledWith(
      '/api/verify',
      expect.objectContaining({
        scope: 'admin.workbench_license.issue',
        context: { name: license.name, token_id: 0, expires_at: 0 },
      }),
      expect.anything()
    )
    expect(post).toHaveBeenCalledWith(
      '/api/wechat-service/licenses',
      { name: license.name, token_id: 0, expires_at: 0 },
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'synthetic-step-up' },
      })
    )
    expect(storage).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByText('WCS-SYNTHETIC-ONCE')).not.toBeInTheDocument()
  })

  it('cancelling verification never unbinds a computer or revokes a license', async () => {
    const { user, post } = await fixture([license], false)
    await user.click(
      await screen.findByRole('button', { name: 'Unbind computer' })
    )
    await user.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', {
        name: 'Continue',
      })
    )
    await user.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Cancel',
      })
    )
    expect(post).not.toHaveBeenCalled()
  })

  it('unbind and revoke each require a fresh proof bound to the license and action', async () => {
    const { user, post } = await fixture([license], false)
    for (const [name, action] of [
      ['Unbind computer', 'unbind'],
      ['Revoke', 'revoke'],
    ]) {
      await user.click(await screen.findByRole('button', { name }))
      const confirmation = await screen.findByRole('alertdialog')
      expect(
        within(confirmation).getByText(
          /Existing device sessions will stop working/
        )
      ).toBeVisible()
      await user.click(
        within(confirmation).getByRole('button', { name: 'Continue' })
      )
      await verify(user)
      await waitFor(() =>
        expect(post).toHaveBeenCalledWith(
          '/api/wechat-service/licenses/manage',
          { id: 42, action },
          expect.objectContaining({
            headers: { 'X-Security-Proof': 'synthetic-step-up' },
          })
        )
      )
      await waitFor(() =>
        expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      )
    }
    expect(
      post.mock.calls.filter(([url]) => url === '/api/verify')
    ).toHaveLength(2)
  })

  it('revoked licenses disable administrative actions and never display a full stored code', async () => {
    await fixture([{ ...license, status: 'revoked' }], false)
    expect(
      await screen.findByRole('button', { name: 'Unbind computer' })
    ).toBeDisabled()
    expect(screen.getByRole('button', { name: /^Revoke$/ })).toBeDisabled()
    expect(screen.getByText('ABC234')).toBeVisible()
    expect(screen.queryByText('WCS-SYNTHETIC-ONCE')).not.toBeInTheDocument()
  })
})
