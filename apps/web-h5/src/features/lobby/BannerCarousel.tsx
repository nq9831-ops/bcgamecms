import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import type { Banner } from '../../lib/api/types'
import { t } from '../../lib/i18n'

const AUTO_ADVANCE_MS = 5000

function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState(false)

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const query = window.matchMedia('(prefers-reduced-motion: reduce)')
    setReduced(query.matches)
    const listener = (event: MediaQueryListEvent) => setReduced(event.matches)
    query.addEventListener('change', listener)
    return () => query.removeEventListener('change', listener)
  }, [])

  return reduced
}

/**
 * Banner 轮播（03 §5.1）：3–5 张、5s 自动、圆点可手动切换。
 * prefers-reduced-motion 时停止自动播放。封面为占位块，不加载外链图片。
 */
export function BannerCarousel({ banners }: { banners: Banner[] }) {
  const [index, setIndex] = useState(0)
  const reducedMotion = useReducedMotion()

  useEffect(() => {
    if (banners.length < 2 || reducedMotion) return
    const timer = window.setInterval(() => {
      setIndex((current) => (current + 1) % banners.length)
    }, AUTO_ADVANCE_MS)
    return () => window.clearInterval(timer)
  }, [banners.length, reducedMotion])

  useEffect(() => {
    if (index >= banners.length) setIndex(0)
  }, [banners.length, index])

  const active = banners[index]
  if (!active) return null

  return (
    <section
      aria-roledescription="carousel"
      aria-label={t('lobby.banner')}
      className="relative mt-4 overflow-hidden rounded-card bg-surface-2"
    >
      <Link
        to={active.link}
        aria-label={active.title}
        className="flex aspect-[16/7] flex-col justify-between p-4 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
      >
        <div className="min-w-0">
          <p className="text-[12px] tracking-wide text-ink-3 uppercase">
            {t('lobby.banner')}
          </p>
          <p className="mt-1 line-clamp-2 text-[20px] leading-[25px] font-semibold text-ink">
            {active.title}
          </p>
        </div>
        <span className="text-[13px] font-medium text-accent">{t('lobby.bannerCta')}</span>
      </Link>

      {banners.length > 1 ? (
        <div className="absolute right-1 bottom-0 flex items-center">
          {banners.map((banner, dotIndex) => {
            const current = dotIndex === index
            return (
              <button
                key={banner.id}
                type="button"
                aria-label={t('lobby.bannerSlide', { index: dotIndex + 1 })}
                aria-current={current ? 'true' : undefined}
                onClick={() => setIndex(dotIndex)}
                className="flex h-11 w-11 items-center justify-center focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
              >
                <span
                  aria-hidden="true"
                  className={`h-1.5 rounded-pill transition-all duration-200 motion-reduce:transition-none ${
                    current ? 'w-4 bg-accent' : 'w-1.5 bg-ink-3/50'
                  }`}
                />
              </button>
            )
          })}
        </div>
      ) : null}
    </section>
  )
}
