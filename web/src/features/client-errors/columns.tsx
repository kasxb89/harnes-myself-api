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
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { TruncatedCell } from '@/components/data-table'
import { Badge } from '@/components/ui/badge'
import { toIntlLocale } from '@/i18n/languages'
import dayjs from '@/lib/dayjs'
import { formatNumber } from '@/lib/format'

import {
  CLIENT_ERROR_CODE_LABELS,
  CLIENT_ERROR_STAGE_LABELS,
} from './constants'
import type { ClientErrorRecord } from './types'

export function useClientErrorColumns(): ColumnDef<ClientErrorRecord>[] {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return useMemo(
    () => [
      {
        accessorKey: 'received_at',
        header: t('Received at'),
        size: 180,
        cell: ({ row }) => (
          <span className='font-mono tabular-nums'>
            {dayjs.unix(row.original.received_at).format('YYYY-MM-DD HH:mm:ss')}
          </span>
        ),
        meta: { label: t('Received at'), mobileTitle: true },
      },
      {
        accessorKey: 'username',
        header: t('User'),
        size: 150,
        cell: ({ row }) => (
          <div className='min-w-0'>
            <TruncatedCell>{row.original.username || '—'}</TruncatedCell>
            <span className='text-muted-foreground text-xs'>
              ID: {formatNumber(row.original.user_id, locale)}
            </span>
          </div>
        ),
        meta: { label: t('User') },
      },
      {
        accessorKey: 'source',
        header: t('Source'),
        size: 230,
        cell: () => (
          <Badge variant='outline'>{t('Client report (source=client)')}</Badge>
        ),
        meta: { label: t('Source') },
      },
      {
        accessorKey: 'tool',
        header: t('Tool'),
        size: 210,
        cell: ({ row }) => (
          <TruncatedCell className='font-mono'>
            {row.original.tool}
          </TruncatedCell>
        ),
        meta: { label: t('Tool') },
      },
      {
        accessorKey: 'model',
        header: t('Model'),
        size: 180,
        cell: ({ row }) => (
          <TruncatedCell>{row.original.model || '—'}</TruncatedCell>
        ),
        meta: { label: t('Model') },
      },
      {
        accessorKey: 'code',
        header: t('Error code'),
        size: 300,
        cell: ({ row }) => (
          <div className='space-y-1'>
            <TruncatedCell className='font-mono text-xs'>
              {row.original.code}
            </TruncatedCell>
            <div className='text-muted-foreground text-sm'>
              {t(CLIENT_ERROR_CODE_LABELS[row.original.code])}
            </div>
          </div>
        ),
        meta: { label: t('Error code') },
      },
      {
        accessorKey: 'stage',
        header: t('Stage'),
        size: 120,
        cell: ({ row }) => t(CLIENT_ERROR_STAGE_LABELS[row.original.stage]),
        meta: { label: t('Stage') },
      },
    ],
    [locale, t]
  )
}
