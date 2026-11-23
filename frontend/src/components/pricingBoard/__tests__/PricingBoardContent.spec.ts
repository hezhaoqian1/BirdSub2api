import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import PricingBoardContent from '../PricingBoardContent.vue'
import type { PricingBoardGroup, PricingBoardModel, PricingBoardResponse } from '@/api/pricingBoard'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
      locale: { value: 'zh-CN' }
    })
  }
})

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isAuthenticated: false })
}))

const copyToClipboard = vi.fn()
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard })
}))

function model(name: string, input: number, output: number, overrides: Partial<PricingBoardModel> = {}): PricingBoardModel {
  const prices = { input, output, cache_read: input / 10, cache_write: null }
  return { name, currency: 'USD', official: { ...prices }, price: { ...prices }, ...overrides }
}

function group(overrides: Partial<PricingBoardGroup>): PricingBoardGroup {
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

const response: PricingBoardResponse = {
  description: '',
  usd_cny_rate: 6.7,
  credit_per_cny: 1,
  recharge_fee_rate: 1.8,
  groups: [
    group({
      id: 54,
      name: 'GPT 官key',
      rate_multiplier: 0.7,
      models: [
        model('gpt-6.2-astra', 8, 40),
        model('gpt-6.2-sol', 2, 10, { aliases: ['gpt-6.2'] }),
        model('gpt-6.1-sol', 2, 10),
        model('gpt-6-astra', 10, 50),
        model('gpt-5.6-sol', 5, 30),
        model('gpt-5.4', 2.5, 15),
        model('gpt-4o', 2.5, 10)
      ]
    }),
    group({ id: 37, name: 'GPT 福利分组', rate_multiplier: 0.14, models: [model('gpt-6.2-sol', 2, 10)] }),
    group({
      id: 42,
      name: 'DeepSeek 官方渠道',
      platform: 'deepseek',
      rate_multiplier: 0.4,
      models: [
        model('deepseek-v4-pro', 4.5, 13.5, {
          currency: 'CNY',
          peak: { timezone: 'Asia/Shanghai', periods: [{ start_time: '09:00', end_time: '12:00', multiplier: 2 }] }
        })
      ]
    }),
    group({
      id: 21,
      name: 'GPT IMAGE',
      rate_multiplier: 1,
      image_prices: { '1k': 0.04, '2k': 0.06, '4k': 0.12 },
      media_models: ['gpt-image-2']
    })
  ]
}

function mountBoard(props: Partial<InstanceType<typeof PricingBoardContent>['$props']> = {}) {
  return mount(PricingBoardContent, { props: { response, loading: false, ...props } })
}

describe('PricingBoardContent', () => {
  it('renders one card per group, cheapest first within a family, with the official discount stamped', () => {
    const wrapper = mountBoard()
    const cards = wrapper.findAll('.pb-fare')
    expect(cards.map((card) => card.attributes('data-group-id'))).toEqual(['37', '54', '21', '42'])

    // 倍率 0.14 ÷ 汇率 6.7 → 官方 0.21 折；国产模型倍率即折扣 → 4 折。
    expect(cards[0].find('.pb-stamp b').text()).toBe('0.21')
    expect(cards[1].find('.pb-stamp b').text()).toBe('1')
    expect(cards[3].find('.pb-stamp b').text()).toBe('4')

    // 默认按 $ 额度：本站价是扣掉的额度，划掉的是官方原价。
    const firstRow = cards[0].find('tbody tr')
    const cells = firstRow.findAll('td.pb-px')
    expect(cells[1].find('b').text()).toBe('$1.40')
    expect(cells[1].find('s').text()).toBe('$10.00')
    expect(cards[0].find('thead th:last-child small').text()).toBe('pricingBoard.table.unit:{"sym":"$"}')
  })

  it('shows per-image prices instead of a token table for image groups', () => {
    const image = mountBoard().find('[data-group-id="21"]')
    expect(image.find('table').exists()).toBe(false)
    expect(image.findAll('.pb-shots dd').map((dd) => dd.text().replace(/\s+/g, ' '))).toEqual([
      '$0.040 pricingBoard.image.perImage',
      '$0.060 pricingBoard.image.perImage',
      '$0.12 pricingBoard.image.perImage'
    ])
    expect(image.find('.pb-stamp').classes()).toContain('plain')
    expect(image.find('.pb-media code').text()).toBe('gpt-image-2')
  })

  it('collapses long model lists until expanded', async () => {
    const card = mountBoard().find('[data-group-id="54"]')
    expect(card.findAll('tbody tr')).toHaveLength(5)
    await card.find('.pb-more').trigger('click')
    expect(card.findAll('tbody tr')).toHaveLength(7)
  })

  it('filters by family and by model name, matching aliases too', async () => {
    const wrapper = mountBoard()
    await wrapper.findAll('.pb-tab')[2].trigger('click') // 全部 / GPT / DeepSeek
    expect(wrapper.findAll('.pb-fare').map((card) => card.attributes('data-group-id'))).toEqual(['42'])

    await wrapper.findAll('.pb-tab')[0].trigger('click')
    await wrapper.find('#pb-search').setValue('GPT-6.2')
    const cards = wrapper.findAll('.pb-fare')
    expect(cards.map((card) => card.attributes('data-group-id'))).toEqual(['37', '54'])
    expect(cards[1].findAll('tbody tr code').map((code) => code.text())).toEqual(['gpt-6.2-astra', 'gpt-6.2-sol'])
    expect(cards[1].find('.pb-more').exists()).toBe(false)

    await wrapper.find('#pb-search').setValue('no-such-model')
    expect(wrapper.find('.pb-fare').exists()).toBe(false)
    expect(wrapper.find('.pb-empty').exists()).toBe(true)
  })

  it('switches every price between $ credit and CNY paid', async () => {
    const wrapper = mountBoard()
    const cell = (groupId: number) => wrapper.find(`[data-group-id="${groupId}"] tbody tr td.pb-px:nth-of-type(2)`)
    const price = (groupId: number) => [cell(groupId).find('b').text(), cell(groupId).find('s').text()]

    // 额度口径：本站价写 $，官方价保留原币种（国产模型是 ¥）。
    expect(price(37)).toEqual(['$1.40', '$10.00'])
    expect(price(42)).toEqual(['$5.40', '¥13.50'])

    await wrapper.findAll('.pb-seg')[1].findAll('button')[1].trigger('click')
    // 人民币口径：两边都折成 ¥，按张价格同样切换。
    expect(price(37)).toEqual(['¥1.40', '¥67.00'])
    expect(price(42)).toEqual(['¥5.40', '¥13.50'])
    expect(wrapper.find('[data-group-id="21"] .pb-shots dd').text()).toContain('¥0.040')
  })

  it('marks each family with its vendor icon in the tabs, section titles and card tags', () => {
    const wrapper = mountBoard()
    const tabs = wrapper.findAll('.pb-tab')
    expect(tabs[0].find('.pb-vicon').exists()).toBe(false) // 「全部」没有图标
    expect(tabs[1].find('.pb-vicon svg').exists()).toBe(true)
    expect(tabs[2].find('.pb-vicon svg').exists()).toBe(true)
    expect(wrapper.find('.pb-route-head h2 .pb-vicon svg').exists()).toBe(true)
    expect(wrapper.find('[data-group-id="42"] .pb-tag .pb-vicon svg').exists()).toBe(true)
  })

  it('lists the groups of a family as jump links that scroll to the card', async () => {
    const scrollIntoView = vi.fn()
    Element.prototype.scrollIntoView = scrollIntoView
    const wrapper = mountBoard()
    const sections = wrapper.findAll('.pb-route')

    // GPT 有 3 个分组 → 有入口，角标写折扣（没有折扣可比时写倍率）；DeepSeek 只有 1 个分组 → 不显示。
    const links = sections[0].findAll('.pb-jump button')
    expect(links.map((link) => link.find('i').text())).toEqual([
      '0.21 pricingBoard.discount.unit',
      '1 pricingBoard.discount.unit',
      '×1'
    ])
    expect(links[1].text()).toContain('GPT 官key')
    expect(sections[1].find('.pb-jump').exists()).toBe(false)

    vi.useFakeTimers()
    try {
      await links[1].trigger('click')
      const target = wrapper.find('[data-group-id="54"]')
      expect(scrollIntoView).toHaveBeenCalledTimes(1)
      expect(scrollIntoView.mock.instances[0]).toBe(target.element)
      expect(target.classes()).toContain('flash')

      vi.advanceTimersByTime(2000)
      await wrapper.vm.$nextTick()
      expect(target.classes()).not.toContain('flash')
    } finally {
      vi.useRealTimers()
    }
  })

  it('compares one model across groups in the by-model view', async () => {
    const wrapper = mountBoard()
    await wrapper.findAll('.pb-seg')[0].findAll('button')[1].trigger('click')
    expect(wrapper.find('.pb-fare').exists()).toBe(false)

    const rows = wrapper.findAll('.pb-mrow')
    const sol = rows.find((row) => row.find('code').text() === 'gpt-6.2-sol')
    expect(sol).toBeDefined()
    const offers = sol!.findAll('.pb-cmp-row:not(.ref)')
    expect(offers.map((offer) => offer.find('.pb-g').text())).toEqual(['GPT 福利分组', 'GPT 官key'])
    expect(offers[0].find('.pb-p').text()).toBe('$0.28 / 1.40')
    expect(sol!.find('.pb-cmp-row.ref .pb-p').text()).toBe('$2.00 / $10.00')
    // 条形按真实折扣（折人民币后）画，不随展示单位变化。
    expect(offers[0].find('.pb-track i').attributes('style')).toContain('--pb-w: 2.09%')

    await wrapper.findAll('.pb-seg')[1].findAll('button')[1].trigger('click')
    expect(offers[0].find('.pb-p').text()).toBe('¥0.28 / 1.40')
    expect(sol!.find('.pb-cmp-row.ref .pb-p').text()).toBe('¥13.40 / ¥67.00')
  })

  it('picks the worked examples itself: cheapest group per family, biggest discount first', () => {
    const picker = mountBoard().findAll('.pb-picker button')
    expect(picker.map((button) => button.text())).toEqual(['GPT 福利分组 ×0.14', 'DeepSeek 官方渠道 ×0.4'])
    expect(picker[0].attributes('aria-pressed')).toBe('true')
  })

  it('uses the example groups chosen by the admin, in that order', () => {
    // 21 只有按张计费的生图模型、999 不存在：都没法演示折扣，跳过。
    const wrapper = mountBoard({ response: { ...response, example_group_ids: [42, 21, 54, 999] } })
    const picker = wrapper.findAll('.pb-picker button')
    expect(picker.map((button) => button.text())).toEqual(['DeepSeek 官方渠道 ×0.4', 'GPT 官key ×0.7'])
    expect(picker[0].attributes('aria-pressed')).toBe('true')
    // 默认例子是第一个指定的分组：国产模型倍率 0.4 → 4 折。
    expect(wrapper.find('.pb-calc li.final .pb-v').text()).toBe('¥5.40')

    // 指定的分组一个都用不上时退回自动挑选。
    const fallback = mountBoard({ response: { ...response, example_group_ids: [999] } })
    expect(fallback.findAll('.pb-picker button').map((button) => button.text())).toEqual([
      'GPT 福利分组 ×0.14',
      'DeepSeek 官方渠道 ×0.4'
    ])
  })

  it('copies a model name', async () => {
    const wrapper = mountBoard()
    await wrapper.find('[data-group-id="37"] .pb-copy').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith('gpt-6.2-sol')
  })

  it('shows loading, error and empty states', () => {
    expect(mountBoard({ loading: true }).find('.pb-state').text()).toContain('pricingBoard.loading')
    expect(mountBoard({ error: true }).find('.pb-state.error').text()).toBe('pricingBoard.loadFailed')
    const empty = mount(PricingBoardContent, { props: { response: { ...response, groups: [] }, loading: false } })
    expect(empty.find('.pb-state').text()).toBe('pricingBoard.empty')
  })
})
