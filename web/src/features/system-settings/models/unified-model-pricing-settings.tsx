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
import { Link } from '@tanstack/react-router'
import { memo, type ComponentProps } from 'react'
import { useTranslation } from 'react-i18next'

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button, buttonVariants } from '@/components/ui/button'
import {
  Form,
  FormControl,
  FormDescription,
  FormField,
  FormItem,
  FormLabel,
} from '@/components/ui/form'
import { Switch } from '@/components/ui/switch'

import type { ModelRatioForm } from './model-ratio-form'
import { PRICING_ISSUE_REASONS, type ModelPricingIssue } from './pricing-issues'

type UnifiedModelPricingSettingsProps = ComponentProps<
  typeof ModelRatioForm
> & {
  issues?: ModelPricingIssue[]
}

// Model tariffs have one editor. This legacy route retains only the independent
// public-ratio visibility setting and navigation to that editor.
export const UnifiedModelPricingSettings = memo(
  function UnifiedModelPricingSettings({
    issues = [],
    form,
    onSave,
    isSaving,
    variant = 'default',
  }: UnifiedModelPricingSettingsProps) {
    const { t } = useTranslation()
    return (
      <div className='flex min-w-0 flex-col items-start gap-6'>
        <Link
          className={buttonVariants({ variant: 'outline' })}
          to='/client-model-config'
          search={{ tab: 'unified' }}
        >
          {t('Open unified model configuration')}
        </Link>
        {issues.length > 0 && (
          <Alert
            role='status'
            aria-label={t('Price needs attention')}
            className='border-warning/40 bg-warning/5'
          >
            <AlertTitle>{t('Price needs attention')}</AlertTitle>
            <AlertDescription>
              <ul className='max-h-64 w-full space-y-2 overflow-y-auto'>
                {issues.map((issue) => (
                  <li
                    key={JSON.stringify([issue.model_name, issue.plugin_key])}
                  >
                    <Link
                      className='text-foreground wrap-anywhere underline underline-offset-4'
                      to='/client-model-config'
                      search={{ tab: 'unified', model: issue.model_name }}
                    >
                      {issue.model_name}
                    </Link>{' '}
                    {t('{{name}}: {{reason}}', {
                      name: issue.plugin_name || issue.plugin_key,
                      reason: t(PRICING_ISSUE_REASONS[issue.reason]),
                    })}
                  </li>
                ))}
              </ul>
            </AlertDescription>
          </Alert>
        )}
        {variant !== 'unset' && (
          <Form {...form}>
            <form
              className='flex w-full max-w-xl flex-col items-start gap-4'
              onSubmit={form.handleSubmit(onSave)}
            >
              <FormField
                control={form.control}
                name='ExposeRatioEnabled'
                render={({ field }) => (
                  <FormItem className='flex w-full items-center justify-between gap-4'>
                    <div className='space-y-1'>
                      <FormLabel>{t('Expose ratio API')}</FormLabel>
                      <FormDescription>
                        {t(
                          'Allow clients to query configured prices via `/api/ratio`.'
                        )}
                      </FormDescription>
                    </div>
                    <FormControl>
                      <Switch
                        checked={field.value}
                        onCheckedChange={field.onChange}
                      />
                    </FormControl>
                  </FormItem>
                )}
              />
              <Button
                type='submit'
                disabled={isSaving || !form.formState.isDirty}
              >
                {isSaving ? t('Saving...') : t('Save')}
              </Button>
            </form>
          </Form>
        )}
      </div>
    )
  }
)
