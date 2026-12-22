import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import GroupOptionItem from '@/components/common/GroupOptionItem.vue'
import KeyGroupMenu from '../KeyGroupMenu.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ cachedPublicSettings: null }) }))

const group = (id: number, name: string, platform: string, extra = {}) => ({
  id, name, platform, description: null, rate_multiplier: 1, is_exclusive: false, ...extra
})
const groups = [
  group(1, 'Claude A', 'anthropic'),
  group(2, 'GPT A', 'openai', { description: '官key 直连\n\n' }),
  group(4, 'DeepSeek', 'deepseek', { description: '官key' }),
  group(5, 'Kimi', 'kimi'),
  // Sorted after other vendors on purpose: it must still land under OpenAI.
  group(3, 'GPT B', 'openai', { rate_multiplier: 0.25, is_exclusive: true })
] as any

const mountMenu = (props = {}) => mount(KeyGroupMenu, {
  props: { groups, ...props },
  global: { stubs: { Icon: true, PlatformIcon: { props: ['platform'], template: '<i :data-icon="platform" />' } } }
})
type Wrapper = ReturnType<typeof mountMenu>
const ids = (wrapper: Wrapper) => wrapper.findAll('[data-group]').map((item) => item.attributes('data-group'))
const vendors = (wrapper: Wrapper) => wrapper.findAll('[data-vendor]').map((item) => item.attributes('data-vendor'))

describe('KeyGroupMenu', () => {
  it('lists only vendors that have groups, in the order the groups are sorted', () => {
    const wrapper = mountMenu()
    expect(vendors(wrapper)).toEqual(['anthropic', 'openai', 'deepseek', 'kimi'])
  })

  it('opens on the vendor of the current group and lists only that vendor', () => {
    const wrapper = mountMenu({ currentGroupId: 3, currentPlatform: 'openai' })
    expect(wrapper.get('[data-vendor="openai"]').attributes('aria-selected')).toBe('true')
    expect(ids(wrapper)).toEqual(['2', '3'])
    expect(wrapper.get('[aria-current]').attributes('data-group')).toBe('3')
  })

  it('falls back to the first vendor when the current one has no selectable group', () => {
    expect(ids(mountMenu())).toEqual(['1'])
    expect(ids(mountMenu({ currentGroupId: 9, currentPlatform: 'gemini' }))).toEqual(['1'])
  })

  it('switches vendor on click', async () => {
    const wrapper = mountMenu({ currentGroupId: 1, currentPlatform: 'anthropic' })
    await wrapper.get('[data-vendor="kimi"]').trigger('click')
    expect(ids(wrapper)).toEqual(['5'])
    expect(wrapper.get('[data-vendor="kimi"]').attributes('aria-selected')).toBe('true')
  })

  it('searches names and descriptions across every vendor', async () => {
    const wrapper = mountMenu({ currentGroupId: 1, currentPlatform: 'anthropic', allowNone: true })
    await wrapper.get('input').setValue(' 官KEY ')
    expect(ids(wrapper)).toEqual(['2', '4'])
    expect(wrapper.findAll('[role="tab"][aria-selected="true"]')).toHaveLength(0)

    await wrapper.get('input').setValue('nothing')
    expect(wrapper.text()).toContain('keys.noGroupFound')

    // Picking a vendor leaves search mode.
    await wrapper.get('[data-vendor="openai"]').trigger('click')
    expect(wrapper.get<HTMLInputElement>('input').element.value).toBe('')
    expect(ids(wrapper)).toEqual(['none', '2', '3'])
  })

  it('emits the picked group, and null only through the opt-in none row', async () => {
    const wrapper = mountMenu({ currentGroupId: 1, currentPlatform: 'anthropic', allowNone: true })
    await wrapper.get('[data-group="1"]').trigger('click')
    await wrapper.get('[data-group="none"]').trigger('click')
    expect(wrapper.emitted('select')).toEqual([[1], [null]])
    expect(mountMenu().find('[data-group="none"]').exists()).toBe(false)
  })

  it('renders rows with the shared group option, including the user-specific rate', () => {
    const wrapper = mountMenu({ currentGroupId: 3, currentPlatform: 'openai', userRates: { 3: 0.2 } })
    const [first, second] = wrapper.findAllComponents(GroupOptionItem)
    expect(first.props()).toMatchObject({ name: 'GPT A', platform: 'openai', userRateMultiplier: null, selected: false })
    expect(first.props('description')).toBe('官key 直连')
    expect(second.props()).toMatchObject({ rateMultiplier: 0.25, userRateMultiplier: 0.2, selected: true })
  })

  it('shows the empty state without a vendor rail when nothing is selectable', () => {
    const wrapper = mountMenu({ groups: [] })
    expect(wrapper.find('[role="tablist"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('common.noGroupsAvailable')
  })
})
