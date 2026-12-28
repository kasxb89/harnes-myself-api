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
import { expect, it } from 'vitest'

import {
  CUSTOMER_SERVICE_HOME,
  customerServiceRedirect,
} from '../customer-service-console'

it('takes old activation and client-only module URLs to the customer service home', () => {
  for (const path of [
    '/',
    '/dashboard/overview',
    '/redemption-codes',
    '/customer-service/activation-codes',
    '/creation-content',
    '/user-surveys',
    '/image-management',
    '/video-management',
    '/system-settings/operations/desktop-update',
    '/pricing',
    '/rankings',
  ]) {
    expect(customerServiceRedirect(path)).toBe(CUSTOMER_SERVICE_HOME)
  }
  expect(customerServiceRedirect('/system-settings/auth/phone-whitelist')).toBe(
    '/customer-service/phone-whitelist'
  )
})

it('preserves authentication, account security and the customer service management destinations', () => {
  for (const path of [
    '/sign-in',
    '/forgot-password',
    '/reset-password',
    '/oauth/oidc/callback',
    '/setup',
    '/security',
    '/profile',
    '/users',
    '/channels',
    '/client-model-config',
    '/balance-ledger',
    '/usage-logs/common',
    '/system-settings/billing/payment',
    '/customer-service/scenes',
    '/customer-service/phone-whitelist',
  ]) {
    expect(customerServiceRedirect(path)).toBeNull()
  }
})
