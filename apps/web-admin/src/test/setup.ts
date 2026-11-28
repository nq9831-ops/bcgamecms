import '@testing-library/jest-dom/vitest'
import { afterAll, afterEach, beforeAll } from 'vitest'
import { cleanup } from '@testing-library/react'
import { server } from '../mocks/server'
import { resetMockState } from '../mocks/handlers'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

beforeAll(() => server.listen())
afterEach(() => {
  cleanup()
  sessionStorage.clear()
  server.resetHandlers()
  resetMockState()
})
afterAll(() => server.close())
