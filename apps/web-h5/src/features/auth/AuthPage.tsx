import { useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { Link, useLocation, useNavigate } from 'react-router-dom'
import { Button } from '../../components/Button'
import { api } from '../../lib/api'
import { setAccessToken } from '../../lib/api/http/token'
import { t } from '../../lib/i18n'
import { validateAuthField, type AuthFormValues } from './validation'

type AuthPageProps = { mode: 'login' | 'register' }

type AuthLocationState = {
  from?: {
    pathname?: string
    search?: string
    hash?: string
  }
}

const inputClass =
  'mt-1.5 h-11 w-full rounded-control border bg-surface px-3 text-[17px] text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent'

export function AuthPage({ mode }: AuthPageProps) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const from = (location.state as AuthLocationState | null)?.from
  const returnTo =
    from?.pathname && from.pathname !== '/login' && from.pathname !== '/register'
      ? `${from.pathname}${from.search ?? ''}${from.hash ?? ''}`
      : '/wallet'
  const {
    register,
    handleSubmit,
    setValue,
    formState: { errors, isSubmitting },
  } = useForm<AuthFormValues>({
    defaultValues: { login: '', password: '', otpCode: '' },
    mode: 'onTouched',
  })
  const [requires2fa, setRequires2fa] = useFormChallenge()
  const [error, setError] = useFormServerError()

  const finish = (accessToken: string) => {
    setAccessToken(accessToken)
    queryClient.clear()
    navigate(returnTo, { replace: true })
  }

  const onSubmit = handleSubmit(async (values) => {
    const username = values.login.trim()
    setError(null)
    try {
      const result = requires2fa
        ? await api.auth.login({ login: username, password: values.password, otpCode: values.otpCode })
        : mode === 'login'
          ? await api.auth.login({ login: username, password: values.password })
          : await api.auth.register({ login: username, password: values.password })
      if (result.requires2fa) {
        setRequires2fa(true)
        setValue('otpCode', '')
        return
      }
      if (result.ok && result.session) {
        finish(result.session.accessToken)
        return
      }
      setError(t(result.message ?? 'auth.error.unavailable'))
    } catch {
      setError(t('auth.error.unavailable'))
    }
  })

  const isLogin = mode === 'login'
  const title = t(isLogin ? 'page.login' : 'page.register')
  const alternate = isLogin ? '/register' : '/login'
  const otpField = register('otpCode', {
    validate: requires2fa ? (value) => validateAuthField('otpCode', value) : undefined,
  })

  return (
    <main className="mx-auto min-h-dvh max-w-md px-4 py-10">
      <h1 className="text-[30px] font-bold leading-9 text-ink">{title}</h1>
      <p className="mt-2 text-[15px] leading-[21px] text-ink-2">
        {t(isLogin ? 'auth.loginHint' : 'auth.registerHint')}
      </p>

      <form noValidate onSubmit={onSubmit} className="mt-6 space-y-4">
        <div>
          <label htmlFor="auth-login" className="text-[15px] font-medium text-ink">
            {t('auth.login')}
          </label>
          <input
            id="auth-login"
            autoComplete="username"
            aria-invalid={Boolean(errors.login)}
            aria-describedby={errors.login ? 'auth-login-error' : undefined}
            className={`${inputClass} ${errors.login ? 'border-danger' : 'border-separator'}`}
            {...register('login', { validate: (value) => validateAuthField('login', value) })}
          />
          {errors.login ? (
            <p id="auth-login-error" role="alert" className="mt-1.5 text-[13px] text-danger">
              {t(errors.login.message ?? 'auth.error.usernameLength')}
            </p>
          ) : null}
        </div>

        <div>
          <label htmlFor="auth-password" className="text-[15px] font-medium text-ink">
            {t('auth.password')}
          </label>
          <input
            id="auth-password"
            type="password"
            autoComplete={isLogin ? 'current-password' : 'new-password'}
            aria-invalid={Boolean(errors.password)}
            aria-describedby={errors.password ? 'auth-password-error' : undefined}
            className={`${inputClass} ${errors.password ? 'border-danger' : 'border-separator'}`}
            {...register('password', { validate: (value) => validateAuthField('password', value) })}
          />
          {errors.password ? (
            <p id="auth-password-error" role="alert" className="mt-1.5 text-[13px] text-danger">
              {t(errors.password.message ?? 'auth.error.passwordLength')}
            </p>
          ) : null}
        </div>

        {requires2fa ? (
          <div>
            <label htmlFor="auth-otp" className="text-[15px] font-medium text-ink">
              {t('auth.otp')}
            </label>
            <p className="mt-1 text-[13px] text-ink-2">{t('auth.requires2fa')}</p>
            <input
              id="auth-otp"
              inputMode="numeric"
              autoComplete="one-time-code"
              maxLength={6}
              aria-invalid={Boolean(errors.otpCode)}
              aria-describedby={errors.otpCode ? 'auth-otp-error' : undefined}
              className={`${inputClass} font-num tracking-[0.3em] ${
                errors.otpCode ? 'border-danger' : 'border-separator'
              }`}
              {...otpField}
              onChange={(event) => {
                event.target.value = event.target.value.replace(/\D/g, '').slice(0, 6)
                otpField.onChange(event)
              }}
            />
            {errors.otpCode ? (
              <p id="auth-otp-error" role="alert" className="mt-1.5 text-[13px] text-danger">
                {t(errors.otpCode.message ?? 'auth.error.otpLength')}
              </p>
            ) : null}
          </div>
        ) : null}

        {error ? <p role="alert" className="text-[14px] text-danger">{error}</p> : null}

        <Button type="submit" className="w-full" disabled={isSubmitting}>
          {t(isSubmitting ? 'auth.submitting' : isLogin ? 'auth.login.submit' : 'auth.register.submit')}
        </Button>
      </form>

      <p className="mt-5 text-center text-[15px] text-ink-2">
        {t(isLogin ? 'auth.noAccount' : 'auth.hasAccount')}{' '}
        <Link to={alternate} state={location.state} className="font-medium text-accent">
          {t(isLogin ? 'auth.register' : 'auth.login')}
        </Link>
      </p>
    </main>
  )
}

// Small local hooks keep challenge/server state independent from RHF field state.
function useFormChallenge() {
  const [value, setValue] = useReactState(false)
  return [value, setValue] as const
}

function useFormServerError() {
  const [value, setValue] = useReactState<string | null>(null)
  return [value, setValue] as const
}

export function LoginPage() {
  return <AuthPage mode="login" />
}

export function RegisterPage() {
  return <AuthPage mode="register" />
}
