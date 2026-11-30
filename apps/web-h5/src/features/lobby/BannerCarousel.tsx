import { useEffect, useState, useSyncExternalStore } from 'react'
import { Link } from 'react-router-dom'
import type { Banner } from '../../lib/api/types'
import { t } from '../../lib/i18n'

const AUTO_ADVANCE_MS = 5000

const REDUCED_MOTION_QUERY = '(prefers-reduced-motion: reduce)'

function subscribeReducedMotion(onChange: () => void): () => void {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return () => undefined
  }
  const query = window.matchMedia(REDUCED_MOTION_QUERY)
  query.addEventListener('change', onChange)
  return () => query.removeEventListener('change', onChange)
}

function getReducedMotionSnapshot(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia(REDUCED_MOTION_QUERY).matches
}

function useReducedMotion(): boolean {
  return useSyncExternalStore(subscribeReducedMotion, getReducedMotionSnapshot, () => false)
}

/**
 * Banner 轮播（03 §5.1）：3–5 张、5s 自动、圆点可手动切换、支持暂停/继续。
 * prefers-reduced-motion 时停止自动播放。封面为占位块，不加载外链图片。
 */
export function BannerCarousel({ banners }: { banners: Banner[] }) {
  const [index, setIndex] = useState(0)
  const [paused, setPaused] = useState(false)
  const reducedMotion = useReducedMotion()

  useEffect(() => {
    if (banners.length < 2 || paused || reducedMotion) return
    const timer = window.setInterval(() => {
      setIndex((current) => (current + 1) % banners.length)
    }, AUTO_ADVANCE_MS)
    return () => window.clearInterval(timer)
  }, [banners.length, paused, reducedMotion])

  const activeIndex = index < banners.length ? index : 0
  const active = banners[activeIndex]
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
        <span className="text-[13px] font-medium text-accent-text">{t('lobby.bannerCta')}</span>
      </Link>

      {banners.length > 1 ? (
        <>
          <button
            type="button"
            aria-label={paused ? t('lobby.bannerResume') : t('lobby.bannerPause')}
            aria-pressed={paused}
            onClick={() => setPaused((current) => !current)}
            className="absolute bottom-0 left-1 flex h-11 w-11 items-center justify-center rounded-pill bg-surface-2 text-ink focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
          >
            {paused ? (
              <svg aria-hidden="true" viewBox="0 0 24 24" className="h-4 w-4" fill="currentColor">
                <path d="M8 5v14l11-7z" />
              </svg>
            ) : (
              <svg aria-hidden="true" viewBox="0 0 24 24" className="h-4 w-4" fill="currentColor">
                <path d="M7 5h4v14H7zM14 5h4v14h-4z" />
              </svg>
            )}
          </button>
          <div className="absolute right-1 bottom-0 flex items-center">
            {banners.map((banner, dotIndex) => {
              const current = dotIndex === activeIndex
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
        </>
      ) : null}
    </section>
  )
}
