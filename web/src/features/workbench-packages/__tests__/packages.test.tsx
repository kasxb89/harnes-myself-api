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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { WorkbenchPackages } from '..'

const { verify } = vi.hoisted(() => ({ verify: vi.fn() }))
vi.mock('@/features/auth/secure-verification', () => ({
  useSecureVerification: () => ({
    requestVerification: verify,
    dialogProps: {},
  }),
  SecureVerificationDialog: () => null,
}))
const row = {
  id: 55,
  context_id: 11,
  name: 'Synthetic scene',
  series_id: 'a'.repeat(32),
  revision: 2,
}

async function fixture() {
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/wechat-service/packages/contexts') {
      return {
        data: {
          success: true,
          data: {
            items: [
              { id: 11, user_id: 7, alias: 'Sales WeChat', platform: 'wechat' },
              {
                id: 12,
                user_id: 8,
                alias: 'Other account',
                platform: 'wechat',
              },
            ],
          },
        },
      }
    }
    if (String(url).includes('/context/')) {
      return { data: { success: true, data: { items: [row] } } }
    }
    return {
      data: {
        success: true,
        data: {
          package: row,
          content: {
            name: row.name,
            prompt: 'Synthetic saved prompt',
            documents: [
              { name: 'guide.md', text: 'Synthetic material', sha256: '' },
            ],
          },
        },
      },
    }
  })
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: String(url).endsWith('/prepare')
        ? { content_hash: 'b'.repeat(64) }
        : { ...row, revision: 3 },
    },
  }))
  verify.mockResolvedValue({ proof_token: 'synthetic-package-proof' })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <WorkbenchPackages />
    </QueryClientProvider>
  )
  const user = userEvent.setup()
  await screen.findByRole('option', { name: /Sales WeChat/ })
  return { user, post }
}
beforeEach(() => {
  vi.restoreAllMocks()
  verify.mockReset()
})

describe('Enterprise scene publishing', () => {
  it('requires an explicitly selected target account and WeChat identity', async () => {
    const { post } = await fixture()
    expect(
      screen.queryByRole('button', { name: 'Verify and publish scene version' })
    ).not.toBeInTheDocument()
    expect(post).not.toHaveBeenCalled()
  })
  it('binds publication proof to the exact content hash, identity and prior revision', async () => {
    const { user, post } = await fixture()
    await user.selectOptions(
      screen.getByLabelText('Target account and WeChat identity'),
      '11'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Edit as new version' })
    )
    await waitFor(() =>
      expect(screen.getByLabelText('System prompt')).toHaveValue(
        'Synthetic saved prompt'
      )
    )
    await user.click(
      screen.getByRole('button', { name: 'Verify and publish scene version' })
    )
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        '/api/wechat-service/packages',
        expect.objectContaining({
          binding: {
            context_id: 11,
            series_id: 'a'.repeat(32),
            expected_revision: 2,
            content_hash: 'b'.repeat(64),
          },
        }),
        expect.objectContaining({
          headers: { 'X-Security-Proof': 'synthetic-package-proof' },
        })
      )
    )
    expect(verify).toHaveBeenCalledWith(
      expect.objectContaining({
        scope: 'admin.workbench_package.publish',
        context: expect.objectContaining({
          context_id: 11,
          expected_revision: 2,
          content_hash: 'b'.repeat(64),
        }),
      })
    )
  })
  it('cancelling verification does not publish materials', async () => {
    const { user, post } = await fixture()
    verify.mockResolvedValue(null)
    await user.selectOptions(
      screen.getByLabelText('Target account and WeChat identity'),
      '11'
    )
    await user.type(screen.getByLabelText('Scene name'), 'Synthetic new scene')
    await user.type(screen.getByLabelText('System prompt'), 'Synthetic prompt')
    await user.click(
      screen.getByRole('button', { name: 'Verify and publish scene version' })
    )
    await waitFor(() => expect(verify).toHaveBeenCalled())
    expect(
      post.mock.calls.filter(([url]) => url === '/api/wechat-service/packages')
    ).toHaveLength(0)
  })
  it('changing the target clears the previous account prompt and attachments', async () => {
    const { user } = await fixture()
    await user.selectOptions(
      screen.getByLabelText('Target account and WeChat identity'),
      '11'
    )
    await user.click(
      await screen.findByRole('button', { name: 'Edit as new version' })
    )
    await waitFor(() =>
      expect(screen.getByLabelText('System prompt')).toHaveValue(
        'Synthetic saved prompt'
      )
    )
    await user.selectOptions(
      screen.getByLabelText('Target account and WeChat identity'),
      '12'
    )
    expect(screen.getByLabelText('System prompt')).toHaveValue('')
    expect(screen.queryByText('guide.md')).not.toBeInTheDocument()
  })
})
