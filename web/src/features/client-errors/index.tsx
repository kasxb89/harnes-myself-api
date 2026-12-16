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
import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { canAccessAdminRoute } from '@/lib/admin-permissions'
import { useAuthStore } from '@/stores/auth-store'

import { getClientErrors } from './api'
import { useClientErrorColumns } from './columns'
import { ClientErrorFilterBar } from './filter-bar'
import type { ClientErrorFilters, ClientErrorRecord } from './types'

const EMPTY_RECORDS: ClientErrorRecord[] = []
function initialFilters(): ClientErrorFilters {
  const end = Math.floor(Date.now() / 1000)
  return {
    p: 1,
    page_size: 20,
    start_timestamp: end - 7 * 86400,
    end_timestamp: end,
  }
}
export function ClientErrorsPage() {
  const { t } = useTranslation()
  const user = useAuthStore((state) => state.auth.user)
  const allowed = canAccessAdminRoute(user, '/client-errors')
  const [filters, setFilters] = useState<ClientErrorFilters>(initialFilters)
  const invalidRange =
    filters.start_timestamp === undefined ||
    filters.end_timestamp === undefined ||
    filters.start_timestamp <= 0 ||
    filters.start_timestamp > filters.end_timestamp ||
    filters.end_timestamp - filters.start_timestamp > 31 * 86400
  const reports = useQuery({
    queryKey: ['client-errors', allowed ? user?.id : null, filters],
    gcTime: 0,
    queryFn: () => getClientErrors(filters),
    enabled: allowed && !invalidRange,
    retry: false,
    meta: { errorToast: false },
  })
  const result =
    allowed && !reports.isError && !invalidRange ? reports.data : undefined
  const columns = useClientErrorColumns()
  const { table } = useDataTable({
    columns,
    data: result?.items ?? EMPTY_RECORDS,
    getRowId: (entry) => String(entry.id),
    totalCount: result?.total ?? 0,
    pagination: { pageIndex: filters.p - 1, pageSize: filters.page_size },
    onPaginationChange: (updater) => {
      if (reports.isFetching || reports.isError || invalidRange || !allowed) {
        return
      }
      setFilters((previous) => {
        const current = {
          pageIndex: previous.p - 1,
          pageSize: previous.page_size,
        }
        const next = typeof updater === 'function' ? updater(current) : updater
        return {
          ...previous,
          p: next.pageSize === previous.page_size ? next.pageIndex + 1 : 1,
          page_size: next.pageSize,
        }
      })
    },
    enableRowSelection: false,
    enableSorting: false,
    manualFiltering: true,
    manualPagination: true,
  })
  const refresh = () => {
    if (allowed && !invalidRange) void reports.refetch()
  }
  if (!allowed) return <ErrorState title={t('Access denied')} />
  return (
    <SectionPageLayout fixedContent>
      <SectionPageLayout.Title>
        {t('Client tool errors')}
      </SectionPageLayout.Title>
      <SectionPageLayout.Content>
        <div className='flex h-full min-h-0 flex-col gap-3'>
          <Alert>
            <AlertDescription>
              {t(
                'Client reports do not establish an API or upstream failure and are excluded from usage and billing statistics.'
              )}
            </AlertDescription>
          </Alert>
          <ClientErrorFilterBar
            table={table}
            filters={filters}
            onChange={(patch) =>
              setFilters((previous) => ({ ...previous, ...patch, p: 1 }))
            }
            onSearch={refresh}
            onReset={() => setFilters(initialFilters())}
            isFetching={reports.isFetching}
          />
          {invalidRange && (
            <Alert variant='destructive'>
              <AlertDescription>
                {t('Choose a time range of up to 31 days.')}
              </AlertDescription>
            </Alert>
          )}
          {reports.isError ? (
            <ErrorState
              title={t('Failed to load client error reports')}
              onRetry={refresh}
            />
          ) : (
            <>
              {reports.isPending && !invalidRange && (
                <span
                  role='status'
                  aria-label={t('Loading client error reports')}
                  className='sr-only'
                >
                  {t('Loading client error reports')}
                </span>
              )}
              {!invalidRange && (
                <DataTablePage
                  table={table}
                  columns={columns}
                  isLoading={reports.isPending}
                  isFetching={reports.isFetching}
                  emptyTitle={t('No client error reports')}
                  toolbarProps={null}
                  className='h-auto min-h-0 flex-1'
                  applyHeaderSize
                  getColumnClassName={() => 'py-2'}
                />
              )}
            </>
          )}
        </div>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
