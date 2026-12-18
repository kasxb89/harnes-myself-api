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
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { ParameterSyncDialog } from '../components/parameter-sync-dialog'
import type {
  ModelParameterReview,
  UnifiedModelDefinition,
} from '../unified-api'

const clients: QueryClient[] = []
const ids = ['ycapi-local-a', 'ycapi-local-b'] as const
let plan: ModelParameterReview
let revision: number
let published: boolean
let saved: Set<string>
let loseDraftReply: string
let losePublishReply: boolean

beforeEach(() => {
  revision = 1
  published = false
  saved = new Set()
  loseDraftReply = ''
  losePublishReply = false
  plan = {
    schema_version: 1,
    revision: 'revision-1',
    review_sha256: 'a'.repeat(64),
    checked_at: '2026-12-18',
    producer: {
      current_sha256: 'b'.repeat(64),
      required_sha256: 'b'.repeat(64),
    },
    ready: true,
    unchanged: [],
    blocked: [],
    entries: ids.map((id) => ({
      model_name: id,
      base_version: `base-${id}`,
      action: 'update_parameters',
      original_sha256: 'c'.repeat(64),
      candidate_sha256: 'd'.repeat(64),
      draft_state: 'missing',
      definition: {
        model_name: id,
        display_name: id,
        kind: 'image',
        enabled: true,
        source: 'Independent local parameter test',
        routes: [],
        pricing: { ModelPrice: 0.2 },
        parameters: { original_reference_mode: 'retained' },
      },
      review: {
        retained_historical_example_ids: ['original'],
        inapplicable_example_ids: [],
      },
    })),
  }
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url !== '/api/option/model_catalog/parameter_review') {
      throw new Error('Unexpected GET')
    }
    const current = structuredClone(plan)
    current.revision = `revision-${revision}`
    current.entries = published
      ? []
      : current.entries.map((entry) => ({
          ...entry,
          draft_state: saved.has(entry.model_name) ? 'reusable' : 'missing',
        }))
    return { data: { success: true, data: current } }
  })
  vi.spyOn(api, 'put').mockImplementation(async (url, body) => {
    if (url !== '/api/option/model_catalog/draft') {
      throw new Error('Unexpected PUT')
    }
    const request = body as {
      revision: string
      base_version: string
      definition: UnifiedModelDefinition
    }
    expect(request.revision).toBe(`revision-${revision}`)
    const original = plan.entries.find(
      (entry) => entry.model_name === request.definition.model_name
    )
    if (!original) throw new Error('Unexpected model draft')
    expect(request.base_version).toBe(original.base_version)
    expect(request.definition).toEqual(original.definition)
    saved.add(original.model_name)
    revision++
    if (loseDraftReply === original.model_name) {
      throw new Error('Synthetic response lost after draft commit')
    }
    return {
      data: {
        success: true,
        data: {
          schema_version: 1,
          revision: `revision-${revision}`,
          entries: [
            {
              model_name: original.model_name,
              base_version: original.base_version,
              definition: original.definition,
              draft: {
                base_version: original.base_version,
                definition: original.definition,
              },
            },
          ],
          channels: [],
          history: [],
        },
      },
    }
  })
  vi.spyOn(api, 'post').mockImplementation(async (url, body) => {
    if (url !== '/api/option/model_catalog/publish') {
      throw new Error('Unexpected POST')
    }
    expect(body).toEqual({
      revision: `revision-${revision}`,
      models: ids,
      rollback_version: '',
    })
    published = true
    revision++
    if (losePublishReply) {
      throw new Error('Synthetic response lost after publication commit')
    }
    return {
      data: {
        success: true,
        data: {
          schema_version: 1,
          revision: `revision-${revision}`,
          entries: [],
          channels: [],
          history: [],
        },
      },
    }
  })
})

afterEach(() => {
  for (const client of clients.splice(0)) client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function show(disabled = false) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  render(
    <QueryClientProvider client={client}>
      <ParameterSyncDialog disabled={disabled} />
    </QueryClientProvider>
  )
}

test('review saves exact drafts with chained revisions then publishes the saved set once', async () => {
  const user = userEvent.setup()
  show()
  expect(api.get).not.toHaveBeenCalled()
  await user.click(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  )
  await screen.findByRole('dialog', {
    name: 'Review upstream parameter updates',
  })
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
    ).toBeEnabled()
  )
  expect(api.put).not.toHaveBeenCalled()
  await user.click(
    screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
  )
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Publish parameter updates' })
    ).toBeEnabled()
  )
  expect(api.put).toHaveBeenCalledTimes(2)
  expect(api.put).toHaveBeenLastCalledWith(
    '/api/option/model_catalog/draft',
    expect.objectContaining({
      revision: 'revision-2',
      definition: plan.entries[1]?.definition,
    }),
    { params: { model: ids[1] } }
  )
  await user.click(
    screen.getByRole('button', { name: 'Publish parameter updates' })
  )
  await user.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Publish parameter updates',
    })
  )
  await screen.findByText('No pending parameter updates')
  expect(api.post).toHaveBeenCalledTimes(1)
})

