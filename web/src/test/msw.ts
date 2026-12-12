import { setupServer } from 'msw/node'

// One shared server. The Vitest setup file starts it. A test adds its routes
// with server.use(...). A request with no route fails the test.
export const server = setupServer()
