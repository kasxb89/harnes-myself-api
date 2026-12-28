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

import { SectionPageLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { api } from '@/lib/api'
import { authRequestOptions, authResult } from '@/lib/secure-verification'

type ChannelStat = {
  channel: string
  products: string[]
  calls: number
  quota: number
  cost_cny: string
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  users: number
  shops: number
}

type ChannelStatsResponse = {
  range: { start: number; end: number }
  currency: string
  quota_per_unit: number
  usd_exchange_rate: number
  items: ChannelStat[]
  total: {
    calls: number
    quota: number
    cost_cny: string
    prompt_tokens: number
    completion_tokens: number
    total_tokens: number
  }
}

const RANGES = [
  { id: '1d', label: 'Today', days: 1 },
  { id: '7d', label: 'Last 7 days', days: 7 },
  { id: '30d', label: 'Last 30 days', days: 30 },
] as const

const CHANNEL_LABELS: Record<string, string> = {
  douyin: 'Douyin',
  pdd: 'Pinduoduo',
  qn: 'Taobao/Qianniu',
  ks: 'Kuaishou',
  wx: 'WeChat Channels',
  xhs: 'Xiaohongshu',
  jd: 'JD',
  ali1688: '1688',
  wechat: 'WeChat customer service',
  wecom: 'WeCom customer service',
  boss: 'BOSS Recruitment',
}

const PRODUCT_LABELS: Record<string, string> = {
  ecommerce: 'E-commerce desktop',
  wechat: 'WeChat customer service',
  wecom: 'WeCom customer service',
  boss: 'BOSS Recruitment',
}

function formatInteger(value: number): string {
  return new Intl.NumberFormat().format(value)
}

export function XiaoshuChannelStats() {
  const { t } = useTranslation()
  const [rangeId, setRangeId] = useState<(typeof RANGES)[number]['id']>('7d')
  const range = RANGES.find((item) => item.id === rangeId) ?? RANGES[1]
  const stats = useQuery({
    queryKey: ['xiaoshu-channel-stats', rangeId],
    queryFn: ({ signal }) => {
      const end = Math.floor(Date.now() / 1000)
      const start =
        rangeId === '1d'
          ? Math.floor(new Date(end * 1000).setHours(0, 0, 0, 0) / 1000)
          : end - range.days * 86400
      return authResult<ChannelStatsResponse>(
        api.get('/api/wechat-service/stats/channels', {
          ...authRequestOptions,
          params: { start, end },
          signal,
        })
      )
    },
    staleTime: 60_000,
    refetchInterval: 60_000,
    refetchOnWindowFocus: true,
  })
  const items = stats.data?.items ?? []
  const total = stats.data?.total

  const channelName = (code: string) => {
    if (code === 'unattributed') return t('Unclassified calls')
    const label = CHANNEL_LABELS[code]
    return label ? t(label) : code
  }
  const productName = (code: string) => {
    const label = PRODUCT_LABELS[code]
    return label ? t(label) : code
  }

  return (
    <SectionPageLayout>
      <SectionPageLayout.Title>{t('Channel usage')}</SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <Button
          variant='outline'
          onClick={() => void stats.refetch()}
          disabled={stats.isFetching}
        >
          {t('Refresh')}
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <section className='flex min-w-0 flex-col gap-5'>
          <p className='text-muted-foreground max-w-prose text-sm'>
            {t('Consumption records in range')}
          </p>
          <div className='flex flex-wrap items-center gap-2'>
            {RANGES.map((item) => (
              <Button
                key={item.id}
                type='button'
                variant={item.id === rangeId ? 'default' : 'outline'}
                aria-pressed={item.id === rangeId}
                onClick={() => setRangeId(item.id)}
              >
                {t(item.label)}
              </Button>
            ))}
            {stats.isFetching && (
              <span className='text-muted-foreground text-xs'>
                {t('Refreshing...')}
              </span>
            )}
          </div>
          {stats.isError && (
            <p role='alert' className='text-destructive text-sm'>
              {t('Failed to load channel usage.')}
            </p>
          )}
          {total && (
            <div className='grid gap-3 sm:grid-cols-2 lg:grid-cols-4'>
              <SummaryCard
                label={t('Total consumption')}
                value={`¥${total.cost_cny}`}
              />
              <SummaryCard
                label={t('Calls')}
                value={formatInteger(total.calls)}
              />
              <SummaryCard
                label={t('Tokens')}
                value={formatInteger(total.total_tokens)}
              />
              <SummaryCard
                label={t('Channels')}
                value={formatInteger(
                  items.filter((item) => item.channel !== 'unattributed').length
                )}
              />
            </div>
          )}
          <div className='overflow-x-auto rounded-md border'>
            <table className='w-full text-sm'>
              <thead className='bg-muted/50 text-left'>
                <tr>
                  <th className='px-3 py-2 font-medium'>{t('Channel')}</th>
                  <th className='px-3 py-2 font-medium'>{t('Client')}</th>
                  <th className='px-3 py-2 text-right font-medium'>
                    {t('Consumption')}
                  </th>
                  <th className='px-3 py-2 text-right font-medium'>
                    {t('Calls')}
                  </th>
                  <th className='px-3 py-2 text-right font-medium'>
                    {t('Users')}
                  </th>
                  <th className='px-3 py-2 text-right font-medium'>
                    {t('Shops')}
                  </th>
                  <th className='px-3 py-2 text-right font-medium'>
                    {t('Tokens')}
                  </th>
                </tr>
              </thead>
              <tbody>
                {items.map((item) => (
                  <tr key={item.channel} className='border-t'>
                    <td className='px-3 py-2'>{channelName(item.channel)}</td>
                    <td className='text-muted-foreground px-3 py-2'>
                      {item.products.map(productName).join(' / ') ||
                        (item.channel === 'unattributed'
                          ? t('Unknown platform')
                          : '—')}
                    </td>
                    <td className='px-3 py-2 text-right tabular-nums'>
                      ¥{item.cost_cny}
                    </td>
                    <td className='px-3 py-2 text-right tabular-nums'>
                      {formatInteger(item.calls)}
                    </td>
                    <td className='px-3 py-2 text-right tabular-nums'>
                      {formatInteger(item.users)}
                    </td>
                    <td className='px-3 py-2 text-right tabular-nums'>
                      {item.channel === 'unattributed'
                        ? '—'
                        : formatInteger(item.shops)}
                    </td>
                    <td className='px-3 py-2 text-right tabular-nums'>
                      {formatInteger(item.total_tokens)}
                    </td>
                  </tr>
                ))}
                {!items.length && !stats.isLoading && (
                  <tr>
                    <td
                      colSpan={7}
                      className='text-muted-foreground px-3 py-8 text-center'
                    >
                      {t('No data available')}
                    </td>
                  </tr>
                )}
                {stats.isLoading && (
                  <tr>
                    <td
                      colSpan={7}
                      className='text-muted-foreground px-3 py-8 text-center'
                    >
                      {t('Loading...')}
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
          <p className='text-muted-foreground text-xs'>
            {t(
              'Cost uses the configured quota unit and USD exchange rate. Users and shops are deduplicated per channel over the selected range.'
            )}
          </p>
        </section>
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}

function SummaryCard(props: { label: string; value: string }) {
  return (
    <div
      role='group'
      aria-label={props.label}
      className='rounded-md border px-4 py-3'
    >
      <div className='text-muted-foreground text-xs'>{props.label}</div>
      <div className='mt-1 text-xl font-semibold tabular-nums'>
        {props.value}
      </div>
    </div>
  )
}
