// msw node server：测试用。组件测试若需真实请求，用 server.listen() 拦截 fetch。
import { setupServer } from 'msw/node'
import { handlers } from './handlers'

export const server = setupServer(...handlers)
