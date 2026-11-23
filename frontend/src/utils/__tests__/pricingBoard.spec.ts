import { describe, expect, it } from 'vitest'
import type { PricingBoardGroup, PricingBoardModel, PricingBoardResponse } from '@/api/pricingBoard'
import {
  buildBoard,
  buildModelIndex,
  formatMoney,
  formatOfficial,
  formatRate,
  inUnit,
  isDiscount,
  savedPercent,
  unitSymbol,
  vendorOfModel,
  zheNumber
} from '../pricingBoard'

function model(name: string, input: number, output: number, overrides: Partial<PricingBoardModel> = {}): PricingBoardModel {
  const prices = { input, output, cache_read: input / 10, cache_write: null }
  return { name, currency: 'USD', official: { ...prices }, price: { ...prices }, ...overrides }
}

function group(overrides: Partial<PricingBoardGroup> = {}): PricingBoardGroup {
  return {
    id: 1,
    name: 'g',
    description: '',
    platform: 'openai',
    subscription_type: 'standard',
    rate_multiplier: 1,
    is_exclusive: false,
    peak_rate_enabled: false,
    peak_start: '',
    peak_end: '',
    peak_rate_multiplier: 1,
    models: [],
    ...overrides
  }
}

function response(groups: PricingBoardGroup[], overrides: Partial<PricingBoardResponse> = {}): PricingBoardResponse {
  return { description: '', usd_cny_rate: 6.7, credit_per_cny: 1, recharge_fee_rate: 0, groups, ...overrides }
}

