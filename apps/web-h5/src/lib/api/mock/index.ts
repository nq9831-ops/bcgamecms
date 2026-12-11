// 内存 mock 实现（测试/无网络本地环境的默认数据源），必须满足 ApiClient 契约。
import type { ApiClient } from '../contract'
import * as agentMock from './agent'
import * as authMock from './auth'
import * as gameMock from './game'
import * as kycMock from './kyc'
import * as lobbyMock from './lobby'
import * as profileMock from './profile'
import * as promoMock from './promo'
import * as recordsMock from './records'
import * as responsibleMock from './responsible'
import * as securityMock from './security'
import * as walletMock from './wallet'

export const mockApi: ApiClient = {
  auth: {
    login: authMock.login,
    register: authMock.register,
    verify2fa: authMock.verify2fa,
    logout: authMock.logout,
    enroll2fa: securityMock.enroll2fa,
    activate2fa: securityMock.activate2fa,
    disable2fa: securityMock.disable2fa,
    get2faStatus: securityMock.get2faStatus,
  },
  lobby: {
    getBanners: lobbyMock.getBanners,
    getCmsBanners: lobbyMock.getCmsBanners,
    listCategories: lobbyMock.listCategories,
    listGames: lobbyMock.listGames,
    listGamePage: lobbyMock.listGamePage,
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
    listDepositOrders: walletMock.listDepositOrders,
    listWithdrawalOrders: walletMock.listWithdrawalOrders,
    getDepositOrder: walletMock.getDepositOrder,
    listPayees: walletMock.listPayees,
    createPayee: walletMock.createPayee,
    deletePayee: walletMock.deletePayee,
    submitPayeeVerification: walletMock.submitPayeeVerification,
    getPayeeVerification: walletMock.getPayeeVerification,
  },
  kyc: {
    getStatus: kycMock.getStatus,
    submit: kycMock.submit,
    uploadDocument: (input) => kycMock.uploadDocument(input.kind),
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
  responsible: {
    getStatus: responsibleMock.getStatus,
    getStats: responsibleMock.getStats,
    setLimit: responsibleMock.setLimit,
    cancelLimitChange: responsibleMock.cancelLimitChange,
    startCoolingOff: async (duration) => {
      await responsibleMock.startCoolingOff(duration)
    },
    startSelfExclusion: async (duration) => {
      await responsibleMock.startSelfExclusion(duration)
    },
    activity: responsibleMock.activity,
    ackReminder: responsibleMock.ackReminder,
  },
}
