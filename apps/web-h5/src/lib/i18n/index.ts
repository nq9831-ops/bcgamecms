import i18next from 'i18next'
import ICU from 'i18next-icu'
import { enUS } from './locales/en-US'
import { zhCN } from './locales/zh-CN'

// 同步初始化（initImmediate: false），资源内联，避免首帧异步加载竞态。
// 资源按命名空间拆文件聚合（locales/<lng>/{common,lobby,...}.ts），key 扁平点分。
export const DEFAULT_LOCALE = 'zh-CN'
export const SUPPORTED_LOCALES = ['zh-CN', 'en-US'] as const
export type Locale = (typeof SUPPORTED_LOCALES)[number]

i18next.use(ICU).init({
  resources: {
    'zh-CN': { translation: zhCN },
    'en-US': { translation: enUS },
  },
  lng: DEFAULT_LOCALE,
  fallbackLng: DEFAULT_LOCALE,
  interpolation: { escapeValue: false },
})

export const t = i18next.t.bind(i18next)

export function changeLocale(lng: Locale): Promise<unknown> {
  return i18next.changeLanguage(lng)
}
