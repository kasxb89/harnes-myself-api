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
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'

import { type StatusData, statusQueryOptions } from '@/lib/status-query'
import { Route as PresetRoute } from '@/routes/_authenticated/chat/$chatId'

it('opens web presets in a sandbox while retaining scripts and forms', async () => {
  const client = new QueryClient()
  const status: StatusData = {
    chats: [{ Demo: 'https://chat.example.org/' }],
  }
  client.setQueryData(statusQueryOptions.queryKey, status)
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const preset = createRoute({
    getParentRoute: () => auth,
    path: 'chat/$chatId',
    component: PresetRoute.options.component,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([preset])]),
    history: createMemoryHistory({ initialEntries: ['/chat/0'] }),
  })
  await router.load()
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const frame = await screen.findByTitle('Chat preset: Demo')
  expect(frame).toHaveAttribute('src', 'https://chat.example.org/')
  const permissions = frame.getAttribute('sandbox')?.split(' ')
  expect(permissions).toEqual(
    expect.arrayContaining(['allow-scripts', 'allow-forms'])
  )
  expect(permissions).not.toContain('allow-same-origin')
  unmount()
  client.clear()
})
