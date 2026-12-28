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
import { zodResolver } from '@hookform/resolvers/zod'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  AuthOperationError,
  authRequestOptions,
  authResult,
} from '@/lib/secure-verification'

type Context = { id: number; user_id: number; alias: string; platform: string }
type Package = {
  id: number
  series_id: string
  revision: number
  name: string
  context_id: number
}
type Document = { name: string; text: string; sha256: string }
type Content = { name: string; prompt: string; documents: Document[] }

export function WorkbenchPackages() {
  const { t } = useTranslation()
  const client = useQueryClient()
  const verification = useSecureVerification()
  const [contextID, setContextID] = useState(0)
  const [loaded, setLoaded] = useState<Package | null>(null)
  const [documents, setDocuments] = useState<Document[]>([])
  const [notice, setNotice] = useState('')
  const schema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t('Enter a scene name.'))
      .max(40, t('Enter a scene name.')),
    prompt: z
      .string()
      .min(1, t('Enter a system prompt.'))
      .max(30000, t('System prompts are limited to 30000 characters.')),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { name: '', prompt: '' },
  })
  const contexts = useQuery({
    queryKey: ['workbench-contexts'],
    queryFn: () =>
      authResult<{ items: Context[] }>(
        api.get('/api/wechat-service/packages/contexts', authRequestOptions)
      ),
  })
  const packages = useQuery({
    queryKey: ['workbench-packages', contextID],
    enabled: contextID > 0,
    queryFn: () =>
      authResult<{ items: Package[] }>(
        api.get(
          `/api/wechat-service/packages/context/${contextID}`,
          authRequestOptions
        )
      ),
  })
  const publish = useMutation({
    retry: false,
    mutationFn: async (fields: z.infer<typeof schema>) => {
      if (!contextID) {
        throw new Error(t('Choose the account and WeChat identity first.'))
      }
      const content: Content = { ...fields, documents }
      const prepared = await authResult<{ content_hash: string }>(
        api.post(
          '/api/wechat-service/packages/prepare',
          content,
          authRequestOptions
        )
      )
      const binding = {
        context_id: contextID,
        series_id: loaded?.series_id ?? '',
        expected_revision: loaded?.revision ?? 0,
        content_hash: prepared.content_hash,
      }
      const proof = await verification.requestVerification({
        scope: 'admin.workbench_package.publish',
        context: binding,
        title: t('Verify enterprise scene publishing'),
        description: t(
          'This publishes a new version to the selected account and WeChat identity. Clients must accept it before use.'
        ),
      })
      if (!proof) return
      const version = await authResult<Package>(
        api.post(
          '/api/wechat-service/packages',
          { binding, content },
          {
            ...authRequestOptions,
            headers: { 'X-Security-Proof': proof.proof_token },
          }
        )
      )
      setLoaded(version)
      setNotice(
        t('Published. The client can preview and accept this version locally.')
      )
      await client.invalidateQueries({
        queryKey: ['workbench-packages', contextID],
      })
    },
    onError: (error) => handleServerError(AuthOperationError.from(error)),
  })
  const edit = useMutation({
    retry: false,
    mutationFn: async (row: Package) => {
      const value = await authResult<{ package: Package; content: Content }>(
        api.get(`/api/wechat-service/packages/${row.id}`, authRequestOptions)
      )
      if (value.package.context_id !== contextID) {
        throw new Error(t('Choose the account and WeChat identity first.'))
      }
      setLoaded(value.package)
      form.reset({ name: value.content.name, prompt: value.content.prompt })
      setDocuments(value.content.documents)
      setNotice('')
    },
    onError: (error) => handleServerError(AuthOperationError.from(error)),
  })
  const busy = publish.isPending || edit.isPending
  const reset = () => {
    setLoaded(null)
    setDocuments([])
    form.reset({ name: '', prompt: '' })
    setNotice('')
  }
  return (
    <section
      className='flex min-w-0 flex-col gap-5'
      aria-label={t('Enterprise scenes and materials')}
    >
      <p className='text-muted-foreground max-w-prose text-sm'>
        {t(
          'Configure scenes for each enterprise account and WeChat identity. Clients accept the version, then keep prompts, materials and vector indexes locally. No customer chats are uploaded here.'
        )}
      </p>
      {contexts.isPending && <LoadingState />}
      {contexts.isError && (
        <ErrorState onRetry={() => void contexts.refetch()} />
      )}
      <label className='grid gap-2'>
        <span>{t('Target account and WeChat identity')}</span>
        <NativeSelect
          value={contextID}
          disabled={busy}
          onChange={(event) => {
            setContextID(Number(event.target.value))
            reset()
          }}
          aria-label={t('Target account and WeChat identity')}
        >
          <NativeSelectOption value={0}>
            {t('Choose an identity registered by the desktop client')}
          </NativeSelectOption>
          {contexts.data?.items.map((item) => (
            <NativeSelectOption key={item.id} value={item.id}>
              #{item.user_id} · {item.alias} · {item.platform}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </label>
      {contextID > 0 && (
        <>
          <Button
            variant='outline'
            disabled={busy}
            className='self-start'
            onClick={reset}
          >
            {t('New scene')}
          </Button>
          {loaded && (
            <p role='status'>
              {t('Editing as a new version')} · {loaded.revision + 1}
            </p>
          )}
          <Form {...form}>
            <form
              className='grid gap-4'
              onSubmit={form.handleSubmit((value) => publish.mutate(value))}
            >
              <FormField
                control={form.control}
                name='name'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Scene name')}</FormLabel>
                    <FormControl>
                      <Input {...field} maxLength={40} disabled={busy} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
              <FormField
                control={form.control}
                name='prompt'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('System prompt')}</FormLabel>
                    <FormControl>
                      <Textarea
                        {...field}
                        maxLength={30000}
                        rows={10}
                        disabled={busy}
                      />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
              <label className='grid gap-2'>
                <span>
                  {t('Materials (UTF-8 Markdown or text, up to 20 files)')}
                </span>
                <Input
                  type='file'
                  accept='.md,.txt'
                  multiple
                  disabled={busy}
                  onChange={async (event) => {
                    const files = [...(event.target.files ?? [])]
                    event.target.value = ''
                    try {
                      if (
                        files.length > 20 ||
                        files.some((file) => !/\.(md|txt)$/i.test(file.name)) ||
                        files.reduce((size, file) => size + file.size, 0) >
                          1800000
                      ) {
                        throw new Error(
                          t('Materials exceed the allowed file count or size.')
                        )
                      }
                      const values = await Promise.all(
                        files.map(async (file) => ({
                          name: file.name,
                          text: (await file.text()).replaceAll(/\r\n?/g, '\n'),
                          sha256: '',
                        }))
                      )
                      setDocuments(values)
                    } catch (error) {
                      handleServerError(error)
                    }
                  }}
                />
              </label>
              <p className='text-muted-foreground text-sm'>
                {documents.length
                  ? documents.map((doc) => doc.name).join(' · ')
                  : t(
                      'No materials attached. This scene will only use its prompt.'
                    )}
              </p>
              <Button type='submit' disabled={busy} className='self-start'>
                {t('Verify and publish scene version')}
              </Button>
            </form>
          </Form>
          {notice && <p role='status'>{notice}</p>}
          {packages.isPending && <LoadingState />}
          {packages.isError && (
            <ErrorState onRetry={() => void packages.refetch()} />
          )}
          <StaticDataTable
            data={packages.data?.items ?? []}
            getRowKey={(row) => row.id}
            emptyContent={t(
              'No enterprise scenes published for this identity.'
            )}
            columns={[
              { id: 'name', header: t('Scene name'), cell: (row) => row.name },
              {
                id: 'revision',
                header: t('Version'),
                cell: (row) => row.revision,
              },
              {
                id: 'actions',
                header: t('Actions'),
                cell: (row) => (
                  <Button
                    variant='outline'
                    size='sm'
                    disabled={busy}
                    onClick={() => edit.mutate(row)}
                  >
                    {t('Edit as new version')}
                  </Button>
                ),
              },
            ]}
          />
        </>
      )}
      <SecureVerificationDialog {...verification.dialogProps} />
    </section>
  )
}
