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
import { getCoreRowModel, useReactTable } from '@tanstack/react-table'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { DataTablePagination, StaticDataTable } from '@/components/data-table'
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
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { api } from '@/lib/api'
import { formatTimestamp } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import {
  AuthOperationError,
  authRequestOptions,
  authResult,
} from '@/lib/secure-verification'

type License = {
  id: number
  name: string
  code_hint: string
  user_id: number
  status: string
  bound_at: number
  hardware_hash: string
  expires_at: number
}
type Issued = { license: License; activation_code: string }
type Manage = { id: number; action: 'revoke' | 'unbind' }
const queryKey = ['workbench-licenses']
export function WorkbenchLicenses() {
  const { t } = useTranslation()
  const schema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t('Enter a license name (up to 120 characters).'))
      .max(120, t('Enter a license name (up to 120 characters).')),
    days: z
      .number()
      .int(t('Enter a whole number.'))
      .min(0, t('Enter 0 to 3650 days.'))
      .max(3650, t('Enter 0 to 3650 days.')),
  })
  const client = useQueryClient()
  const verification = useSecureVerification()
  const [issued, setIssued] = useState<Issued | null>(null)
  const [target, setTarget] = useState<Manage | null>(null)
  const [pagination, setPagination] = useState({ pageIndex: 0, pageSize: 20 })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { name: '', days: 0 },
  })
  const licenses = useQuery({
    queryKey: [...queryKey, pagination],
    queryFn: () =>
      authResult<{
        items: License[]
        total: number
        signing_public_key: string
        account_required: boolean
        phone_login_ready: boolean
        wechat_pay_ready: boolean
      }>(
        api.get('/api/wechat-service/licenses', {
          ...authRequestOptions,
          params: {
            p: pagination.pageIndex + 1,
            page_size: pagination.pageSize,
          },
        })
      ),
  })
  const table = useReactTable({
    data: licenses.data?.items ?? [],
    columns: [],
    getCoreRowModel: getCoreRowModel(),
    manualPagination: true,
    rowCount: licenses.data?.total ?? 0,
    state: { pagination },
    onPaginationChange: setPagination,
  })
  const create = useMutation({
    retry: false,
    mutationFn: async (value: z.infer<typeof schema>) => {
      const request = {
        name: value.name,
        token_id: 0,
        expires_at: value.days
          ? Math.floor(Date.now() / 1000) + value.days * 86400
          : 0,
      }
      const proof = await verification.requestVerification({
        scope: 'admin.workbench_license.issue',
        context: request,
        title: t('Verify software license issuance'),
        description: t(
          licenses.data?.account_required
            ? 'Codes open a phone account without binding a computer. Only the latest login stays online; the wallet stays with the account.'
            : 'The activation code binds one computer. The linked token controls model access and quota.'
        ),
      })
      if (!proof) return
      const data = await authResult<Issued>(
        api.post('/api/wechat-service/licenses', request, {
          ...authRequestOptions,
          headers: { 'X-Security-Proof': proof.proof_token },
        })
      )
      setIssued(data)
      await client.invalidateQueries({ queryKey })
    },
    onError: (error) => handleServerError(AuthOperationError.from(error)),
  })
  const manage = useMutation({
    retry: false,
    mutationFn: async (request: Manage) => {
      const proof = await verification.requestVerification({
        scope: 'admin.workbench_license.manage',
        context: request,
        title: t('Verify software license change'),
        description: licenses.data?.account_required
          ? t(
              'Revoking this code invalidates sessions using it. The account and wallet are retained.'
            )
          : t(
              'Existing device sessions will stop working. A new activation is required after unbinding.'
            ),
      })
      if (!proof) return
      await authResult<null>(
        api.post('/api/wechat-service/licenses/manage', request, {
          ...authRequestOptions,
          headers: { 'X-Security-Proof': proof.proof_token },
        })
      )
      if (issued?.license.id === request.id) setIssued(null)
      setTarget(null)
      await client.invalidateQueries({ queryKey })
    },
    onError: (error) => handleServerError(AuthOperationError.from(error)),
  })
  const busy = create.isPending || manage.isPending
  return (
    <section
      className='flex min-w-0 flex-col gap-5'
      aria-label={t('Customer service activation codes')}
    >
      <p className='text-muted-foreground max-w-prose text-sm'>
        {licenses.data?.account_required
          ? t(
              'Codes open a phone account without binding a computer. Only the latest login stays online; the wallet stays with the account.'
            )
          : t(
              'Customers verify their phone before activation. Codes bind to that account and computer; top-ups and model usage share the same account wallet.'
            )}
      </p>
      <p className='text-muted-foreground text-sm'>
        {t('Phone sign-in')}:{' '}
        {t(licenses.data?.phone_login_ready ? 'Ready' : 'Not configured')} ·{' '}
        {t('WeChat Pay')}:{' '}
        {t(licenses.data?.wechat_pay_ready ? 'Ready' : 'Not configured')}
      </p>
      {!licenses.data?.account_required && (
        <p role='status'>
          {t(
            'Enable independent customer service account mode before issuing codes.'
          )}
        </p>
      )}
      <Form {...form}>
        <form
          noValidate
          className='grid gap-3 sm:grid-cols-3'
          onSubmit={form.handleSubmit((value) => create.mutate(value))}
        >
          <FormField
            control={form.control}
            name='name'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('License name')}</FormLabel>
                <FormControl>
                  <Input {...field} maxLength={120} disabled={busy} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name='days'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('Validity in days (0 = permanent)')}</FormLabel>
                <FormControl>
                  <Input
                    {...field}
                    type='number'
                    min={0}
                    max={3650}
                    disabled={busy}
                    onChange={(event) =>
                      field.onChange(Number(event.target.value))
                    }
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <Button
            className='justify-self-start'
            type='submit'
            disabled={
              busy || Boolean(issued) || !licenses.data?.account_required
            }
          >
            {t('Generate activation code')}
          </Button>
        </form>
      </Form>
      {issued && (
        <div
          role='status'
          className='bg-muted flex flex-wrap items-center gap-3 rounded-md p-4'
        >
          <div className='min-w-0 flex-1'>
            <p className='font-medium'>{issued.license.name}</p>
            <p className='font-mono break-all'>{issued.activation_code}</p>
            <p className='text-muted-foreground text-sm'>
              {t(
                'Shown once. Copy this activation code before closing this page.'
              )}
            </p>
          </div>
          <CopyButton
            value={issued.activation_code}
            variant='outline'
            size='sm'
            aria-label={t('Copy activation code')}
          >
            {t('Copy activation code')}
          </CopyButton>
          <Button variant='ghost' onClick={() => setIssued(null)}>
            {t('Dismiss')}
          </Button>
        </div>
      )}
      {licenses.isPending && <LoadingState />}
      {licenses.isError && (
        <ErrorState onRetry={() => void licenses.refetch()} />
      )}
      {licenses.data && (
        <>
          <StaticDataTable
            data={licenses.data.items}
            getRowKey={(license) => license.id}
            emptyContent={t('No software activation codes yet.')}
            columns={[
              {
                id: 'name',
                header: t('License name'),
                cell: (license) => license.name,
              },
              {
                id: 'owner',
                header: t('Owner account ID'),
                cell: (license) =>
                  license.user_id
                    ? `#${license.user_id}`
                    : t('Awaiting activation'),
              },
              {
                id: 'hint',
                header: t('Code suffix'),
                cell: (license) => license.code_hint,
              },
              {
                id: 'status',
                header: t('Status'),
                cell: (license) => {
                  if (license.status === 'revoked') return t('Revoked')
                  if (
                    license.expires_at &&
                    license.expires_at * 1000 <= Date.now()
                  ) {
                    return t('Expired')
                  }
                  if (licenses.data?.account_required) {
                    return license.user_id
                      ? t('Account opened')
                      : t('Awaiting activation')
                  }
                  return license.bound_at
                    ? t('Computer bound')
                    : t('Awaiting activation')
                },
              },
              {
                id: 'expiry',
                header: t('Validity'),
                cell: (license) =>
                  license.expires_at
                    ? formatTimestamp(license.expires_at)
                    : t('Permanent'),
              },
              {
                id: 'actions',
                header: t('Actions'),
                cell: (license) => (
                  <div className='flex flex-wrap gap-2'>
                    {!licenses.data?.account_required && (
                      <Button
                        size='sm'
                        variant='outline'
                        disabled={
                          busy ||
                          license.status === 'revoked' ||
                          !license.bound_at
                        }
                        onClick={() =>
                          setTarget({ id: license.id, action: 'unbind' })
                        }
                      >
                        {t('Unbind computer')}
                      </Button>
                    )}
                    <Button
                      size='sm'
                      variant='ghost'
                      disabled={busy || license.status === 'revoked'}
                      onClick={() =>
                        setTarget({ id: license.id, action: 'revoke' })
                      }
                    >
                      {t('Revoke')}
                    </Button>
                  </div>
                ),
              },
            ]}
          />
          <DataTablePagination table={table} compact />
          <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-sm'>
            <span>{t('Release verification public key')}</span>
            <code className='min-w-0 break-all'>
              {licenses.data.signing_public_key}
            </code>
            <CopyButton
              value={licenses.data.signing_public_key}
              aria-label={t('Copy verification public key')}
            />
          </div>
        </>
      )}
      <ConfirmDialog
        open={Boolean(target) && !verification.isActive}
        onOpenChange={(open) => {
          if (!open && !busy) setTarget(null)
        }}
        title={
          target?.action === 'unbind'
            ? t('Unbind computer')
            : t('Revoke software license')
        }
        desc={
          licenses.data?.account_required
            ? t(
                'Revoking this code invalidates sessions using it. The account and wallet are retained.'
              )
            : t(
                'Existing device sessions will stop working. A new activation is required after unbinding.'
              )
        }
        destructive
        isLoading={busy}
        handleConfirm={() => {
          if (target) manage.mutate(target)
        }}
      />
      <SecureVerificationDialog {...verification.dialogProps} />
    </section>
  )
}
