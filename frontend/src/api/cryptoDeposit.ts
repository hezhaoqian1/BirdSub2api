/**
 * On-chain USDT deposits (user side).
 *
 * Every user has one fixed deposit address. Whatever arrives there is credited
 * at the site's rate once the chain has confirmed it; there is no order to create.
 */

import { apiClient } from './client'

export interface CryptoTokenInfo {
  symbol: string
  contract: string
  decimals: number
}

export interface CryptoNetworkInfo {
  chain: string
  name: string
  standard: string
  native_symbol: string
  tokens: CryptoTokenInfo[]
  confirmations: number
  estimated_seconds: number
  explorer_tx: string
  explorer_address: string
}

/** Why deposits are not available: not set up, switched off, or contract check failing. */
export type CryptoDepositUnavailableReason = 'not_configured' | 'disabled' | 'unverified'

export interface CryptoDepositInfo {
  available: boolean
  reason?: CryptoDepositUnavailableReason
  /** Balance credited per 1 USDT, as a decimal string. */
  credit_rate: string
  /** Smallest deposit that is credited, as a decimal string. */
  min_deposit: string
  networks: CryptoNetworkInfo[] | null
  /** The caller's deposit address, empty until they ask for one. */
  address: string
}

export type CryptoDepositStatus = 'confirming' | 'credited' | 'below_min' | 'dropped'

export interface CryptoDeposit {
  id: number
  chain: string
  network: string
  token: string
  amount: string
  status: CryptoDepositStatus
  confirmations: number
  required_confirmations: number
  credit_amount?: string
  credit_rate?: string
  tx_hash: string
  explorer_url: string
  detected_at: string
  credited_at?: string
}

/** Outcome of looking a transaction up by its hash. */
export type CryptoLookupStatus = 'found' | 'not_found' | 'failed' | 'no_transfer'

export interface CryptoLookupResult {
  status: CryptoLookupStatus
  deposits: CryptoDeposit[] | null
}

export const cryptoDepositAPI = {
  getInfo() {
    return apiClient.get<CryptoDepositInfo>('/crypto-deposit/info')
  },

  /** Returns the caller's address, issuing it on first use. */
  ensureAddress() {
    return apiClient.post<{ address: string }>('/crypto-deposit/address')
  },

  getDeposits() {
    return apiClient.get<{ items: CryptoDeposit[] | null }>('/crypto-deposit/deposits')
  },

  lookup(txHash: string) {
    return apiClient.post<CryptoLookupResult>('/crypto-deposit/lookup', { tx_hash: txHash })
  },
}

export default cryptoDepositAPI
