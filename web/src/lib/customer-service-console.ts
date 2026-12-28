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
export const CUSTOMER_SERVICE_HOME = '/users'
export const CUSTOMER_SERVICE_NAME = '客服-api'

const removedModules = [
  '/dashboard',
  '/customer-service/activation-codes',
  '/redemption-codes',
  '/operations-screen',
  '/keys',
  '/chat',
  '/playground',
  '/pricing',
  '/rankings',
  '/user-activity',
  '/user-surveys',
  '/creation-content',
  '/image-management',
  '/video-management',
  '/media-management',
  '/media-operations',
  '/video-usage',
  '/model-profits',
  '/upstream-topups',
  '/subscriptions',
  '/task-plugins',
  '/server-load',
  '/system-info',
]
const settingsPages = new Set([
  '/system-settings/site/system-info',
  '/system-settings/auth/basic-auth',
  '/system-settings/billing/payment',
  '/system-settings/billing/currency',
])

// Product navigation policy only; API authorization remains server-owned.
export function customerServiceRedirect(pathname: string): string | null {
  const path = pathname.replace(/\/+$/, '') || '/'
  if (path === '/system-settings/auth/phone-whitelist') {
    return '/customer-service/phone-whitelist'
  }
  if (path === '/system-settings' || path === '/system-settings/site') {
    return '/system-settings/site/system-info'
  }
  if (path === '/system-settings/auth') {
    return '/system-settings/auth/basic-auth'
  }
  if (path === '/system-settings/billing') {
    return '/system-settings/billing/payment'
  }
  if (path.startsWith('/system-settings/') && !settingsPages.has(path)) {
    return CUSTOMER_SERVICE_HOME
  }
  if (
    path.startsWith('/usage-logs/') &&
    !['/usage-logs/common', '/usage-logs/errors', '/usage-logs/audit'].includes(
      path
    )
  ) {
    return CUSTOMER_SERVICE_HOME
  }
  if (
    path === '/' ||
    removedModules.some(
      (prefix) => path === prefix || path.startsWith(`${prefix}/`)
    )
  ) {
    return CUSTOMER_SERVICE_HOME
  }
  return null
}