describe('pricing board math', () => {
  it('turns a USD price and a group rate into the credit deducted and an official discount', () => {
    const board = buildBoard(
      response([group({ id: 37, rate_multiplier: 0.14, models: [model('gpt-6.2-sol', 2, 10)] })])
    )
    const g = board.groups[0]
    const m = g.models[0]

    // $10 官方价 × 0.14 倍率 = 扣 $1.40 额度；¥1 = $1 额度，所以实付 ¥1.40，官方价折人民币 ¥67。
    expect(m.output?.credit).toBeCloseTo(1.4, 10)
    expect(m.output?.paid).toBeCloseTo(1.4, 10)
    expect(m.output?.officialCny).toBeCloseTo(67, 10)
    expect(m.output?.ratio).toBeCloseTo(0.14 / 6.7, 10)
    expect(m.input?.credit).toBeCloseTo(0.28, 10)
    expect(m.cacheRead?.credit).toBeCloseTo(0.028, 10)
    expect(g.ratio).toBeCloseTo(0.14 / 6.7, 10)
    expect(zheNumber(g.ratio)).toBe('0.21')
    expect(savedPercent(g.ratio as number)).toBe('97.9')
    expect(board.bestRatio).toBeCloseTo(0.14 / 6.7, 10)
  })

  it('treats CNY-priced models as already in CNY: the rate is the discount', () => {
    const board = buildBoard(
      response([
        group({
          platform: 'deepseek',
          rate_multiplier: 0.4,
          models: [model('deepseek-v4-pro', 4.5, 13.5, { currency: 'CNY' })]
        })
      ])
    )
    const g = board.groups[0]
    expect(g.currency).toBe('CNY')
    expect(g.vendor).toBe('deepseek')
    expect(g.models[0].output?.credit).toBeCloseTo(5.4, 10)
    expect(g.models[0].output?.paid).toBeCloseTo(5.4, 10)
    expect(g.models[0].output?.officialCny).toBeCloseTo(13.5, 10)
    expect(g.ratio).toBeCloseTo(0.4, 10)
    expect(zheNumber(g.ratio)).toBe('4')
  })

  it('uses the personal rate and the top-up multiplier when present', () => {
    const long = { label: '>200K', input: 8, output: 30, cache_read: null, cache_write: null }
    const board = buildBoard(
      response(
        [
          group({
            rate_multiplier: 1,
            user_rate_multiplier: 0.5,
            models: [model('claude-opus-5-5', 4, 20, { long_context: [long] })],
            image_prices: { '1k': 0.04, '2k': null, '4k': null }
          })
        ],
        { credit_per_cny: 2 }
      )
    )
    const g = board.groups[0]
    expect(g.rate).toBe(0.5)
    expect(g.baseRate).toBe(1)
    expect(g.hasUserRate).toBe(true)
    // 扣额度不受充值口径影响：$20 × 0.5 = $10；¥1 得 $2 额度，所以实付 ¥5。
    expect(g.models[0].output?.credit).toBeCloseTo(10, 10)
    expect(g.models[0].output?.paid).toBeCloseTo(5, 10)
    expect(g.ratio).toBeCloseTo(0.5 / 2 / 6.7, 10)
    // 长上下文档位和按张价格同样记额度。
    expect(g.models[0].longContext).toEqual([{ label: '>200K', input: 4, output: 15 }])
    expect(g.image?.['1k']).toBeCloseTo(0.02, 10)
    expect(inUnit(g.image?.['1k'], 'cny', board.creditPerCny)).toBeCloseTo(0.01, 10)
  })

  it('flags a model whose base price differs from the official price', () => {
    const prime = model('glm-5.3-prime', 16, 56, {
      currency: 'CNY',
      price: { input: 8, output: 28, cache_read: 2, cache_write: null }
    })
    const g = buildBoard(response([group({ platform: 'zhipu', rate_multiplier: 0.5, models: [prime] })])).groups[0]
    expect(g.ratio).toBeCloseTo(0.5, 10)
    expect(g.models[0].ratio).toBeCloseTo(0.25, 10) // 基准价是官方价的一半，实际 2.5 折
    expect(zheNumber(g.models[0].ratio)).toBe('2.5')
  })

  it('keeps prices but drops the comparison when the official price is unknown', () => {
    const m = model('mystery-model', 1, 2, { official: null })
    const view = buildBoard(response([group({ models: [m] })])).groups[0].models[0]
    expect(view.output?.credit).toBeCloseTo(2, 10)
    expect(view.output?.officialCny).toBeNull()
    expect(view.ratio).toBeNull()
    expect(formatOfficial(view.output, view.currency, 'credit')).toBe('')
  })

  it('writes prices in the chosen unit: credit keeps the official currency, CNY converts both sides', () => {
    const board = buildBoard(
      response([
        group({ id: 1, rate_multiplier: 0.14, models: [model('gpt-6.2-sol', 2, 10)] }),
        group({ id: 2, platform: 'deepseek', rate_multiplier: 0.4, models: [model('deepseek-v4-pro', 4.5, 13.5, { currency: 'CNY' })] })
      ])
    )
    const usd = board.groups.find((g) => g.id === 1)!.models[0]
    const cny = board.groups.find((g) => g.id === 2)!.models[0]

    expect(unitSymbol('credit')).toBe('$')
    expect(unitSymbol('cny')).toBe('¥')
    // 额度口径：本站 $1.40，官方保留原币种。
    expect(inUnit(usd.output?.credit, 'credit', board.creditPerCny)).toBeCloseTo(1.4, 10)
    expect(formatOfficial(usd.output, usd.currency, 'credit')).toBe('$10.00')
    expect(formatOfficial(cny.output, cny.currency, 'credit')).toBe('¥13.50')
    // 人民币口径：两边都折成 ¥。
    expect(formatOfficial(usd.output, usd.currency, 'cny')).toBe('¥67.00')
    expect(formatOfficial(cny.output, cny.currency, 'cny')).toBe('¥13.50')
    expect(inUnit(null, 'credit', 1)).toBeNull()
  })

  it('classifies a group by its models, not its API platform', () => {
    const board = buildBoard(
      response([
        group({ id: 86, platform: 'openai', models: [model('gemini-4-argon', 2, 10), model('gemini-3.8-flash', 0.75, 3.75)] }),
        group({ id: 21, platform: 'openai', rate_multiplier: 1, media_models: ['gpt-image-2'], image_prices: { '1k': 0.04, '2k': 0.06, '4k': 0.12 } })
      ])
    )
    const byId = Object.fromEntries(board.groups.map((g) => [g.id, g]))
    expect(byId[86].vendor).toBe('gemini')
    expect(byId[21].vendor).toBe('gpt')
    expect(byId[21].ratio).toBeNull() // 只有按张计费的生图模型，不比折扣
    expect(byId[21].image).toEqual({ '1k': 0.04, '2k': 0.06, '4k': 0.12, rate: 1 })
    expect(board.vendors).toEqual(['gpt', 'gemini'])
    expect(board.modelCount).toBe(3)
  })

  it('sorts groups by effective rate and hides groups with nothing to sell', () => {
    const board = buildBoard(
      response([
        group({ id: 1, name: 'b', rate_multiplier: 0.9, models: [model('gpt-5.4', 2.5, 15)] }),
        group({ id: 2, name: 'a', rate_multiplier: 0.2, models: [model('gpt-5.4', 2.5, 15)] }),
        group({ id: 3, name: 'empty', rate_multiplier: 0.1 }),
        group({ id: 4, name: 'vip', rate_multiplier: 2, user_rate_multiplier: 0.1, models: [model('gpt-5.4', 2.5, 15)] })
      ])
    )
    expect(board.groups.map((g) => g.id)).toEqual([4, 2, 1])
  })

  it('indexes each model across groups with the cheapest offer first', () => {
    const board = buildBoard(
      response([
        group({ id: 1, name: 'pricey', rate_multiplier: 0.7, models: [model('gpt-6.2-sol', 2, 10)] }),
        group({ id: 2, name: 'cheap', rate_multiplier: 0.14, models: [model('gpt-6.2-sol', 2, 10), model('gpt-6-luna', 0.1, 0.5)] })
      ])
    )
    const index = buildModelIndex(board.groups)
    const sol = index.find((entry) => entry.name === 'gpt-6.2-sol')
    expect(sol?.offers.map((o) => o.group.name)).toEqual(['cheap', 'pricey'])
    expect(index.find((entry) => entry.name === 'gpt-6-luna')?.offers).toHaveLength(1)
  })

  it('survives a missing response', () => {
    const board = buildBoard(null)
    expect(board.groups).toEqual([])
    expect(board.bestRatio).toBeNull()
    expect(board.fx).toBe(6.7)
    expect(board.creditPerCny).toBe(1)
    expect(board.exampleGroupIds).toEqual([])
  })

  it('passes through the example groups picked by the admin, in order', () => {
    const board = buildBoard(
      response([group({ id: 38, models: [model('gpt-6.2-sol', 2, 10)] })], { example_group_ids: [38, 13] })
    )
    expect(board.exampleGroupIds).toEqual([38, 13])
  })
})

