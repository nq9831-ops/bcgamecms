// English (fallback locale) aggregation entry: split by namespace, flat keys.
// Keep key sets strictly identical to zh-CN (covered by index.test.ts).
import { agent } from './agent'
import { auth } from './auth'
import { common } from './common'
import { game } from './game'
import { lobby } from './lobby'
import { payees } from './payees'
import { profile } from './profile'
import { promo } from './promo'
import { records } from './records'
import { wallet } from './wallet'

export const enUS = {
  ...common,
  ...lobby,
  ...game,
  ...wallet,
  ...records,
  ...promo,
  ...profile,
  ...agent,
  ...auth,
  ...payees,
}
