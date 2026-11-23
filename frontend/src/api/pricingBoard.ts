/**
 * 价格看板 API（公开端点，可匿名访问）。
 * 以分组为中心的价目：分组倍率 + 每个模型的官方标价与本站计费基准价。
 * 带 token 请求时后端会额外返回专属分组与用户专属倍率。
 * 开关与「模型广场」共用，未启用时后端返回 404。
 */

import { apiClient } from './client'
import type { PlazaTimePricing } from './modelPlaza'

/** 每百万 token 的单价；null = 该项无价。 */
export interface PricingBoardPrices {
  input: number | null
  output: number | null
  cache_read: number | null
  cache_write: number | null
}

/** 长上下文加价档：单次输入落入该档时的单价。 */
export interface PricingBoardTier extends PricingBoardPrices {
  label: string
}

export type PricingBoardCurrency = 'USD' | 'CNY'

export interface PricingBoardModel {
  name: string
  /** 并入本条目的其它名字（别名、同价的日期/档位变体）。 */
  aliases?: string[]
  /** 官方标价的币种：国产模型为 CNY，其余 USD。 */
  currency: PricingBoardCurrency
  /** 官方标价（按 currency 计）；目录未覆盖为 null。 */
  official: PricingBoardPrices | null
  /** 本站计费基准价（额度，未乘分组倍率）；通常等于官方价。 */
  price: PricingBoardPrices
  long_context?: PricingBoardTier[]
  /** 分时倍率（如 DeepSeek 高峰时段）。 */
  peak?: PlazaTimePricing
}

export interface PricingBoardImagePrices {
  '1k': number | null
  '2k': number | null
  '4k': number | null
}

export interface PricingBoardGroup {
  id: number
  name: string
  description: string
  platform: string
  /** 'standard' | 'subscription' */
  subscription_type: string
  rate_multiplier: number
  /** 登录且管理员为该用户配了专属倍率时返回；生效倍率 = user_rate ?? rate_multiplier。 */
  user_rate_multiplier?: number
  is_exclusive: boolean
  peak_rate_enabled: boolean
  peak_start: string
  peak_end: string
  peak_rate_multiplier: number
  /** 生图按张价（额度/张，未乘倍率）。 */
  image_prices?: PricingBoardImagePrices
  /** 生图独立倍率：给出时生图按它计价，不乘分组/专属倍率。 */
  image_rate_multiplier?: number
  models: PricingBoardModel[]
  /** 生图/视频模型：不按 token 表计价，只列名字。 */
  media_models?: string[]
}

export interface PricingBoardResponse {
  /** 管理员配置的全局价格说明（Markdown）。 */
  description: string
  /** 把美元官方价折成人民币做对比时使用的参考汇率。 */
  usd_cny_rate: number
  /** 充值 ¥1 到账的额度。 */
  credit_per_cny: number
  /** 充值手续费百分比（0 = 无）；折扣不含手续费。 */
  recharge_fee_rate: number
  /** 顶部折扣演示区指定展示的分组（按顺序）；未配置时缺省，页面自行挑选。 */
  example_group_ids?: number[]
  groups: PricingBoardGroup[]
}

/** 获取价格看板数据。开关未启用时后端返回 404。 */
export async function getPricingBoard(options?: { signal?: AbortSignal }): Promise<PricingBoardResponse> {
  const { data } = await apiClient.get<PricingBoardResponse>('/pricing-board', {
    signal: options?.signal
  })
  return data
}

export const pricingBoardAPI = { getPricingBoard }

export default pricingBoardAPI
