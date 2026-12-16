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
import type { Table } from '@tanstack/react-table'
import { useTranslation } from 'react-i18next'

import { Combobox } from '@/components/ui/combobox'
import { CompactDateTimeRangePicker } from '@/features/usage-logs/components/compact-date-time-range-picker'
import {
  LogsFilterField,
  LogsFilterInput,
  LogsFilterToolbar,
} from '@/features/usage-logs/components/logs-filter-toolbar'

import {
  CLIENT_ERROR_CODES,
  CLIENT_ERROR_CODE_LABELS,
  CLIENT_ERROR_STAGES,
  CLIENT_ERROR_STAGE_LABELS,
} from './constants'
import type {
  ClientErrorCode,
  ClientErrorFilters,
  ClientErrorRecord,
  ClientErrorStage,
} from './types'

export function ClientErrorFilterBar(props: {
  table: Table<ClientErrorRecord>
  filters: ClientErrorFilters
  onChange: (patch: Partial<ClientErrorFilters>) => void
  isFetching: boolean
  onSearch: () => void
  onReset: () => void
}) {
  const { t } = useTranslation()
  const dateFilter = (
    <LogsFilterField wide>
      <CompactDateTimeRangePicker
        start={
          props.filters.start_timestamp === undefined
            ? undefined
            : new Date(props.filters.start_timestamp * 1000)
        }
        end={
          props.filters.end_timestamp === undefined
            ? undefined
            : new Date(props.filters.end_timestamp * 1000)
        }
        onChange={(range) =>
          props.onChange({
            start_timestamp: range.start
              ? Math.floor(range.start.getTime() / 1000)
              : undefined,
            end_timestamp: range.end
              ? Math.min(
                  Math.floor(Date.now() / 1000),
                  Math.floor(range.end.getTime() / 1000)
                )
              : undefined,
          })
        }
      />
    </LogsFilterField>
  )
  const primary = (
    <>
      <LogsFilterField>
        <Combobox
          aria-label={t('Error code')}
          className='w-full'
          value={props.filters.code ?? 'all'}
          options={[
            { value: 'all', label: t('All error codes') },
            ...CLIENT_ERROR_CODES.map((code) => ({
              value: code,
              label: t(CLIENT_ERROR_CODE_LABELS[code]),
            })),
          ]}
          onValueChange={(value) => {
            if (value !== null) {
              props.onChange({
                code: value === 'all' ? undefined : (value as ClientErrorCode),
              })
            }
          }}
        />
      </LogsFilterField>
      <LogsFilterField>
        <Combobox
          aria-label={t('Stage')}
          className='w-full'
          value={props.filters.stage ?? 'all'}
          options={[
            { value: 'all', label: t('All stages') },
            ...CLIENT_ERROR_STAGES.map((stage) => ({
              value: stage,
              label: t(CLIENT_ERROR_STAGE_LABELS[stage]),
            })),
          ]}
          onValueChange={(value) => {
            if (value !== null) {
              props.onChange({
                stage:
                  value === 'all' ? undefined : (value as ClientErrorStage),
              })
            }
          }}
        />
      </LogsFilterField>
    </>
  )
  const advanced = (
    <>
      <LogsFilterField>
        <LogsFilterInput
          aria-label={t('Username')}
          placeholder={t('Username')}
          value={props.filters.username ?? ''}
          maxLength={64}
          onChange={(event) =>
            props.onChange({ username: event.target.value || undefined })
          }
        />
      </LogsFilterField>
      <LogsFilterField>
        <LogsFilterInput
          aria-label={t('Model')}
          placeholder={t('Model')}
          value={props.filters.model ?? ''}
          maxLength={255}
          onChange={(event) =>
            props.onChange({ model: event.target.value || undefined })
          }
        />
      </LogsFilterField>
    </>
  )
  const advancedCount = [props.filters.username, props.filters.model].filter(
    Boolean
  ).length
  const count =
    advancedCount +
    [props.filters.code, props.filters.stage].filter(Boolean).length
  return (
    <LogsFilterToolbar
      table={props.table}
      primaryFilters={
        <>
          {dateFilter}
          {primary}
        </>
      }
      advancedFilters={advanced}
      mobilePinnedFilters={dateFilter}
      mobileFilters={
        <>
          {primary}
          {advanced}
        </>
      }
      mobileFilterCount={count}
      advancedFilterCount={advancedCount}
      hasActiveFilters
      hasAdvancedActiveFilters={advancedCount > 0}
      searchLoading={props.isFetching}
      onSearch={props.onSearch}
      onReset={props.onReset}
    />
  )
}
