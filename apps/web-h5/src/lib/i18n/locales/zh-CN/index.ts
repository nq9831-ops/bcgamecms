// 中文（基准语言）聚合入口：按命名空间拆分文件，key 保持扁平。
// 新增命名空间时在此处 spread，并同步 en-US。
import { agent } from './agent'
import { auth } from './auth'
import { common } from './common'
import { game } from './game'
import { kyc } from './kyc'
import { lobby } from './lobby'
import { payees } from './payees'
import { profile } from './profile'
import { promo } from './promo'
import { records } from './records'
import { responsible } from './responsible'
import { security } from './security'
import { wallet } from './wallet'

export const zhCN = {
  ...common,
  ...lobby,
  ...game,
  ...wallet,
  ...records,
  ...promo,
  ...profile,
  ...agent,
  ...auth,
  ...kyc,
  ...security,
  ...payees,
  ...responsible,
}