describe('pricing board formatting', () => {
  it('formats money with enough digits for sub-cent prices', () => {
    expect(formatMoney(1.4)).toBe('1.40')
    expect(formatMoney(66.8)).toBe('66.80')
    expect(formatMoney(0.28)).toBe('0.28')
    expect(formatMoney(0.014)).toBe('0.014')
    expect(formatMoney(0.0028)).toBe('0.0028')
    expect(formatMoney(1340)).toBe('1340')
    expect(formatMoney(null)).toBe('—')
  })

  it('writes discounts the way they are spoken', () => {
    expect(zheNumber(0.0209)).toBe('0.21')
    expect(zheNumber(0.0597)).toBe('0.60')
    expect(zheNumber(0.179)).toBe('1.8')
    expect(zheNumber(0.4)).toBe('4')
    expect(zheNumber(0.65)).toBe('6.5')
    expect(zheNumber(1)).toBeNull()
    expect(zheNumber(1.2)).toBeNull()
    expect(zheNumber(null)).toBeNull()
    expect(isDiscount(0.99)).toBe(true)
    expect(isDiscount(0.996)).toBe(false)
    expect(savedPercent(0.4)).toBe('60')
  })

  it('formats rates without trailing zeros', () => {
    expect(formatRate(0.14)).toBe('0.14')
    expect(formatRate(1.2)).toBe('1.2')
    expect(formatRate(2)).toBe('2')
  })

  it('recognises model families by name', () => {
    expect(vendorOfModel('claude-opus-5-5')).toBe('claude')
    expect(vendorOfModel('gpt-6.2-sol')).toBe('gpt')
    expect(vendorOfModel('codex-auto-review')).toBe('gpt')
    expect(vendorOfModel('gemini-4-argon')).toBe('gemini')
    expect(vendorOfModel('kimi-k3')).toBe('kimi')
    expect(vendorOfModel('glm-5.3')).toBe('glm')
    expect(vendorOfModel('hy4-preview')).toBeNull()
  })
})