test('lost draft and publication acknowledgements require a fresh read and never repeat committed writes', async () => {
  loseDraftReply = ids[1]
  losePublishReply = true
  const user = userEvent.setup()
  show()
  await user.click(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  )
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
    ).toBeEnabled()
  )
  await user.click(
    screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
  )
  await screen.findByText(
    'Changes stopped. Read current drafts before continuing; an unconfirmed write is not repeated.'
  )
  expect(api.put).toHaveBeenCalledTimes(2)
  expect(api.post).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Read current drafts' }))
  await waitFor(() =>
    expect(
      screen.getByRole('button', { name: 'Publish parameter updates' })
    ).toBeEnabled()
  )
  expect(
    screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
  ).toBeDisabled()
  expect(api.put).toHaveBeenCalledTimes(2)
  await user.click(
    screen.getByRole('button', { name: 'Publish parameter updates' })
  )
  await user.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Publish parameter updates',
    })
  )
  await screen.findByText(
    'Changes stopped. Read current drafts before continuing; an unconfirmed write is not repeated.'
  )
  expect(api.post).toHaveBeenCalledTimes(1)
  await user.click(screen.getByRole('button', { name: 'Read current drafts' }))
  await screen.findByText('No pending parameter updates')
  expect(api.put).toHaveBeenCalledTimes(2)
  expect(api.post).toHaveBeenCalledTimes(1)
})

test('a missing reviewed producer prevents saves and dirty editing prevents opening a review', async () => {
  plan.ready = false
  plan.producer.current_sha256 = 'e'.repeat(64)
  const user = userEvent.setup()
  show()
  await user.click(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  )
  await screen.findByText(
    'Activate the reviewed native producer before saving parameter updates.'
  )
  expect(
    screen.getByRole('button', { name: 'Save reviewed parameter drafts' })
  ).toBeDisabled()
  expect(
    screen.getByRole('button', { name: 'Publish parameter updates' })
  ).toBeDisabled()
  expect(api.put).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

test('unsaved local editing keeps the parameter workflow closed without reading a proposal', () => {
  show(true)
  expect(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  ).toBeDisabled()
  expect(api.get).not.toHaveBeenCalled()
})

test('review actions wrap within the dialog when translated labels need more room', async () => {
  const user = userEvent.setup()
  show()
  await user.click(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  )
  const dialog = await screen.findByRole('dialog', {
    name: 'Review upstream parameter updates',
  })
  const footer = within(dialog)
    .getByRole('button', { name: 'Export parameter review' })
    .closest('[data-slot="dialog-footer"]')
  expect(footer).toHaveClass('sm:flex-wrap')
})

test('export downloads the displayed review without another request or any configuration write', async () => {
  const createObjectURL = vi.fn((_blob: Blob) => 'blob:parameter-review')
  const revokeObjectURL = vi.fn()
  vi.stubGlobal(
    'URL',
    class extends URL {
      static createObjectURL = createObjectURL
      static revokeObjectURL = revokeObjectURL
    }
  )
  let downloadedFilename = ''
  const click = vi
    .spyOn(HTMLAnchorElement.prototype, 'click')
    .mockImplementation(function (this: HTMLAnchorElement) {
      downloadedFilename = this.download
    })
  const user = userEvent.setup()
  show()
  await user.click(
    screen.getByRole('button', { name: 'Synchronize upstream parameters' })
  )
  const download = await screen.findByRole('button', {
    name: 'Export parameter review',
  })
  await waitFor(() => expect(download).toBeEnabled())
  await user.click(download)
  expect(createObjectURL).toHaveBeenCalledOnce()
  const blob = createObjectURL.mock.calls[0]?.[0] as Blob | undefined
  expect(blob).toBeInstanceOf(Blob)
  if (!blob) throw new Error('Missing exported review')
  const text = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.addEventListener('load', () => resolve(String(reader.result)), {
      once: true,
    })
    reader.addEventListener('error', () => reject(reader.error), { once: true })
    reader.readAsText(blob)
  })
  expect(JSON.parse(text)).toEqual(plan)
  expect(click).toHaveBeenCalledOnce()
  expect(downloadedFilename).toBe(
    `model-parameter-review-2026-12-18-${'a'.repeat(16)}.json`
  )
  expect(revokeObjectURL).toHaveBeenCalledWith('blob:parameter-review')
  expect(api.get).toHaveBeenCalledOnce()
  expect(api.put).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})
