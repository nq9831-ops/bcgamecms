// 大厅 Banner 数据源灰度：仅显式 'cms' 切换，默认保持 legacy /banners。
export function shouldUseCmsBanners(): boolean {
  const envSource = import.meta.env.VITE_LOBBY_BANNER_SOURCE
  if (typeof envSource === 'string' && envSource.trim().toLowerCase() === 'cms') return true
  if (typeof window === 'undefined') return false
  const query = new URLSearchParams(window.location.search)
  return (
    query.get('bannerSource')?.toLowerCase() === 'cms'
    || query.get('banner_source')?.toLowerCase() === 'cms'
  )
}
