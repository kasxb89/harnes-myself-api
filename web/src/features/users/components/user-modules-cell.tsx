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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { authRequestOptions, authResult } from '@/lib/secure-verification'

import {
  serviceModules,
  userModulesQueryKey,
  type ServiceModule,
  type UserModulesState,
} from '../modules'
import type { User } from '../types'

export function UserModulesCell(props: {
  user: Pick<User, 'id' | 'username'>
  state?: UserModulesState
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [selected, setSelected] = useState<ServiceModule[]>([])
  const [revision, setRevision] = useState(0)
  const grant = props.state?.items[props.user.id]
  const save = useMutation({
    retry: false,
    mutationFn: () =>
      authResult(
        api.post(
          '/api/wechat-service/module-access',
          {
            user_id: props.user.id,
            modules: selected,
            revision,
          },
          authRequestOptions
        )
      ),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: userModulesQueryKey })
      setOpen(false)
      toast.success(t('Platform permissions updated'))
    },
    onError: (error) => {
      handleServerError(error)
      props.state?.refetch()
    },
  })
  if (props.state?.isError) {
    return (
      <Button size='sm' variant='outline' onClick={props.state.refetch}>
        {t('Retry')}
      </Button>
    )
  }
  return (
    <>
      <Button
        variant='ghost'
        size='sm'
        disabled={props.state?.isPending || !grant}
        onClick={() => {
          setSelected([...(grant?.modules ?? [])])
          setRevision(grant?.revision ?? 0)
          setOpen(true)
        }}
      >
        {props.state?.isPending
          ? t('Loading...')
          : t('Platforms · {{count}} enabled', {
              count: grant?.modules.length ?? 0,
            })}
      </Button>
      <Dialog
        open={open}
        onOpenChange={(value) => {
          if (!save.isPending) setOpen(value)
        }}
        title={t('Platform permissions')}
        description={t(
          'Choose platforms for {{username}}. Each platform has its own local knowledge and reception switch.',
          { username: props.user.username }
        )}
        footer={
          <Button disabled={save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? t('Saving...') : t('Save')}
          </Button>
        }
      >
        <div className='divide-y'>
          {Object.entries(serviceModules).map(([key, name]) => (
            <div
              key={key}
              className='flex items-center justify-between gap-4 py-3'
            >
              <span id={`platform-${props.user.id}-${key}`}>{t(name)}</span>
              <Switch
                aria-labelledby={`platform-${props.user.id}-${key}`}
                checked={selected.includes(key as ServiceModule)}
                disabled={save.isPending}
                onCheckedChange={(on) =>
                  setSelected((values) =>
                    on
                      ? [...values, key as ServiceModule]
                      : values.filter((value) => value !== key)
                  )
                }
              />
            </div>
          ))}
        </div>
      </Dialog>
    </>
  )
}
