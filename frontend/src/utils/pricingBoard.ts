/**
 * 价格看板的展示计算：把接口返回的「官方标价 + 计费基准价 + 分组倍率」换算成
 * 本站价（扣除的额度）与相对官方的折扣。纯函数，无副作用。
 *
 * 口径：
 *   本站价（$ 额度/百万 token）= 基准价 × 生效倍率，即用量明细里实际扣掉的金额
 *   折合实付（¥）              = 本站价 ÷ 每 ¥1 到账额度
 *   官方价折人民币             = 官方价 × 汇率（美元计价）或 官方价（人民币计价）
 *   折扣比                     = 折合实付 ÷ 官方价折人民币
 */

import type {
  PricingBoardCurrency,
  PricingBoardGroup,
  PricingBoardModel,
  PricingBoardPrices,
  PricingBoardResponse,
  PricingBoardTier
} from '@/api/pricingBoard'
import type { PlazaTimePricing } from '@/api/modelPlaza'

export type BoardVendorId =
  | 'claude'
  | 'gpt'
  | 'gemini'
  | 'grok'
  | 'deepseek'
  | 'kimi'
  | 'glm'
  | 'qwen'
  | 'other'

export interface BoardVendor {
  id: BoardVendorId
  name: string
  match: RegExp
}

/** 按模型名归属的模型家族，顺序即页面分区顺序；other 兜底。 */
export const BOARD_VENDORS: BoardVendor[] = [
  { id: 'claude', name: 'Claude', match: /^claude/ },
  { id: 'gpt', name: 'GPT', match: /^(gpt|codex|chatgpt|chat-|o\d)/ },
  { id: 'gemini', name: 'Gemini', match: /^gemini/ },
  { id: 'grok', name: 'Grok', match: /^grok/ },
  { id: 'deepseek', name: 'DeepSeek', match: /^deepseek/ },
  { id: 'kimi', name: 'Kimi', match: /^(kimi|moonshot)/ },
  { id: 'glm', name: 'GLM', match: /^glm/ },
  { id: 'qwen', name: 'Qwen', match: /^(qwen|qwq)/ },
  { id: 'other', name: 'Other', match: /^$/ }
]

const PLATFORM_VENDOR: Record<string, BoardVendorId> = {
  anthropic: 'claude',
  openai: 'gpt',
  gemini: 'gemini',
  antigravity: 'gemini',
  grok: 'grok',
  deepseek: 'deepseek',
  kimi: 'kimi',
  zhipu: 'glm'
}

export function vendorOfModel(name: string): BoardVendorId | null {
  const lower = name.toLowerCase()
  const hit = BOARD_VENDORS.find((v) => v.id !== 'other' && v.match.test(lower))
  return hit ? hit.id : null
}

export function vendorName(id: BoardVendorId): string {
  return BOARD_VENDORS.find((v) => v.id === id)?.name ?? id
}

/**
 * 价格的展示单位：credit = 本站额度（$，与余额、用量明细同口径，默认）；
 * cny = 折合人民币实付（¥）。
 */
export type BoardUnit = 'credit' | 'cny'

/** 单个计价项（输入/输出/缓存命中）的本站价与官方对比。 */
export interface BoardMetric {
  /** 本站价：每百万 token 扣除的额度（$）。 */
  credit: number
  /** 折合实付（¥）= 额度 ÷ 每 ¥1 到账额度。 */
  paid: number
  /** 官方标价（原币种）；未知为 null。 */
  official: number | null
  /** 官方标价折人民币；未知为 null。 */
  officialCny: number | null
  /** 折合实付 ÷ 官方价折人民币；未知为 null。 */
  ratio: number | null
}

/** 长上下文档位的本站价（$ 额度）。 */
export interface BoardTierView {
  label: string
  input: number | null
  output: number | null
}

export interface BoardModelView {
  name: string
  aliases: string[]
  currency: PricingBoardCurrency
  vendor: BoardVendorId | null
  input: BoardMetric | null
  output: BoardMetric | null
  cacheRead: BoardMetric | null
  /** 该模型自身的折扣比（取输出价，缺失时取输入价）；无官方价为 null。 */
  ratio: number | null
  longContext: BoardTierView[]
  peak: PlazaTimePricing | null
}

/** 生图按张价格（$ 额度）。 */
export interface BoardImagePrices {
  '1k': number | null
  '2k': number | null
  '4k': number | null
  /** 生图实际使用的倍率。 */
  rate: number
}

