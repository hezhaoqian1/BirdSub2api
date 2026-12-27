import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { CryptoDeposit, CryptoDepositInfo } from '@/api/cryptoDeposit'

const api = vi.hoisted(() => ({
  ensureAddress: vi.fn(),
  getDeposits: vi.fn(),
  lookup: vi.fn(),
}))
const toasts = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))

vi.mock('@/api/cryptoDeposit', () => ({ cryptoDepositAPI: api }))
vi.mock('@/stores', () => ({ useAppStore: () => toasts }))
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: { value: false }, copyToClipboard: vi.fn() }),
}))
vi.mock('qrcode', () => ({ default: { toDataURL: vi.fn(async (text: string) => 'data:image/png;base64,' + text) } }))
vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    // Error texts come back "translated" so that the error helper does not
    // take them for missing keys and fall back to the server's message.
    t: (key: string, params?: Record<string, unknown>) => {
      if (key.startsWith('cryptoDeposit.errors.')) return 'translated ' + key
      return params && Object.keys(params).length > 0 ? `${key} ${JSON.stringify(params)}` : key
    },
  }),
}))

import CryptoDepositPanel from '../CryptoDepositPanel.vue'

enableAutoUnmount(afterEach)

const ADDRESS = '0x21bb558CB5285Ad271C0ed409b451949Dc966B95'

function info(overrides: Partial<CryptoDepositInfo> = {}): CryptoDepositInfo {
  return {
    available: true,
    credit_rate: '6.65',
    min_deposit: '1',
    address: '',
    networks: [{
      chain: 'bsc',
      name: 'BNB Smart Chain',
      standard: 'BEP20',
      native_symbol: 'BNB',
      tokens: [{ symbol: 'USDT', contract: '0x55d398326f99059fF775485246999027B3197955', decimals: 18 }],
      confirmations: 15,
      estimated_seconds: 23,
      explorer_tx: 'https://bscscan.com/tx/',
      explorer_address: 'https://bscscan.com/address/',
    }],
    ...overrides,
  }
}

function deposit(overrides: Partial<CryptoDeposit> = {}): CryptoDeposit {
  return {
    id: 1,
    chain: 'bsc',
    network: 'BNB Smart Chain',
    token: 'USDT',
    amount: '10',
    status: 'confirming',
    confirmations: 6,
    required_confirmations: 15,
    tx_hash: '0x60ebbba400bd7677a02f40db2f664f5f995fecaf0b43680755a25df84cd6e35d',
    explorer_url: 'https://bscscan.com/tx/0x60ebbba400bd7677a02f40db2f664f5f995fecaf0b43680755a25df84cd6e35d',
    detected_at: '2026-12-27T00:52:07+08:00',
    ...overrides,
  }
}

function listOf(...items: CryptoDeposit[]) {
  return { data: { items } }
}

async function mountPanel(props: CryptoDepositInfo) {
  const wrapper = mount(CryptoDepositPanel, {
    props: { info: props, username: 'bird', balance: 12.5 },
    global: { stubs: { Icon: true } },
  })
  await flushPromises()
  return wrapper
}

