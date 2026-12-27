/**
 * On-chain USDT deposits (admin side): contract and scanner status,
 * deposits, forwarding to the cold wallet, issued addresses and settings.
 */

import { apiClient } from '../client'
import type { BasePaginationResponse } from '@/types'
import type { CryptoDeposit, CryptoLookupResult, CryptoTokenInfo } from '../cryptoDeposit'

/** Result of the periodic check of the deployed contract against the pinned values. */
export interface CryptoHubStatus {
  checked_at: string
  verified: boolean
  /** Machine codes such as "treasury_mismatch" or "token_not_allowed:USDT". */
  problems: string[] | null
  treasury?: string
  owner?: string
  paused: boolean
  operator_authorized: boolean
  /** The gas wallet may forward funds right now. */
  sweepable: boolean
}

export interface CryptoChainStatus {
  chain: string
  name: string
  standard: string
  native_symbol: string
  enabled: boolean
  head: number
  cursor: number
  lag: number
  scanned_at: string
  scan_stale: boolean
  /** Blocks of a requested rescan that are still to be read; 0 when none is running. */
  rescan_remaining: number
  hub: CryptoHubStatus
  operator_balance: string
  low_gas: boolean
  explorer_tx: string
  explorer_address: string
}

export interface CryptoDepositStats {
  address_count: number
  deposit_count: number
  total_amount: string
  total_credit: string
  today_amount: string
  today_count: number
  confirming_count: number
  unswept_amount: string
  swept_amount: string
  sweep_fees: string
}

export interface CryptoAdminStatus {
  /** The contract pins are set in the environment. */
  configured: boolean
  config_error?: string
  enabled: boolean
  hub: string
  treasury: string
  init_code_hash: string
  /** Address of the gas wallet, empty when no key is configured. */
  operator: string
  chains: CryptoChainStatus[] | null
  stats: CryptoDepositStats
  credit_rate: string
}

export interface CryptoChainConfig {
  enabled: boolean
  rpc: string[]
  confirmations: number
  tokens: string[]
}

export interface CryptoSweepConfig {
  auto: boolean
  min_amount: string
  max_fee_native: string
  daily_tx_limit: number
  low_gas_alert: string
}

export interface CryptoDepositConfig {
  enabled: boolean
  credit_rate: string
  min_deposit: string
  scan_interval_seconds: number
  /** How many new deposit addresses may be issued per rolling 24 hours. */
  address_daily_limit: number
  chains: Record<string, CryptoChainConfig>
  sweep: CryptoSweepConfig
}

export interface CryptoChainOption {
  chain: string
  name: string
  standard: string
  native_symbol: string
  tokens: CryptoTokenInfo[]
  default_rpc: string[]
  default_confirmations: number
}

export interface CryptoConfigView {
  config: CryptoDepositConfig
  options: CryptoChainOption[] | null
}

export interface CryptoAdminDeposit extends CryptoDeposit {
  user_id: number
  user_email?: string
  from?: string
  to?: string
  block?: number
  order_id?: number
  swept?: boolean
  note?: string
}

export type CryptoSweepStatus = 'sent' | 'confirmed' | 'failed'

export interface CryptoSweep {
  id: number
  chain: string
  network: string
  address: string
  index: number
  token: string
  amount: string
  status: CryptoSweepStatus
  fee?: string
  fee_symbol: string
  tx_hash?: string
  explorer_url?: string
  note?: string
  created_at: string
  confirmed_at?: string
}

export interface CryptoDepositAddress {
  id: number
  user_id: number
  user_email: string
  index: number
  address: string
  /** Derived from the contract in use now (false: issued under an earlier contract). */
  current: boolean
  deposit_count: number
  total_credited: string
  unswept: string
  created_at: string
}

export interface CryptoEndpointProbe {
  host: string
  operator: string
  ok: boolean
  head: number
  latency_ms: number
  error?: string
  /** 能回答扫描用的查询，可以用来发现充值；为 false 时只能用来核对别的节点发现的充值。 */
  can_scan: boolean
  scan_error?: string
}

export interface CryptoDepositQuery {
  page?: number
  page_size?: number
  status?: string
  chain?: string
  user_id?: number
  search?: string
}

export const adminCryptoDepositAPI = {
  getStatus() {
    return apiClient.get<CryptoAdminStatus>('/admin/crypto-deposit/status')
  },

  getConfig() {
    return apiClient.get<CryptoConfigView>('/admin/crypto-deposit/config')
  },

  /** Step-up protected: decides how much balance a deposit buys. */
  updateConfig(config: CryptoDepositConfig) {
    return apiClient.put<CryptoDepositConfig>('/admin/crypto-deposit/config', config)
  },

  getDeposits(params: CryptoDepositQuery) {
    return apiClient.get<BasePaginationResponse<CryptoAdminDeposit>>('/admin/crypto-deposit/deposits', { params })
  },

  getSweeps(params: { page?: number; page_size?: number }) {
    return apiClient.get<BasePaginationResponse<CryptoSweep>>('/admin/crypto-deposit/sweeps', { params })
  },

  getAddresses(params: { page?: number; page_size?: number; search?: string }) {
    return apiClient.get<BasePaginationResponse<CryptoDepositAddress>>('/admin/crypto-deposit/addresses', { params })
  },

  /** Forward eligible deposits on the worker's next pass, also with automatic forwarding off. */
  sweepNow() {
    return apiClient.post<{ requested: boolean }>('/admin/crypto-deposit/sweep-now')
  },

  /** Record the deposits of a transaction for whoever owns the receiving address. */
  lookup(txHash: string) {
    return apiClient.post<CryptoLookupResult & { deposits: CryptoAdminDeposit[] | null }>(
      '/admin/crypto-deposit/lookup',
      { tx_hash: txHash },
    )
  },

  rescan(chain: string, blocks: number) {
    return apiClient.post<{ from_block: number }>('/admin/crypto-deposit/rescan', { chain, blocks })
  },

  cancelRescan(chain: string) {
    return apiClient.delete<{ cancelled: boolean }>('/admin/crypto-deposit/rescan', { params: { chain } })
  },

  /** Test RPC endpoints; the configured ones when `rpc` is empty. */
  probeRPC(chain: string, rpc: string[]) {
    return apiClient.post<{ items: CryptoEndpointProbe[] | null }>('/admin/crypto-deposit/rpc-check', { chain, rpc })
  },
}

export default adminCryptoDepositAPI