export interface BoardGroupView {
  id: number
  name: string
  description: string
  vendor: BoardVendorId
  currency: PricingBoardCurrency
  /** 生效倍率（专属倍率优先）。 */
  rate: number
  /** 分组默认倍率；与 rate 不同说明有专属倍率。 */
  baseRate: number
  hasUserRate: boolean
  isExclusive: boolean
  isSubscription: boolean
  /** 分组整体折扣比 = 生效倍率 ÷ 每 ¥1 额度 ÷ 汇率；没有 token 计价模型时为 null。 */
  ratio: number | null
  /** 分组级高峰倍率（与模型级分时倍率不同）。 */
  peak: { start: string; end: string; multiplier: number } | null
  models: BoardModelView[]
  mediaModels: string[]
  image: BoardImagePrices | null
}

export interface BoardView {
  fx: number
  creditPerCny: number
  feeRate: number
  groups: BoardGroupView[]
  /** 有分组的家族，按 BOARD_VENDORS 顺序。 */
  vendors: BoardVendorId[]
  modelCount: number
  /** 全站最低折扣比；没有可比价的分组时为 null。 */
  bestRatio: number | null
  /** 管理员指定的折扣演示分组（按顺序）；空数组表示未指定。 */
  exampleGroupIds: number[]
}

function positive(value: number | null | undefined, fallback: number): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : fallback
}

function metric(
  price: number | null,
  official: number | null | undefined,
  rate: number,
  creditPerCny: number,
  fx: number
): BoardMetric | null {
  if (price == null) return null
  const credit = price * rate
  const paid = credit / creditPerCny
  if (official == null || official <= 0) return { credit, paid, official: null, officialCny: null, ratio: null }
  const officialCny = official * fx
  return { credit, paid, official, officialCny, ratio: paid / officialCny }
}

function modelView(m: PricingBoardModel, rate: number, creditPerCny: number, usdCny: number): BoardModelView {
  const fx = m.currency === 'USD' ? usdCny : 1
  const official: Partial<PricingBoardPrices> = m.official ?? {}
  const input = metric(m.price.input, official.input, rate, creditPerCny, fx)
  const output = metric(m.price.output, official.output, rate, creditPerCny, fx)
  const cacheRead = metric(m.price.cache_read, official.cache_read, rate, creditPerCny, fx)
  const tier = (t: PricingBoardTier): BoardTierView => ({
    label: t.label,
    input: t.input == null ? null : t.input * rate,
    output: t.output == null ? null : t.output * rate
  })
  return {
    name: m.name,
    aliases: m.aliases ?? [],
    currency: m.currency,
    vendor: vendorOfModel(m.name),
    input,
    output,
    cacheRead,
    ratio: output?.ratio ?? input?.ratio ?? null,
    longContext: (m.long_context ?? []).map(tier),
    peak: m.peak && m.peak.periods.length > 0 ? m.peak : null
  }
}

function majority<T extends string>(values: T[]): T | null {
  const tally = new Map<T, number>()
  let best: T | null = null
  for (const v of values) {
    const n = (tally.get(v) ?? 0) + 1
    tally.set(v, n)
    if (best === null || n > (tally.get(best) ?? 0)) best = v
  }
  return best
}

function groupView(g: PricingBoardGroup, creditPerCny: number, usdCny: number): BoardGroupView {
  const rate = g.user_rate_multiplier ?? g.rate_multiplier
  const models = g.models.map((m) => modelView(m, rate, creditPerCny, usdCny))
  const mediaModels = g.media_models ?? []
  const vendorVotes = [...models.map((m) => m.vendor), ...mediaModels.map(vendorOfModel)].filter(
    (v): v is BoardVendorId => v !== null
  )
  const vendor = majority(vendorVotes) ?? PLATFORM_VENDOR[g.platform] ?? 'other'
  const currency = majority(models.map((m) => m.currency)) ?? 'USD'
  const imageRate = g.image_rate_multiplier ?? rate
  const scale = (v: number | null | undefined) => (v == null ? null : v * imageRate)
  const image = g.image_prices
    ? {
        '1k': scale(g.image_prices['1k']),
        '2k': scale(g.image_prices['2k']),
        '4k': scale(g.image_prices['4k']),
        rate: imageRate
      }
    : null
  return {
    id: g.id,
    name: g.name,
    description: g.description,
    vendor,
    currency,
    rate,
    baseRate: g.rate_multiplier,
    hasUserRate: g.user_rate_multiplier != null && g.user_rate_multiplier !== g.rate_multiplier,
    isExclusive: g.is_exclusive,
    isSubscription: g.subscription_type === 'subscription',
    ratio: models.length > 0 ? rate / creditPerCny / (currency === 'USD' ? usdCny : 1) : null,
    peak:
      g.peak_rate_enabled && g.peak_rate_multiplier !== 1 && g.peak_start && g.peak_end
        ? { start: g.peak_start, end: g.peak_end, multiplier: g.peak_rate_multiplier }
        : null,
    models,
    mediaModels,
    image
  }
}

