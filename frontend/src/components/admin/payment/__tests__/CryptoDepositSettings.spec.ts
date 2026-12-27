import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { CryptoConfigView, CryptoEndpointProbe } from '@/api/admin/cryptoDeposit'

const api = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateConfig: vi.fn(),
  probeRPC: vi.fn(),
  rescan: vi.fn(),
  cancelRescan: vi.fn(),
}))
const toasts = vi.hoisted(() => ({ showSuccess: vi.fn(), showError: vi.fn() }))
const stepUpRun = vi.hoisted(() => vi.fn(async (action: () => Promise<unknown>) => action()))

vi.mock('@/api/admin/cryptoDeposit', () => ({ adminCryptoDepositAPI: api, default: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => toasts }))
vi.mock('@/stores', () => ({ useAppStore: () => toasts }))
vi.mock('@/composables/useStepUp', () => ({
  useStepUp: () => ({ run: stepUpRun, visible: { value: false }, blockedReason: { value: '' }, onVerified: vi.fn(), onCancelled: vi.fn() }),
  isStepUpCancelled: (err: unknown) => (err as { cancelled?: boolean } | null)?.cancelled === true,
}))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params && Object.keys(params).length > 0 ? `${key} ${JSON.stringify(params)}` : key,
  }),
}))

import CryptoDepositSettings from '../CryptoDepositSettings.vue'

enableAutoUnmount(afterEach)

const DEFAULT_RPC = ['https://one.example.com', 'https://two.example.org']

function configView(): CryptoConfigView {
  return {
    config: {
      enabled: true,
      credit_rate: '6.65',
      min_deposit: '1',
      poll_seconds: 5,
      chains: { bsc: { enabled: true, rpc: [...DEFAULT_RPC], confirmations: 15, tokens: ['USDT'] } },
      sweep: { auto: true, min_amount: '2', max_fee_native: '0.0003', daily_tx_limit: 200, low_gas_alert: '0.002' },
    },
    options: [{
      chain: 'bsc',
      name: 'BNB Smart Chain',
      standard: 'BEP20',
      native_symbol: 'BNB',
      tokens: [
        { symbol: 'USDT', contract: '0x55d398326f99059fF775485246999027B3197955', decimals: 18 },
        { symbol: 'USDC', contract: '0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d', decimals: 18 },
      ],
      default_rpc: [...DEFAULT_RPC],
      default_confirmations: 15,
    }],
  } as CryptoConfigView
}

function probeRow(host: string, overrides: Partial<CryptoEndpointProbe> = {}): CryptoEndpointProbe {
  return { host, operator: host.replace('https://', ''), ok: true, head: 141642700, latency_ms: 200, can_scan: true, ...overrides }
}

async function mountSettings(props: { rescanRemaining?: number } = {}) {
  const wrapper = mount(CryptoDepositSettings, {
    props,
    global: { stubs: { Icon: true, LoadingSpinner: true, TotpStepUpDialog: true } },
  })
  await flushPromises()
  return wrapper
}

async function runProbe(wrapper: Awaited<ReturnType<typeof mountSettings>>, rows: CryptoEndpointProbe[]) {
  api.probeRPC.mockResolvedValue({ data: { items: rows } })
  await wrapper.findAll('button').find((b) => b.text().includes('cryptoDeposit.admin.settings.rpcTest'))!.trigger('click')
  await flushPromises()
}

