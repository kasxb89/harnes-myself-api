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
  within,
  waitFor,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, it, vi } from 'vitest'

import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import { UserModulesCell } from '../user-modules-cell'

const clients: QueryClient[] = []
afterEach(() => {
  cleanup()
  clients.splice(0).forEach((client) => client.clear())
  vi.restoreAllMocks()
})
async function fixture(
  options: { isError?: boolean; isPending?: boolean } = {}
) {
  const i18n = createInstance()
  await i18n.init({
    lng: 'zh',
    resources: { zh },
    interpolation: { escapeValue: false },
  })
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
  clients.push(client)
  const refetch = vi.fn()
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: {} } })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <UserModulesCell
          user={{ id: 7, username: '测试账户' }}
          state={{
            items: {
              7: {
                user_id: 7,
                modules: ['wechat', 'xiaohongshu'],
                revision: 4,
              },
            },
            isPending: options.isPending ?? false,
            isError: options.isError ?? false,
            refetch,
          }}
        />
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { user: userEvent.setup(), post, refetch }
}
it('edits each platform independently and saves the account and loaded revision', async () => {
  const { user, post } = await fixture()
  await user.click(screen.getByRole('button', { name: '已开通 2 个平台' }))
  const dialog = screen.getByRole('dialog', { name: '平台权限' })
  expect(within(dialog).getByRole('switch', { name: '微信' })).toBeChecked()
  expect(
    within(dialog).getByRole('switch', { name: '企业微信' })
  ).not.toBeChecked()
  expect(within(dialog).getByRole('switch', { name: 'BOSS直聘' })).not.toBeChecked()
  await user.click(within(dialog).getByRole('switch', { name: 'BOSS直聘' }))
  await user.click(within(dialog).getByRole('switch', { name: '小红书' }))
  await user.click(within(dialog).getByRole('switch', { name: '抖音' }))
  await user.click(within(dialog).getByRole('button', { name: '保存' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/wechat-service/module-access',
      { user_id: 7, modules: ['wechat', 'boss', 'douyin'], revision: 4 },
      expect.any(Object)
    )
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
})
it('keeps a failed update open and refreshes changed server permissions', async () => {
  const { user, post, refetch } = await fixture()
  post.mockRejectedValue(new Error('权限已变化'))
  await user.click(screen.getByRole('button', { name: '已开通 2 个平台' }))
  await user.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(refetch).toHaveBeenCalledOnce())
  expect(screen.getByRole('dialog', { name: '平台权限' })).toBeVisible()
  expect(post).toHaveBeenCalledOnce()
})
it('offers retry instead of an editable empty grant when the permission list failed', async () => {
  const { user, refetch } = await fixture({ isError: true })
  await user.click(screen.getByRole('button', { name: '重试' }))
  expect(refetch).toHaveBeenCalledOnce()
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})
