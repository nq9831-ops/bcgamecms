// 数据层入口：页面只依赖 api.*（03 §12.3）。当前为内存 mock（约 200ms 延迟），
// 第二波替换为 OpenAPI 生成客户端时保持函数签名不变。
import * as agentMock from './mock/agent'
import * as gameMock from './mock/game'
import * as lobbyMock from './mock/lobby'
import * as profileMock from './mock/profile'
import * as promoMock from './mock/promo'
import * as recordsMock from './mock/records'
import * as walletMock from './mock/wallet'

export type * from './types'

export const api = {
  lobby: {
    getBanners: lobbyMock.getBanners,
    listCategories: lobbyMock.listCategories,
    listGames: lobbyMock.listGames,
    listRecentGames: lobbyMock.listRecentGames,
    searchGames: lobbyMock.searchGames,
  },
  game: {
    getGame: gameMock.getGame,
    getTable: gameMock.getTable,
    placeBet: gameMock.placeBet,
  },
  wallet: {
    getSummary: walletMock.getSummary,
    listTransactions: walletMock.listTransactions,
    listDepositChannels: walletMock.listDepositChannels,
    createDepositOrder: walletMock.createDepositOrder,
    confirmDepositOrder: walletMock.confirmDepositOrder,
    listWithdrawMethods: walletMock.listWithdrawMethods,
    submitWithdraw: walletMock.submitWithdraw,
  },
  records: {
    listBets: recordsMock.listBets,
    getBet: recordsMock.getBet,
  },
  promo: {
    listPromos: promoMock.listPromos,
    claimPromo: promoMock.claimPromo,
  },
  profile: {
    getProfile: profileMock.getProfile,
  },
  agent: {
    getSummary: agentMock.getSummary,
    listDownlines: agentMock.listDownlines,
    listReport: agentMock.listReport,
  },
}
