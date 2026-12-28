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
import { createInstance } from 'i18next'
import { describe, expect, test } from 'vitest'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import vi from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'

const dictionaries = { en, zhCN: zh, zhTW, fr, ru, ja, vi }
const key = 'Credits returned to the original funding source'
const upstream = 'Upstream result remains unconfirmed'

describe('task financial status locale resources', () => {
  test('normal translation namespace resolves the Chinese refund label', async () => {
    const i18n = createInstance()
    await i18n.init({
      lng: 'zhCN',
      fallbackLng: 'en',
      resources: {
        zhCN: { translation: zh.translation },
        en: { translation: en.translation },
      },
    })
    expect(i18n.t(key)).toBe('额度已原路返还')
    expect(i18n.t(upstream)).toBe('上游结果仍待核实')
  })
  test.each(Object.entries(dictionaries))(
    '%s keeps both labels inside the normal namespace',
    (_language, dictionary) => {
      expect(dictionary.translation).toHaveProperty(key)
      expect(dictionary.translation).toHaveProperty(upstream)
    }
  )
})
