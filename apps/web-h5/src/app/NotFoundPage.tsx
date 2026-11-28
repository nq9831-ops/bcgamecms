import { Link } from 'react-router-dom'
import { t } from '../lib/i18n'

export default function NotFoundPage() {
  return (
    <section className="flex flex-col items-center gap-3 pt-16 text-center">
      <p className="font-num text-[34px] font-bold leading-[41px] text-ink">404</p>
      <h1 className="text-[17px] font-semibold leading-[22px] text-ink">{t('common.notFound')}</h1>
      <Link
        to="/"
        className="mt-2 inline-flex h-11 items-center rounded-control bg-accent px-4 text-[17px] font-medium text-white"
      >
        {t('nav.lobby')}
      </Link>
    </section>
  )
}