/** 把接口响应换算成页面视图；分组按生效倍率升序（专属倍率会改变顺序）。 */
export function buildBoard(resp: PricingBoardResponse | null | undefined): BoardView {
  const fx = positive(resp?.usd_cny_rate, 6.7)
  const creditPerCny = positive(resp?.credit_per_cny, 1)
  const groups = (resp?.groups ?? [])
    .map((g) => groupView(g, creditPerCny, fx))
    .filter((g) => g.models.length > 0 || g.mediaModels.length > 0)
    .sort((a, b) => a.rate - b.rate || a.name.localeCompare(b.name))
  const names = new Set<string>()
  for (const g of groups) {
    for (const m of g.models) names.add(m.name.toLowerCase())
    for (const m of g.mediaModels) names.add(m.toLowerCase())
  }
  const ratios = groups.map((g) => g.ratio).filter((r): r is number => r !== null)
  return {
    fx,
    creditPerCny,
    feeRate: resp?.recharge_fee_rate && resp.recharge_fee_rate > 0 ? resp.recharge_fee_rate : 0,
    groups,
    vendors: BOARD_VENDORS.map((v) => v.id).filter((id) => groups.some((g) => g.vendor === id)),
    modelCount: names.size,
    bestRatio: ratios.length > 0 ? Math.min(...ratios) : null,
    exampleGroupIds: (resp?.example_group_ids ?? []).filter((id) => Number.isInteger(id))
  }
}

/** 同一模型在各分组的报价，用于「按模型比价」视图；按输出价升序。 */
export interface BoardModelOffers {
  name: string
  vendor: BoardVendorId
  currency: PricingBoardCurrency
  offers: { group: BoardGroupView; model: BoardModelView }[]
}

export function buildModelIndex(groups: BoardGroupView[]): BoardModelOffers[] {
  const byName = new Map<string, BoardModelOffers>()
  for (const group of groups) {
    for (const model of group.models) {
      const key = model.name.toLowerCase()
      let entry = byName.get(key)
      if (!entry) {
        entry = { name: model.name, vendor: model.vendor ?? group.vendor, currency: model.currency, offers: [] }
        byName.set(key, entry)
      }
      entry.offers.push({ group, model })
    }
  }
  const cost = (m: BoardModelView) => m.output?.credit ?? m.input?.credit ?? Number.POSITIVE_INFINITY
  const list = [...byName.values()]
  for (const entry of list) entry.offers.sort((a, b) => cost(a.model) - cost(b.model))
  return list
}

/** 金额格式：≥0.095 两位小数，更小的值保留 3–4 位小数，千位以上取整。 */
export function formatMoney(value: number | null | undefined): string {
  if (value == null || !Number.isFinite(value)) return '—'
  const abs = Math.abs(value)
  const digits = abs >= 1000 ? 0 : abs >= 0.095 ? 2 : abs >= 0.0095 ? 3 : 4
  return value.toFixed(digits)
}

/** 展示单位的货币符号。 */
export function unitSymbol(unit: BoardUnit): '$' | '¥' {
  return unit === 'cny' ? '¥' : '$'
}

/** 本站价（$ 额度）换算到展示单位：额度口径原样返回，人民币口径除以每 ¥1 到账额度。 */
export function inUnit(credit: number | null | undefined, unit: BoardUnit, creditPerCny: number): number | null {
  if (credit == null || !Number.isFinite(credit)) return null
  return unit === 'cny' ? credit / creditPerCny : credit
}

/**
 * 官方价的写法：额度口径下保留官方原币种（美元模型 $、国产模型 ¥），
 * 人民币口径下统一折成 ¥。官方价未知返回空串。
 */
export function formatOfficial(
  metric: BoardMetric | null | undefined,
  currency: PricingBoardCurrency,
  unit: BoardUnit
): string {
  if (!metric || metric.official == null || metric.officialCny == null) return ''
  if (unit === 'credit' && currency === 'USD') return `$${formatMoney(metric.official)}`
  return `¥${formatMoney(metric.officialCny)}`
}

/** 折扣比是否算得上折扣（不足 9.95 折才展示折扣）。 */
export function isDiscount(ratio: number | null | undefined): ratio is number {
  return typeof ratio === 'number' && Number.isFinite(ratio) && ratio > 0 && ratio * 10 < 9.95
}

/** 折扣比 → 「几折」数字：不足 1 折保留两位小数（0.21），否则一位（1.8、4）。非折扣返回 null。 */
export function zheNumber(ratio: number | null | undefined): string | null {
  if (!isDiscount(ratio)) return null
  const zhe = ratio * 10
  return zhe < 0.995 ? zhe.toFixed(2) : String(Number(zhe.toFixed(1)))
}

/** 折扣比 → 省下的百分比数字（97.9）。 */
export function savedPercent(ratio: number): string {
  return String(Number(((1 - ratio) * 100).toFixed(1)))
}

/** 倍率展示：去掉多余的 0（0.14、1.2、2）。 */
export function formatRate(rate: number): string {
  return String(Number(rate.toFixed(4)))
}
