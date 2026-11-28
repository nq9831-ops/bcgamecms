// 全局语言状态（03 §12.1）。localStorage key: bc.locale。
// 变更时同步 <html lang> 并调用 lib/i18n 的 changeLocale。
import { create } from 'zustand'
import { persist } from 'zustand/middleware'
import { changeLocale, DEFAULT_LOCALE, type Locale } from '../../lib/i18n'

type LocaleState = {
  locale: Locale
  setLocale: (locale: Locale) => void
}

function applyLocale(locale: Locale): void {
  document.documentElement.lang = locale
  void changeLocale(locale)
}

export const useLocaleStore = create<LocaleState>()(
  persist(
    (set) => ({
      locale: DEFAULT_LOCALE,
      setLocale: (locale) => {
        applyLocale(locale)
        set({ locale })
      },
    }),
    {
      name: 'bc.locale',
      version: 1,
      partialize: (state) => ({ locale: state.locale }),
      onRehydrateStorage: () => (state) => {
        if (state) applyLocale(state.locale)
      },
    },
  ),
)

// 首帧前同步应用（persist 从 localStorage 同步 rehydrate 后）。
applyLocale(useLocaleStore.getState().locale)
