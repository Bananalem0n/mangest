// The client the page's components use. The page runs over the browser's
// fetch; a test provides a client over a stubbed one.

import { createContext, useContext } from 'react'
import { api, type Client } from '../api/client.ts'

export const ClientContext = createContext<Client>(api)

export function useClient(): Client {
  return useContext(ClientContext)
}
