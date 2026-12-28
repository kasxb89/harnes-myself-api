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
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { SectionPageLayout } from '@/components/layout'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { WorkbenchLicenses } from '@/features/workbench-licenses'
import { WorkbenchPackages } from '@/features/workbench-packages'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { RedemptionsDialogs } from './components/redemptions-dialogs'
import { RedemptionsPrimaryButtons } from './components/redemptions-primary-buttons'
import { RedemptionsProvider } from './components/redemptions-provider'
import { RedemptionsTable } from './components/redemptions-table'

export function Redemptions() {
  const { t } = useTranslation()
  const root = useAuthStore(
    (state) => state.auth.user?.role === ROLE.SUPER_ADMIN
  )
  const [tab, setTab] = useState('credits')
  return (
    <RedemptionsProvider>
      <SectionPageLayout fixedContent>
        <SectionPageLayout.Title>
          {t('Redemption Codes')}
        </SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          {tab === 'credits' && <RedemptionsPrimaryButtons />}
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          {root ? (
            <Tabs
              value={tab}
              onValueChange={(value) => setTab(String(value))}
              className='min-h-0 flex-1'
            >
              <TabsList>
                <TabsTrigger value='credits'>
                  {t('Redemption Codes')}
                </TabsTrigger>
                <TabsTrigger value='licenses'>
                  {t('Customer service activation codes')}
                </TabsTrigger>
                <TabsTrigger value='packages'>
                  {t('Enterprise scenes and materials')}
                </TabsTrigger>
              </TabsList>
              <TabsContent value='credits' className='min-h-0'>
                <RedemptionsTable />
              </TabsContent>
              <TabsContent value='licenses' className='min-h-0 overflow-y-auto'>
                <WorkbenchLicenses />
              </TabsContent>
              <TabsContent value='packages' className='min-h-0 overflow-y-auto'>
                <WorkbenchPackages />
              </TabsContent>
            </Tabs>
          ) : (
            <RedemptionsTable />
          )}
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <RedemptionsDialogs />
    </RedemptionsProvider>
  )
}
