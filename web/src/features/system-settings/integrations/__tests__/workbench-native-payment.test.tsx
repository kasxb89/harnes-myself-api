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
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, test, vi } from 'vitest'

import { PaymentSettingsSection } from '../payment-settings-section'

const status = vi.hoisted(() => ({
  workbench_product_only: true,
  wechat_pay_ready: true,
}))
vi.mock('@/hooks/use-status', () => ({
  useStatus: () => ({ status, loading: false, error: null }),
}))
vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}))

test('standalone customer service payment shows readiness and yuan without confirmation', () => {
  const props = {} as React.ComponentProps<typeof PaymentSettingsSection>
  const html = renderToStaticMarkup(<PaymentSettingsSection {...props} />)
  expect(html).toContain('WeChat Pay')
  expect(html).toContain('Chinese yuan (CNY)')
  expect(html).toContain('Ready')
  expect(html).not.toContain('Confirm compliance')
})
