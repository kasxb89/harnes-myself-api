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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { invalidateModelPricing } from '@/features/model-pricing/api'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import {
  getModelParameterReview,
  publishUnifiedModels,
  saveModelParameterReviewDrafts,
} from '../unified-api'

export function ParameterSyncDialog(props: { disabled: boolean }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const cache = useQueryClient()
  const [open, setOpen] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [needsRead, setNeedsRead] = useState(false)
  const [saved, setSaved] = useState(0)
  const query = useQuery({
    queryKey: ['model-parameter-review'],
    queryFn: getModelParameterReview,
    enabled: false,
    retry: false,
    meta: { errorToast: false },
  })
  const plan = query.data
  const read = async () => {
    const result = await query.refetch()
    if (result.error) {
      setNeedsRead(true)
      throw result.error
    }
    setNeedsRead(false)
    setSaved(0)
  }
  const stopped = (error: unknown) => {
    setNeedsRead(true)
    setConfirm(false)
    handleServerError(error)
  }
  const save = useMutation({
    mutationFn: async () => {
      if (!plan) {
        throw new Error(t('Review the current model parameters before saving'))
      }
      await saveModelParameterReviewDrafts(plan, setSaved)
      await read()
    },
    retry: false,
    meta: { errorToast: false },
    onError: stopped,
  })
  const publish = useMutation({
    mutationFn: async () => {
      if (
        !plan?.ready ||
        !plan.entries.length ||
        plan.entries.some((entry) => entry.draft_state !== 'reusable')
      ) {
        throw new Error(
          t('Save all reviewed parameter drafts before publishing')
        )
      }
      await publishUnifiedModels(
        plan.revision,
        plan.entries.map((entry) => entry.model_name)
      )
      await read()
      await Promise.all([
        cache.invalidateQueries({ queryKey: ['unified-models'] }),
        cache.invalidateQueries({ queryKey: ['client-model-config'] }),
        cache.invalidateQueries({ queryKey: ['configured-model-pricebook'] }),
        invalidateModelPricing(cache),
      ])
    },
    retry: false,
    meta: { errorToast: false },
    onSuccess: () => {
      setConfirm(false)
      toast.success(t('Model parameters synchronized'))
    },
    onError: stopped,
  })
  const busy = query.isFetching || save.isPending || publish.isPending
  const ready =
    plan?.ready && !plan.blocked.length && plan.entries.length > 0 && !needsRead
  const allSaved = plan?.entries.every(
    (entry) => entry.draft_state === 'reusable'
  )
  const issueLabels: Record<string, string> = {
    existing_draft_conflict: t(
      'A different saved draft already exists. Review it before synchronization.'
    ),
    source_binding_unknown: t(
      'The stored contract does not match a known source.'
    ),
    source_identity_changed: t(
      'The source model identity changed. A separate review is required.'
    ),
  }
  return (
    <>
      <Button
        variant='outline'
        disabled={props.disabled || busy}
        onClick={() => {
          setOpen(true)
          void read().catch(handleServerError)
        }}
      >
        {t('Synchronize upstream parameters')}
      </Button>
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!busy) setOpen(next)
        }}
        title={t('Review upstream parameter updates')}
        description={t(
          'Keep selected specifications and reference assets. Updates apply to new requests; existing tasks and charges are not replayed.'
        )}
        showCloseButton={!busy}
        contentHeight='min(65vh, 36rem)'
        footerClassName='sm:flex-wrap'
        footer={
          <>
            <Button
              variant='outline'
              disabled={busy || !plan || needsRead || query.isError}
              onClick={() => {
                if (!plan) return
                const blob = new Blob([JSON.stringify(plan, null, 2)], {
                  type: 'application/json;charset=utf-8',
                })
                const url = URL.createObjectURL(blob)
                const link = document.createElement('a')
                link.href = url
                link.download = `model-parameter-review-${plan.checked_at}-${plan.review_sha256.slice(0, 16)}.json`
                link.click()
                URL.revokeObjectURL(url)
              }}
            >
              {t('Export parameter review')}
            </Button>
            <Button
              variant='outline'
              disabled={busy}
              onClick={() => void read().catch(handleServerError)}
            >
              {t('Read current drafts')}
            </Button>
            <Button
              disabled={busy || !ready || allSaved}
              onClick={() => save.mutate()}
            >
              {t('Save reviewed parameter drafts')}
            </Button>
            <Button
              disabled={busy || !ready || !allSaved}
              onClick={() => setConfirm(true)}
            >
              {t('Publish parameter updates')}
            </Button>
          </>
        }
      >
        {busy && <LoadingState />}
        {needsRead && (
          <p role='alert'>
            {t(
              'Changes stopped. Read current drafts before continuing; an unconfirmed write is not repeated.'
            )}
          </p>
        )}
        {query.isError && (
          <ErrorState
            title={t('Failed to review model parameter updates')}
            onRetry={() => void read().catch(handleServerError)}
          />
        )}
        {plan && (
          <div className='space-y-4 text-sm'>
            {plan.producer.current_sha256 !== plan.producer.required_sha256 && (
              <p role='alert'>
                {t(
                  'Activate the reviewed native producer before saving parameter updates.'
                )}
              </p>
            )}
            <p>
              {t('Review ID')}:{' '}
              <code className='break-all'>{plan.review_sha256}</code>
            </p>
            <p role='status'>
              {t('Parameter updates')}:{' '}
              {formatNumber(plan.entries.length, locale)} · {t('Saved drafts')}:{' '}
              {formatNumber(
                saved ||
                  plan.entries.filter(
                    (entry) => entry.draft_state === 'reusable'
                  ).length,
                locale
              )}
            </p>
            {!plan.entries.length && !plan.blocked.length && (
              <p>{t('No pending parameter updates')}</p>
            )}
            {plan.blocked.map((issue) => (
              <p key={`${issue.model_name}:${issue.code}`} role='alert'>
                <strong>{issue.model_name}</strong> ·{' '}
                {issueLabels[issue.code] ??
                  t('This model requires review before synchronization')}
                {issue.detail ? ` · ${t(issue.detail)}` : ''}
              </p>
            ))}
            <ul className='divide-y'>
              {plan.entries.map((entry) => (
                <li key={entry.model_name} className='space-y-1 py-2'>
                  <p className='font-medium break-all'>
                    {entry.definition.display_name} · {entry.model_name}
                  </p>
                  <p>
                    {entry.action === 'disable_unavailable'
                      ? t(
                          'Stop new requests because the upstream declaration is unavailable'
                        )
                      : t(
                          'Update parameter constraints without changing prices or routes'
                        )}
                  </p>
                  {!!entry.review.inapplicable_example_ids.length && (
                    <p className='text-muted-foreground'>
                      {t(
                        'Some historical price examples no longer apply. Use the real-time quote; original evidence remains in publication history.'
                      )}
                    </p>
                  )}
                  <p>
                    {entry.draft_state === 'reusable'
                      ? t('Matching saved draft will be reused')
                      : t('Draft not yet saved')}
                  </p>
                </li>
              ))}
            </ul>
          </div>
        )}
      </Dialog>
      <ConfirmDialog
        open={confirm}
        onOpenChange={(next) => {
          if (!publish.isPending) setConfirm(next)
        }}
        title={t('Publish parameter updates')}
        desc={t(
          'Publish the exact reviewed drafts together. Existing tasks and charges are not replayed.'
        )}
        confirmText={t('Publish parameter updates')}
        isLoading={publish.isPending}
        handleConfirm={() => publish.mutate()}
      />
    </>
  )
}
