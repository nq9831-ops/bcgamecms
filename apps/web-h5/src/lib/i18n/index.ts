import i18next from 'i18next'
import ICU from 'i18next-icu'
import { enUS } from './locales/en-US'
import { zhCN } from './locales/zh-CN'

// 同步初始化（initImmediate: false），资源内联，避免首帧异步加载竞态。
i18next.use(ICU).init({
  resources: {
    'zh-CN': { translation: zhCN },
    'en-US': { translation: enUS },
  },
  lng: 'zh-CN',
  fallbackLng: 'zh-CN',
  interpolation: { escapeValue: false },
})

export const t = i18next.t.bind(i18next)

export function changeLocale(lng: string): Promise<unknown> {
  return i18next.changeLanguage(lng)
}
