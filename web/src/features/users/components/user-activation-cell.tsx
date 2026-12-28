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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { CopyButton } from '@/components/copy-button'
import { Dialog } from '@/components/dialog'
import { StatusBadge } from '@/components/status-badge'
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
import { api } from '@/lib/api'
import { formatTimestampToDate } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import {
  AuthOperationError,
  authRequestOptions,
  authResult,
} from '@/lib/secure-verification'

import {
  userActivationsQueryKey,
  type UserActivation,
  type UserActivationsState,
} from '../activation'
import type { User } from '../types'
import { useUsers } from './users-provider'

export function UserActivationCell(props: {
  user: Pick<User, 'id' | 'username'>
  activation?: UserActivation
  state?: UserActivationsState
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const { requestVerification, verificationActive } = useUsers()
  const [open, setOpen] = useState(false)
  const [editing, setEditing] = useState(false)
  const schema = z.object({
    days: z
      .number({ error: t('Enter 1 to 3650 days.') })
      .int(t('Enter a whole number.'))
      .min(1, t('Enter 1 to 3650 days.'))
      .max(3650, t('Enter 1 to 3650 days.')),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { days: props.activation?.duration_days || 30 },
  })
  const actionLabel = t(
    props.activation ? 'Reset activation code' : 'Generate activation code'
  )
  const create = useMutation({
    retry: false,
    mutationFn: async (values: z.infer<typeof schema>) => {
      const request = {
        name: '',
        token_id: 0,
        expires_at: 0,
        user_id: props.user.id,
        duration_days: values.days,
      }
      const proof = await requestVerification({
        scope: 'admin.workbench_license.issue',
        context: request,
        title: t('Verify software license issuance'),
        description: t(
          'Issue a {{days}}-day activation code for {{username}}.',
          { days: values.days, username: props.user.username }
        ),
      })
      if (!proof) return
      await authResult(
        api.post('/api/wechat-service/licenses', request, {
          ...authRequestOptions,
          headers: { 'X-Security-Proof': proof.proof_token },
        })
      )
      setOpen(false)
      await client.invalidateQueries({ queryKey: userActivationsQueryKey })
      toast.success(t('Activation code updated'))
    },
    onError: (error) => handleServerError(AuthOperationError.from(error)),
  })
  if (props.state?.isPending) {
    return (
      <span className='text-muted-foreground text-sm' role='status'>
        {t('Loading...')}
      </span>
    )
  }
  if (props.state?.isError) {
    return (
      <Button size='sm' variant='outline' onClick={props.state.refetch}>
        {t('Retry')}
      </Button>
    )
  }
  const activation = props.activation
  let statusLabel = t('Not activated')
  let statusVariant: 'neutral' | 'success' | 'warning' = 'neutral'
  if (activation?.status === 'pending') {
    statusLabel = t('Awaiting activation')
  } else if (activation?.status === 'revoked') {
    statusLabel = t('Revoked')
  } else if (
    activation?.expires_at &&
    activation.expires_at <= Date.now() / 1000
  ) {
    statusLabel = t('Expired')
    statusVariant = 'warning'
  } else if (activation?.status === 'enabled') {
    statusLabel = t('Active')
    statusVariant = 'success'
  }
  return (
    <div className='flex min-w-0 flex-wrap items-center gap-2 whitespace-normal'>
      <StatusBadge
        label={statusLabel}
        variant={statusVariant}
        copyable={false}
      />
      <Button
        variant='ghost'
        size='sm'
        aria-label={
          activation
            ? t('View details')
            : t('{{action}} for {{username}}', {
                action: actionLabel,
                username: props.user.username,
              })
        }
        onClick={() => {
          form.reset({ days: activation?.duration_days || 30 })
          setEditing(!activation)
          setOpen(true)
        }}
      >
        {activation ? t('View details') : actionLabel}
      </Button>
      <Dialog
        open={open && !verificationActive}
        onOpenChange={(value) => {
          if (!create.isPending) setOpen(value)
        }}
        title={editing ? actionLabel : t('Activation code details')}
        description={
          editing
            ? t(
                'Issue a code for {{username}}. Duration starts after the account activates it.',
                { username: props.user.username }
              )
            : props.user.username
        }
        contentClassName='sm:max-w-md'
      >
        {!editing && (
          <div className='space-y-5 text-sm'>
            {activation?.code && (
              <div className='grid grid-cols-[minmax(0,1fr)_auto] items-start gap-2'>
                <code className='block min-w-0 pt-1 font-mono leading-relaxed [overflow-wrap:anywhere] whitespace-normal select-all'>
                  {activation.code}
                </code>
                <CopyButton
                  value={activation.code}
                  aria-label={t('Copy activation code')}
                  className='size-7'
                />
              </div>
            )}
            <div className='flex flex-wrap items-center gap-2'>
              <StatusBadge
                label={statusLabel}
                variant={statusVariant}
                copyable={false}
              />
              {Boolean(activation?.duration_days) && (
                <span>
                  {t('{{days}} days', { days: activation?.duration_days })}
                </span>
              )}
            </div>
            {activation && activation.expires_at > 0 && (
              <p className='text-muted-foreground'>
                {t('Expires at')}:{' '}
                {formatTimestampToDate(activation.expires_at)}
              </p>
            )}
            {activation?.status === 'pending' && (
              <p className='text-muted-foreground'>
                {t('Duration starts on activation')}
              </p>
            )}
            <div className='flex justify-end'>
              <Button
                variant='outline'
                size='sm'
                aria-label={t('{{action}} for {{username}}', {
                  action: actionLabel,
                  username: props.user.username,
                })}
                onClick={() => setEditing(true)}
              >
                {actionLabel}
              </Button>
            </div>
          </div>
        )}
        {editing && (
          <Form {...form}>
            <form
              onSubmit={form.handleSubmit((value) => create.mutate(value))}
              className='space-y-5'
            >
              <FormField
                control={form.control}
                name='days'
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('Usage duration (days)')}</FormLabel>
                    <FormControl>
                      <Input
                        {...field}
                        autoFocus
                        type='number'
                        min={1}
                        max={3650}
                        step={1}
                        onChange={(event) =>
                          field.onChange(event.target.valueAsNumber)
                        }
                      />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
              {props.activation && (
                <p className='text-destructive text-sm'>
                  {t(
                    'Reset immediately invalidates the old code and stops its relay sessions. Phone login and balance are retained.'
                  )}
                </p>
              )}
              <div className='flex justify-end gap-2'>
                <Button
                  type='button'
                  variant='outline'
                  disabled={create.isPending}
                  onClick={() =>
                    activation ? setEditing(false) : setOpen(false)
                  }
                >
                  {t('Cancel')}
                </Button>
                <Button type='submit' disabled={create.isPending}>
                  {actionLabel}
                </Button>
              </div>
            </form>
          </Form>
        )}
      </Dialog>
    </div>
  )
}
