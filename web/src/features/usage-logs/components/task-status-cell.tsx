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
/**
 * Type definitions for usage logs
 */
import { useTranslation } from 'react-i18next'

import { StatusBadge } from '@/components/status-badge'

import { taskStatusMapper } from '../lib/mappers'
import type { TaskLog } from '../types'

export function TaskStatusCell(props: { log: TaskLog }) {
  const { t } = useTranslation()
  const status = props.log.status
  const financial = props.log.financial_resolution
  const model = props.log.properties?.origin_model_name
  const refunded =
    financial?.schema_version === 1 &&
    financial.task_id === props.log.task_id &&
    typeof financial.model === 'string' &&
    financial.model.trim().length > 0 &&
    (!model || financial.model === model) &&
    ['image', 'video', 'audio'].includes(financial.media_kind) &&
    financial.state === 'refunded' &&
    financial.resolution === 'platform_undelivered_refunded' &&
    financial.refund_confirmed === true &&
    financial.original_operation_closed === true &&
    financial.automatic_retry === false &&
    financial.provider_status_at_refund === 'UNKNOWN' &&
    Number.isSafeInteger(financial.refunded_at) &&
    financial.refunded_at > 0 &&
    Array.isArray(financial.funding_sources) &&
    financial.funding_sources.length > 0 &&
    financial.funding_sources.length <= 2 &&
    new Set(financial.funding_sources).size ===
      financial.funding_sources.length &&
    financial.funding_sources.every(
      (source) => source === 'paid' || source === 'gift'
    )

  return (
    <div className='flex flex-col items-start gap-1'>
      <StatusBadge
        label={t(taskStatusMapper.getLabel(status, status || 'Submitting'))}
        variant={taskStatusMapper.getVariant(status)}
        size='sm'
        copyable={false}
        className='-ml-1.5'
      />
      {refunded ? (
        <>
          <StatusBadge
            label={t('Credits returned to the original funding source')}
            variant='success'
            size='sm'
            copyable={false}
            className='-ml-1.5'
          />
          {status === 'UNKNOWN' ? (
            <span className='text-muted-foreground text-xs'>
              {t('Upstream result remains unconfirmed')}
            </span>
          ) : null}
        </>
      ) : null}
    </div>
  )
}