describe('USDT deposit panel', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    for (const mock of [...Object.values(api), ...Object.values(toasts)]) mock.mockReset()
    api.getDeposits.mockResolvedValue(listOf())
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the rate, the network and the minimum before anything else', async () => {
    const wrapper = await mountPanel(info())
    expect(wrapper.get('[data-testid="crypto-deposit-rate"]').text()).toContain('"rate":"6.65"')
    expect(wrapper.get('[data-testid="crypto-deposit-min"]').text()).toBe('cryptoDeposit.facts.minInline {"amount":"1","token":"USDT"}')
    const chain = wrapper.get('[data-testid="crypto-deposit-network-bsc"]')
    expect(chain.text()).toContain('BNB Smart Chain')
    expect(chain.text()).toContain('BEP20')
    // The transfer warnings belong next to the address, once there is one.
    expect(wrapper.find('[data-testid="crypto-deposit-warn"]').exists()).toBe(false)
  })

  it('states the only network and token as already picked', async () => {
    const wrapper = await mountPanel(info())
    const step = wrapper.get('[data-testid="crypto-deposit-step-choose"]')
    expect(step.findAll('button')).toHaveLength(2)
    expect(wrapper.get('[data-testid="crypto-deposit-network-bsc"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="crypto-deposit-token-USDT"]').attributes('aria-pressed')).toBe('true')
  })

  it('puts the network and token warnings next to the address', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    const warn = wrapper.get('[data-testid="crypto-deposit-warn"]').text()
    expect(warn).toContain('cryptoDeposit.warn.only {"network":"BNB Smart Chain","standard":"BEP20","token":"USDT"}')
    expect(warn).toContain('cryptoDeposit.warn.exchange {"label":"BSC / BEP20"}')
    expect(warn).toContain('cryptoDeposit.warn.other {"tokens":"USDT","others":"TRC20 / ERC20"}')
    expect(warn).toContain('cryptoDeposit.warn.min {"amount":"1","token":"USDT"}')
  })

  it('tells the user to just send, as the first thing said about the address', async () => {
    for (const props of [info(), info({ address: ADDRESS })]) {
      const step = (await mountPanel(props)).get('[data-testid="crypto-deposit-step-transfer"]')
      expect(step.text()).toContain('cryptoDeposit.steps.transfer.title')
      // Right under the step title, before the address or the button to get one.
      expect(step.get('h3 + p').text()).toBe('cryptoDeposit.address.justSend')
    }
  })

  it('puts the familiar mark beside each network and coin it has one for', async () => {
    const networks = info().networks!
    networks[0].tokens.push(
      { symbol: 'USDC', contract: '0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d', decimals: 18 },
      { symbol: 'FDUSD', contract: '0xc5f0f7b66764F6ec8C8Dff7BA683102295E16409', decimals: 18 },
    )
    networks.push({ ...networks[0], chain: 'ethereum', name: 'Ethereum', standard: 'ERC20' })
    const wrapper = await mountPanel(info({ networks }))

    const mark = (kind: string, id: string) => wrapper.get(`[data-testid="crypto-deposit-${kind}-${id}"]`).find('img')
    expect(mark('network', 'bsc').attributes('src')).toContain('bnb')
    expect(mark('token', 'USDT').attributes('src')).toContain('usdt')
    expect(mark('token', 'USDC').attributes('src')).toContain('usdc')
    // The name next to it already says what it is; a screen reader should not hear it twice.
    expect(mark('token', 'USDT').attributes('alt')).toBe('')

    // Nothing is guessed for a network or coin without a mark: it shows its name alone.
    expect(mark('network', 'ethereum').exists()).toBe(false)
    expect(wrapper.get('[data-testid="crypto-deposit-network-ethereum"]').text()).toContain('Ethereum')
    expect(mark('token', 'FDUSD').exists()).toBe(false)
    expect(wrapper.get('[data-testid="crypto-deposit-token-FDUSD"]').text()).toBe('FDUSD')
  })

  it('follows the token the user picks', async () => {
    const networks = info().networks!
    networks[0].tokens.push({ symbol: 'USDC', contract: '0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d', decimals: 18 })
    const wrapper = await mountPanel(info({ address: ADDRESS, networks }))
    expect(wrapper.get('[data-testid="crypto-deposit-token-USDT"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="crypto-deposit-token-USDC"]').attributes('aria-pressed')).toBe('false')
    expect(wrapper.get('[data-testid="crypto-deposit-estimate-unit"]').text()).toBe('USDT')

    await wrapper.get('[data-testid="crypto-deposit-token-USDC"]').trigger('click')

    expect(wrapper.get('[data-testid="crypto-deposit-token-USDC"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="crypto-deposit-token-USDT"]').attributes('aria-pressed')).toBe('false')
    expect(wrapper.get('[data-testid="crypto-deposit-rate"]').text()).toContain('"token":"USDC"')
    expect(wrapper.get('[data-testid="crypto-deposit-estimate-unit"]').text()).toBe('USDC')
    expect(wrapper.get('[data-testid="crypto-deposit-min"]').text()).toContain('"token":"USDC"')
    const warn = wrapper.get('[data-testid="crypto-deposit-warn"]').text()
    expect(warn).toContain('"standard":"BEP20","token":"USDC"')
    // Both tokens are still accepted; only the wording follows the pick.
    expect(warn).toContain('cryptoDeposit.warn.other {"tokens":"USDT / USDC","others":"TRC20 / ERC20"}')
    // The address is the same whatever is picked.
    expect(wrapper.get('[data-testid="crypto-deposit-address"]').text()).toBe(ADDRESS)
  })

  it('follows the network the user picks', async () => {
    const networks = info().networks!
    networks.push({
      chain: 'ethereum',
      name: 'Ethereum',
      standard: 'ERC20',
      native_symbol: 'ETH',
      tokens: [{ symbol: 'USDC', contract: '0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48', decimals: 6 }],
      confirmations: 12,
      estimated_seconds: 150,
      explorer_tx: 'https://etherscan.io/tx/',
      explorer_address: 'https://etherscan.io/address/',
    })
    const wrapper = await mountPanel(info({ address: ADDRESS, networks }))
    expect(wrapper.get('[data-testid="crypto-deposit-explorer"]').attributes('href')).toBe('https://bscscan.com/address/' + ADDRESS)
    // 23 seconds is "under a minute", not "about 1 minute".
    const eta = () => wrapper.get('[data-testid="crypto-deposit-eta"]')
    expect(eta().text()).toBe('cryptoDeposit.facts.etaInline {"eta":"cryptoDeposit.facts.etaWithinMinute"}')
    expect(eta().attributes('title')).toBe('cryptoDeposit.facts.etaHint {"count":15}')

    await wrapper.get('[data-testid="crypto-deposit-network-ethereum"]').trigger('click')

    expect(eta().text()).toBe('cryptoDeposit.facts.etaInline {"eta":"cryptoDeposit.facts.etaValue {\\"minutes\\":3}"}')
    expect(eta().attributes('title')).toBe('cryptoDeposit.facts.etaHint {"count":12}')

    expect(wrapper.get('[data-testid="crypto-deposit-network-ethereum"]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('[data-testid="crypto-deposit-network-bsc"]').attributes('aria-pressed')).toBe('false')
    // USDT is not offered on the second network, so its first token takes over.
    expect(wrapper.find('[data-testid="crypto-deposit-token-USDT"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="crypto-deposit-token-USDC"]').attributes('aria-pressed')).toBe('true')
    const warn = wrapper.get('[data-testid="crypto-deposit-warn"]').text()
    expect(warn).toContain('cryptoDeposit.warn.only {"network":"Ethereum","standard":"ERC20","token":"USDC"}')
    // No exchange nickname is known for this network, so its standard is used,
    // and a network the site accepts is not listed among the wrong ones.
    expect(warn).toContain('cryptoDeposit.warn.exchange {"label":"ERC20"}')
    expect(warn).toContain('"others":"TRC20"')
    expect(wrapper.get('[data-testid="crypto-deposit-explorer"]').attributes('href')).toBe('https://etherscan.io/address/' + ADDRESS)
  })

  it('issues an address only when the user asks for one', async () => {
    api.ensureAddress.mockResolvedValue({ data: { address: ADDRESS } })
    const wrapper = await mountPanel(info())
    expect(api.ensureAddress).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="crypto-deposit-address"]').exists()).toBe(false)

    await wrapper.get('[data-testid="crypto-deposit-get-address"]').trigger('click')
    await flushPromises()

    expect(api.ensureAddress).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="crypto-deposit-address"]').text()).toBe(ADDRESS)
    expect(wrapper.get('[data-testid="crypto-deposit-qr"]').attributes('src')).toContain(ADDRESS)
    expect(wrapper.emitted('address')).toEqual([[ADDRESS]])
  })

  it('reports why an address could not be issued and keeps the button', async () => {
    api.ensureAddress.mockRejectedValue({ reason: 'CRYPTO_DEPOSIT_UNAVAILABLE', message: 'under maintenance' })
    const wrapper = await mountPanel(info())
    await wrapper.get('[data-testid="crypto-deposit-get-address"]').trigger('click')
    await flushPromises()
    expect(toasts.showError).toHaveBeenCalledWith('translated cryptoDeposit.errors.CRYPTO_DEPOSIT_UNAVAILABLE')
    expect(wrapper.find('[data-testid="crypto-deposit-get-address"]').exists()).toBe(true)
  })

  it('shows an address the user already has without asking again', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    expect(wrapper.get('[data-testid="crypto-deposit-address"]').text()).toBe(ADDRESS)
    expect(wrapper.find('[data-testid="crypto-deposit-get-address"]').exists()).toBe(false)
    expect(api.ensureAddress).not.toHaveBeenCalled()
  })

  it('estimates what a transfer buys and warns below the minimum', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS, min_deposit: '5' }))
    expect(wrapper.get('[data-testid="crypto-deposit-estimate"]').text()).toBe('$665.00')
    const input = wrapper.get('[data-testid="crypto-deposit-estimate-input"]')
    await input.setValue('25.123456')
    expect(wrapper.get('[data-testid="crypto-deposit-estimate"]').text()).toBe('$167.07')
    expect(wrapper.findAll('p').filter((p) => p.text().includes('cryptoDeposit.warn.min')).length).toBe(0)
    await input.setValue('2')
    expect(wrapper.findAll('p').filter((p) => p.text().includes('cryptoDeposit.warn.min')).length).toBe(1)
  })

  it('hides the address during maintenance but keeps the history', async () => {
    api.getDeposits.mockResolvedValue(listOf(deposit({ status: 'credited', credit_amount: '66.50' })))
    const wrapper = await mountPanel(info({ available: false, reason: 'unverified', networks: null, address: '' }))
    expect(wrapper.find('[data-testid="crypto-deposit-maintenance"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="crypto-deposit-get-address"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="crypto-deposit-address"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="crypto-deposit-row-credited"]').exists()).toBe(true)
    // With no steps above it the list is plain history, not "step 3".
    expect(wrapper.get('[data-testid="crypto-deposit-records-title"]').text()).toBe('cryptoDeposit.records.title')
    expect(wrapper.text()).not.toContain('cryptoDeposit.steps.wait.hint')
  })

  it('presents the records as the last step while deposits are open', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    expect(wrapper.get('[data-testid="crypto-deposit-records-title"]').text()).toBe('cryptoDeposit.steps.wait.title')
    expect(wrapper.get('[data-testid="crypto-deposit-records"]').text()).toContain('cryptoDeposit.steps.wait.hint')
  })

  it('lists deposits with their confirmation progress and credited amount', async () => {
    api.getDeposits.mockResolvedValue(listOf(
      deposit({ id: 3, status: 'confirming', confirmations: 6 }),
      deposit({ id: 2, status: 'below_min', amount: '0.5' }),
      deposit({ id: 1, status: 'credited', amount: '25.123456', credit_amount: '167.07' }),
    ))
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    expect(wrapper.get('[data-testid="crypto-deposit-row-confirming"]').text()).toContain('"current":6,"required":15')
    expect(wrapper.get('[data-testid="crypto-deposit-row-below_min"]').text()).toContain('cryptoDeposit.statusHint.below_min')
    const credited = wrapper.get('[data-testid="crypto-deposit-row-credited"]')
    expect(credited.text()).toContain('25.123456')
    expect(credited.text()).toContain('+$167.07')
    expect(credited.get('a').attributes('href')).toContain('https://bscscan.com/tx/0x60eb')
    expect(credited.get('a').attributes('rel')).toBe('noopener noreferrer')
  })

  it('announces a deposit that is credited while the page is open, once', async () => {
    api.getDeposits.mockResolvedValueOnce(listOf(
      deposit({ id: 2, status: 'confirming' }),
      deposit({ id: 1, status: 'credited', credit_amount: '10.00' }),
    ))
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    // What was already credited when the page opened is history, not news.
    expect(wrapper.emitted('credited')).toBeUndefined()
    expect(toasts.showSuccess).not.toHaveBeenCalled()

    api.getDeposits.mockResolvedValue(listOf(
      deposit({ id: 2, status: 'credited', credit_amount: '66.50' }),
      deposit({ id: 1, status: 'credited', credit_amount: '10.00' }),
    ))
    await vi.advanceTimersByTimeAsync(4000)
    await flushPromises()
    expect(wrapper.emitted('credited')).toHaveLength(1)
    expect(toasts.showSuccess).toHaveBeenCalledWith('cryptoDeposit.creditedToast {"amount":"66.50"}')

    await vi.advanceTimersByTimeAsync(20000)
    await flushPromises()
    expect(wrapper.emitted('credited')).toHaveLength(1)
    expect(toasts.showSuccess).toHaveBeenCalledTimes(1)
  })

  it('refreshes quickly while a deposit is confirming and slowly otherwise', async () => {
    api.getDeposits.mockResolvedValue(listOf(deposit({ status: 'confirming' })))
    await mountPanel(info({ address: ADDRESS }))
    expect(api.getDeposits).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(4000)
    expect(api.getDeposits).toHaveBeenCalledTimes(2)

    api.getDeposits.mockResolvedValue(listOf(deposit({ status: 'credited', credit_amount: '66.50' })))
    await vi.advanceTimersByTimeAsync(4000)
    expect(api.getDeposits).toHaveBeenCalledTimes(3)
    await vi.advanceTimersByTimeAsync(4000)
    expect(api.getDeposits).toHaveBeenCalledTimes(3)
    await vi.advanceTimersByTimeAsync(11000)
    expect(api.getDeposits).toHaveBeenCalledTimes(4)
  })

  it('stops refreshing once the panel is gone', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(60000)
    expect(api.getDeposits).toHaveBeenCalledTimes(1)
  })

  it('looks a transaction up by hash and explains each outcome', async () => {
    const wrapper = await mountPanel(info({ address: ADDRESS }))
    await wrapper.findAll('button').find((b) => b.text().includes('cryptoDeposit.lookup.title'))!.trigger('click')
    const input = wrapper.get('[data-testid="crypto-deposit-lookup-input"]')

    api.lookup.mockResolvedValueOnce({ data: { status: 'no_transfer', deposits: null } })
    await input.setValue('0xabc')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.lookup).toHaveBeenCalledWith('0xabc')
    expect(wrapper.get('[data-testid="crypto-deposit-lookup-result"]').text()).toBe('cryptoDeposit.lookup.no_transfer')

    api.lookup.mockRejectedValueOnce({ reason: 'CRYPTO_DEPOSIT_RATE_LIMITED', message: 'too many lookups' })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[data-testid="crypto-deposit-lookup-result"]').text()).toBe('translated cryptoDeposit.errors.CRYPTO_DEPOSIT_RATE_LIMITED')

    api.lookup.mockResolvedValueOnce({ data: { status: 'found', deposits: [deposit()] } })
    const before = api.getDeposits.mock.calls.length
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[data-testid="crypto-deposit-lookup-result"]').text()).toBe('cryptoDeposit.lookup.found')
    expect(api.getDeposits.mock.calls.length).toBe(before + 1)
    expect((input.element as HTMLInputElement).value).toBe('')
  })
})
