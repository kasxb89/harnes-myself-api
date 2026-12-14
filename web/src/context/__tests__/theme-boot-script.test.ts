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
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { cleanup, render } from '@testing-library/react'
import { createElement } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { THEME_STORAGE_KEYS } from '@/lib/theme-storage'

import { ThemeProvider } from '../theme-provider'

// The cloud shell must be dark before React mounts, without modifying the
// saved appearance preference or reading private session data.
const html = readFileSync(
  resolve(import.meta.dirname, '../../../index.html'),
  'utf8'
)

afterEach(() => {
  cleanup()
  document.documentElement.classList.remove('dark', 'light')
  delete document.documentElement.dataset.appTheme
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('cloud theme before React mounts', () => {
  it.each([
    ['dark', false],
    ['light', true],
    [null, true],
    ['sepia', false],
  ] as const)(
    'keeps Obsidian when saved mode is %s and system dark is %s',
    (saved, dark) => {
      if (saved) localStorage.setItem(THEME_STORAGE_KEYS.mode, saved)
      vi.spyOn(window, 'matchMedia').mockImplementation(
        (query) =>
          ({
            matches: dark && query === '(prefers-color-scheme: dark)',
            media: query,
          }) as MediaQueryList
      )
      const page = new DOMParser().parseFromString(html, 'text/html')
      const root = page.documentElement
      expect(root.classList.contains('dark')).toBe(true)
      expect(root.classList.contains('light')).toBe(false)
      expect(root.dataset.appTheme).toBe('obsidian')
      expect(
        page.querySelector('meta[name="theme-color"]')?.getAttribute('content')
      ).toBe('#000000')
      expect(page.querySelector('script:not([src])')).toBeNull()
      document.documentElement.classList.add('light')
      render(createElement('div'), { wrapper: ThemeProvider })
      expect(document.documentElement).toHaveClass('dark')
      expect(document.documentElement).not.toHaveClass('light')
      expect(document.documentElement.dataset.appTheme).toBe('obsidian')
      expect(localStorage.getItem(THEME_STORAGE_KEYS.mode)).toBe(saved)
    }
  )
})