describe('USDT deposit settings', () => {
  beforeEach(() => {
    for (const mock of [...Object.values(api), ...Object.values(toasts)]) mock.mockReset()
    stepUpRun.mockReset().mockImplementation(async (action: () => Promise<unknown>) => action())
    api.getConfig.mockResolvedValue({ data: configView() })
  })

  it('saves through the step-up check, with the node list as typed', async () => {
    const wrapper = await mountSettings()
    await wrapper.get('[data-testid="crypto-deposit-rate-input"]').setValue('7')
    await wrapper.get('[data-testid="crypto-deposit-rpc"]').setValue(' https://a.example.com \n\nhttps://b.example.net,https://c.example.io ')
    api.updateConfig.mockImplementation(async (config) => ({ data: config }))

    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(stepUpRun).toHaveBeenCalledTimes(1)
    const sent = api.updateConfig.mock.calls[0][0]
    expect(sent.credit_rate).toBe('7')
    expect(sent.chains.bsc.rpc).toEqual(['https://a.example.com', 'https://b.example.net', 'https://c.example.io'])
    expect(sent.chains.bsc.tokens).toEqual(['USDT'])
    expect(toasts.showSuccess).toHaveBeenCalledWith('cryptoDeposit.admin.settings.saved')
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })

  it('shows the server refusal word for word and reports nothing as saved', async () => {
    const wrapper = await mountSettings()
    api.updateConfig.mockRejectedValue({ reason: 'CRYPTO_DEPOSIT_INVALID_CONFIG', message: 'need RPC endpoints from at least two different providers' })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[data-testid="crypto-deposit-settings-error"]').text()).toBe('need RPC endpoints from at least two different providers')
    expect(toasts.showSuccess).not.toHaveBeenCalled()
    expect(wrapper.emitted('changed')).toBeUndefined()
  })

  it('stays quiet when the admin cancels the step-up check', async () => {
    const wrapper = await mountSettings()
    stepUpRun.mockRejectedValue({ cancelled: true })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.updateConfig).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="crypto-deposit-settings-error"]').exists()).toBe(false)
    expect(toasts.showSuccess).not.toHaveBeenCalled()
  })

  it('tests the nodes in the box, not the saved ones, and tells scanners from confirm-only nodes', async () => {
    const wrapper = await mountSettings()
    await wrapper.get('[data-testid="crypto-deposit-rpc"]').setValue('https://scan.example.com\nhttps://confirm.example.org\nhttps://dead.example.net')
    await runProbe(wrapper, [
      probeRow('https://scan.example.com'),
      probeRow('https://confirm.example.org', { can_scan: false, scan_error: 'exceed max addresses or topics per search position' }),
      probeRow('https://dead.example.net', { ok: false, can_scan: false, error: 'HTTP 403 with a non-JSON body' }),
    ])
    expect(api.probeRPC).toHaveBeenCalledWith('bsc', ['https://scan.example.com', 'https://confirm.example.org', 'https://dead.example.net'])
    expect(api.updateConfig).not.toHaveBeenCalled()

    expect(wrapper.findAll('[data-testid="crypto-deposit-probe-scan"]')).toHaveLength(1)
    const confirmOnly = wrapper.findAll('[data-testid="crypto-deposit-probe-confirm-only"]')
    expect(confirmOnly).toHaveLength(1)
    expect(confirmOnly[0].attributes('title')).toBe('exceed max addresses or topics per search position')
    const rows = wrapper.get('[data-testid="crypto-deposit-probes"]').findAll('li')
    expect(rows[2].text()).toContain('HTTP 403 with a non-JSON body')
    expect(rows[2].find('[data-testid="crypto-deposit-probe-confirm-only"]').exists()).toBe(false)
    // Two providers answer, but only one of them can find deposits.
    expect(wrapper.find('[data-testid="crypto-deposit-probe-one-scanner"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('cryptoDeposit.admin.settings.rpcNeedTwo')
  })

  it('warns when no node can scan, and when fewer than two providers answer', async () => {
    const wrapper = await mountSettings()
    await runProbe(wrapper, [
      probeRow('https://one.example.com', { can_scan: false, scan_error: 'limit exceeded' }),
      probeRow('https://two.example.org', { can_scan: false, scan_error: 'limit exceeded' }),
    ])
    expect(wrapper.find('[data-testid="crypto-deposit-probe-no-scanner"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="crypto-deposit-probe-one-scanner"]').exists()).toBe(false)

    await runProbe(wrapper, [
      probeRow('https://one.example.com'),
      probeRow('https://two.example.org', { ok: false, can_scan: false, error: 'timeout' }),
    ])
    expect(wrapper.text()).toContain('cryptoDeposit.admin.settings.rpcNeedTwo')
    expect(wrapper.find('[data-testid="crypto-deposit-probe-no-scanner"]').exists()).toBe(false)
  })

  it('says nothing more when two or more nodes can scan', async () => {
    const wrapper = await mountSettings()
    await runProbe(wrapper, [probeRow('https://one.example.com'), probeRow('https://two.example.org')])
    expect(wrapper.findAll('[data-testid="crypto-deposit-probe-scan"]')).toHaveLength(2)
    expect(wrapper.find('[data-testid="crypto-deposit-probe-one-scanner"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="crypto-deposit-probe-no-scanner"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('cryptoDeposit.admin.settings.rpcNeedTwo')
  })

  it('puts the default node list back in the box without saving', async () => {
    const wrapper = await mountSettings()
    const box = wrapper.get('[data-testid="crypto-deposit-rpc"]')
    await box.setValue('https://custom.example.com')
    await wrapper.findAll('button').find((b) => b.text().includes('cryptoDeposit.admin.settings.rpcDefault'))!.trigger('click')
    expect((box.element as HTMLTextAreaElement).value).toBe(DEFAULT_RPC.join('\n'))
    expect(api.updateConfig).not.toHaveBeenCalled()
  })

  it('shows a running rescan with a way to stop it, and nothing when there is none', async () => {
    const idle = await mountSettings()
    expect(idle.find('[data-testid="crypto-deposit-rescan-running"]').exists()).toBe(false)

    const wrapper = await mountSettings({ rescanRemaining: 12800 })
    expect(wrapper.get('[data-testid="crypto-deposit-rescan-running"]').text()).toContain('12,800')
    api.cancelRescan.mockResolvedValue({ data: { cancelled: true } })
    await wrapper.get('[data-testid="crypto-deposit-rescan-cancel"]').trigger('click')
    await flushPromises()

    expect(api.cancelRescan).toHaveBeenCalledWith('bsc')
    expect(toasts.showSuccess).toHaveBeenCalledWith('cryptoDeposit.admin.settings.rescanCancelled')
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })

  it('saves the daily cap on new addresses as a number', async () => {
    const wrapper = await mountSettings()
    await wrapper.get('[data-testid="crypto-deposit-address-limit"]').setValue('1200')
    api.updateConfig.mockImplementation(async (config) => ({ data: config }))
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.updateConfig.mock.calls[0][0].address_daily_limit).toBe(1200)
  })
})
