import { z } from 'zod'

export const authCredentialsSchema = z.object({
  login: z
    .string()
    .trim()
    .min(3, 'auth.error.usernameLength')
    .max(32, 'auth.error.usernameLength'),
  password: z.string().min(8, 'auth.error.passwordLength'),
})

export const authOtpSchema = authCredentialsSchema.extend({
  otpCode: z.string().regex(/^\d{6}$/, 'auth.error.otpLength'),
})

export type AuthFormValues = z.infer<typeof authOtpSchema>

const fieldSchemas = {
  login: authCredentialsSchema.shape.login,
  password: authCredentialsSchema.shape.password,
  otpCode: authOtpSchema.shape.otpCode,
} as const

export function validateAuthField(field: keyof typeof fieldSchemas, value: string): true | string {
  const result = fieldSchemas[field].safeParse(value)
  return result.success || result.error.issues[0]?.message || true
}
