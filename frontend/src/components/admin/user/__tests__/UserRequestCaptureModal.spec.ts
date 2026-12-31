import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import UserRequestCaptureModal from '../UserRequestCaptureModal.vue'
import type { AdminUser } from '@/types'

const api = vi.hoisted(() => ({
  getRequestCaptureStatus: vi.fn(),
  updateRequestCapture: vi.fn(),
  listRequestCaptures: vi.fn(),
  getRequestCapture: vi.fn(),
  clearRequestCaptures: vi.fn()
}))
const copyToClipboard = vi.hoisted(() => vi.fn())

vi.mock('@/api/admin', () => ({ adminAPI: { users: api } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key })
}))

const user = { id: 7, email: 'a@example.com' } as AdminUser
const off = { enabled: false, expires_at: null, retention_days: 7, max_records: 5000 }
const on = { ...off, enabled: true, expires_at: '2027-01-07T00:00:00Z' }
const row = {
  id: 3, created_at: '2026-12-31T00:00:00Z', user_id: 7, api_key_id: 5, api_key_name: 'k', group_id: 9, group_name: 'g',
  account_id: 0, account_name: '', client_request_id: '', method: 'POST', path: '/v1/responses', model: 'm', status_code: 200, duration_ms: 1500, body_bytes: 40
}

function mountModal() {
  return mount(UserRequestCaptureModal, {
    props: { show: true, user },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        ConfirmDialog: { props: ['show'], emits: ['confirm'], template: '<button v-if="show" data-testid="confirm" @click="$emit(\'confirm\')" />' },
        Select: true,
        Icon: true
      }
    }
  })
}

describe('UserRequestCaptureModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.getRequestCaptureStatus.mockResolvedValue(off)
    api.listRequestCaptures.mockResolvedValue({ items: [row], total: 1 })
  })

  it('turns recording on for the chosen days and off again', async () => {
    api.updateRequestCapture.mockResolvedValueOnce(on).mockResolvedValueOnce(off)
    const wrapper = mountModal()
    await flushPromises()
    expect(wrapper.find('[data-testid="request-capture-status"]').text()).toContain('statusOff')
    expect(wrapper.find('[data-testid="request-capture-stop"]').exists()).toBe(false)

    await wrapper.find('[data-testid="request-capture-start"]').trigger('click')
    await flushPromises()
    expect(api.updateRequestCapture).toHaveBeenLastCalledWith(7, 7)
    expect(wrapper.find('[data-testid="request-capture-status"]').text()).toContain('statusOn')

    await wrapper.find('[data-testid="request-capture-stop"]').trigger('click')
    await flushPromises()
    expect(api.updateRequestCapture).toHaveBeenLastCalledWith(7, 0)
    expect(wrapper.find('[data-testid="request-capture-status"]').text()).toContain('statusOff')
  })

  it('shows the request fields in order and copies the original body', async () => {
    const body = '{"instructions":"x","prompt_cache_key":"k1"}'
    api.getRequestCapture.mockResolvedValue({
      ...row,
      headers: JSON.stringify([{ name: 'User-Agent', value: 'client/1.0' }]),
      snapshot: JSON.stringify({
        fields: [
          { name: 'instructions', type: 'string', bytes: 9000 },
          { name: 'prompt_cache_key', type: 'string', bytes: 4, value: 'k1' },
          { name: 'input', type: 'array', bytes: 900, count: 2, items: [{ role: 'developer', bytes: 800 }, { type: 'reasoning', bytes: 90 }] }
        ],
        summary: { format: 'json' },
        truncated: false,
        body
      })
    })
    const wrapper = mountModal()
    await flushPromises()
    await wrapper.find('[data-testid="request-capture-row"]').trigger('click')
    await flushPromises()

    expect(api.getRequestCapture).toHaveBeenCalledWith(7, 3)
    const fields = wrapper.findAll('[data-testid="request-capture-field"]').map(f => f.text())
    expect(fields).toHaveLength(3)
    expect(fields[0]).toContain('instructions')
    expect(fields[1]).toContain('"k1"')
    expect(fields[2]).toContain('1. developer')
    expect(fields[2]).toContain('2. reasoning')
    expect(wrapper.text()).toContain('client/1.0')

    await wrapper.find('[data-testid="request-capture-copy"]').trigger('click')
    expect(copyToClipboard.mock.calls[0][0]).toBe(body)

    await wrapper.find('[data-testid="request-capture-back"]').trigger('click')
    expect(wrapper.find('[data-testid="request-capture-row"]').exists()).toBe(true)
  })

  it('clears records only after confirmation and shows load errors', async () => {
    api.clearRequestCaptures.mockResolvedValue({ deleted: 1 })
    const wrapper = mountModal()
    await flushPromises()
    await wrapper.find('[data-testid="request-capture-clear"]').trigger('click')
    expect(api.clearRequestCaptures).not.toHaveBeenCalled()
    api.listRequestCaptures.mockRejectedValue(new Error('boom'))
    await wrapper.find('[data-testid="confirm"]').trigger('click')
    await flushPromises()
    expect(api.clearRequestCaptures).toHaveBeenCalledWith(7)
    expect(wrapper.find('[data-testid="request-capture-error"]').exists()).toBe(true)
  })
})
