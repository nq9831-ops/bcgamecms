// 内存 mock 实现（测试/无网络本地环境的默认数据源），必须满足 ApiClient 契约。
import type { ApiClient } from '../contract'
import * as agentMock from './agent'
import * as authMock from './auth'
import * as gameMock from './game'
import * as lobbyMock from './lobby'
import * as profileMock from './profile'
import * as promoMock from './promo'
import * as recordsMock from './records'
import * as walletMock from './wallet'

export const mockApi: ApiClient = {
  auth: {
    login: authMock.login,
    register: authMock.register,
    verify2fa: authMock.verify2fa,
    logout: authMock.logout,
  },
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
