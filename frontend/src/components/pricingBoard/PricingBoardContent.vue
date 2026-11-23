<template>
  <div ref="rootRef" class="pb" :class="{ embedded }" :style="{ '--pb-bar-h': `${stickyOffset}px` }" data-testid="pricing-board">
    <!-- 印章的毛边滤镜（PricingBoardStamp 通过 url(#pb-rough) 引用） -->
    <svg class="pb-defs" width="0" height="0" aria-hidden="true" focusable="false">
      <filter id="pb-rough" x="-5%" y="-5%" width="110%" height="110%">
        <feTurbulence type="fractalNoise" baseFrequency="0.9" numOctaves="2" seed="7" result="noise" />
        <feDisplacementMap in="SourceGraphic" in2="noise" scale="2.2" xChannelSelector="R" yChannelSelector="G" />
      </filter>
    </svg>

    <slot name="mast"></slot>

    <div v-if="loading" class="pb-state">
      <span class="pb-spinner" aria-hidden="true"></span>
      {{ t('pricingBoard.loading') }}
    </div>
    <div v-else-if="error" class="pb-state error" role="alert">{{ t('pricingBoard.loadFailed') }}</div>
    <div v-else-if="board.groups.length === 0" class="pb-state">{{ t('pricingBoard.empty') }}</div>

    <template v-else>
      <PricingBoardCover :board="board" />

      <div class="pb-ticker" aria-hidden="true">
        <div class="pb-ticker-track">
          <template v-for="pass in 2" :key="pass">
            <span v-for="item in tickerItems" :key="`${pass}-${item.key}`">
              {{ item.before }} <b>{{ item.value }}</b> {{ item.after }}
            </span>
          </template>
        </div>
      </div>

      <div ref="barRef" class="pb-bar">
        <div class="pb-wrap pb-bar-in">
          <div class="pb-tabs" role="group" :aria-label="t('pricingBoard.filters.vendorLabel')">
            <button class="pb-tab" type="button" :aria-pressed="vendor === 'all'" @click="vendor = 'all'">
              {{ t('pricingBoard.filters.all') }}<i>{{ board.groups.length }}</i>
            </button>
            <button
              v-for="item in vendorTabs"
              :key="item.id"
              class="pb-tab"
              type="button"
              :aria-pressed="vendor === item.id"
              @click="vendor = item.id"
            >
              <PricingBoardVendorIcon :vendor="item.id" size="15px" />{{ item.label }}<i>{{ item.count }}</i>
            </button>
          </div>
          <div class="pb-tools">
            <label class="pb-search">
              <input
                id="pb-search"
                v-model="search"
                type="search"
                autocomplete="off"
                :placeholder="t('pricingBoard.filters.searchPlaceholder')"
                :aria-label="t('pricingBoard.filters.searchLabel')"
              />
            </label>
            <div class="pb-seg" role="group" :aria-label="t('pricingBoard.filters.viewLabel')">
              <button type="button" :aria-pressed="view === 'group'" @click="view = 'group'">
                {{ t('pricingBoard.filters.byGroup') }}
              </button>
              <button type="button" :aria-pressed="view === 'model'" @click="view = 'model'">
                {{ t('pricingBoard.filters.byModel') }}
              </button>
            </div>
            <div class="pb-seg" role="group" :aria-label="t('pricingBoard.filters.unitLabel')">
              <button type="button" :aria-pressed="unit === 'credit'" :title="t('pricingBoard.filters.unitCreditTitle')" @click="unit = 'credit'">
                {{ t('pricingBoard.filters.unitCredit') }}
              </button>
              <button type="button" :aria-pressed="unit === 'cny'" :title="t('pricingBoard.filters.unitCnyTitle', { credit })" @click="unit = 'cny'">
                {{ t('pricingBoard.filters.unitCny') }}
              </button>
            </div>
          </div>
        </div>
      </div>

      <main class="pb-wrap pb-main">
        <p v-if="!isAuthenticated" class="pb-hint">{{ t('pricingBoard.anonymousHint') }}</p>

        <!-- 按分组 -->
        <template v-if="view === 'group'">
          <section v-for="section in groupSections" :key="section.id" class="pb-route">
            <header class="pb-route-head">
              <h2><PricingBoardVendorIcon :vendor="section.id" size="0.6em" />{{ section.label }}</h2>
              <p class="pb-route-meta">
                {{
                  section.usd
                    ? t('pricingBoard.route.metaUsd', { n: section.groups.length, credit, fx: fxText })
                    : t('pricingBoard.route.metaCny', { n: section.groups.length, credit })
                }}
              </p>
              <div v-if="section.best" class="pb-route-best">
                <small>{{ t('pricingBoard.route.best') }}</small>
                <b>{{ section.best.value }}</b>
                <span>{{ section.best.unit }}</span>
              </div>
              <!-- 分组快捷入口：点一下滚到对应的分组卡 -->
              <nav v-if="section.groups.length > 1" class="pb-jump" :aria-label="t('pricingBoard.route.jumpLabel', { vendor: section.label })">
                <button v-for="group in section.groups" :key="group.id" type="button" @click="jumpToGroup(group.id)">
                  {{ group.name }}<i>{{ jumpFigure(group) }}</i>
                </button>
              </nav>
            </header>
            <div class="pb-fares">
              <PricingBoardFare
                v-for="group in section.groups"
                :key="group.id"
                :group="group"
                :unit="unit"
                :credit-per-cny="board.creditPerCny"
                :query="query"
                :flash="flashedGroup === group.id"
              />
            </div>
          </section>
        </template>

        <!-- 按模型比价 -->
        <template v-else>
          <section v-for="section in modelSections" :key="section.id" class="pb-route">
            <header class="pb-route-head">
              <h2><PricingBoardVendorIcon :vendor="section.id" size="0.6em" />{{ section.label }}</h2>
              <p class="pb-route-meta">{{ t('pricingBoard.route.metaModels', { n: section.entries.length, sym: unitSymbol(unit) }) }}</p>
            </header>
            <div class="pb-mlist">
              <PricingBoardCompare v-for="entry in section.entries" :key="entry.name" :entry="entry" :unit="unit" />
            </div>
          </section>
        </template>

        <p v-if="nothingShown" class="pb-empty">{{ t('pricingBoard.noSearchResult') }}</p>
      </main>

      <section class="pb-notes">
        <div class="pb-wrap">
          <div v-if="descriptionHtml" class="pb-description" v-html="descriptionHtml"></div>
          <div class="pb-notes-in">
            <article>
              <h4>{{ t('pricingBoard.notes.howTitle') }}</h4>
              <p>
                {{ t('pricingBoard.notes.howBody', { credit }) }}
                <template v-if="board.feeRate > 0">{{ t('pricingBoard.notes.fee', { fee: formatRate(board.feeRate) }) }}</template>
              </p>
            </article>
            <article>
              <h4>{{ t('pricingBoard.notes.mathTitle') }}</h4>
              <p>{{ t('pricingBoard.notes.mathBody', { fx: fxText }) }}</p>
            </article>
            <article>
              <h4>{{ t('pricingBoard.notes.caveatTitle') }}</h4>
              <p>{{ t('pricingBoard.notes.caveatBody') }}</p>
            </article>
          </div>
        </div>
      </section>

      <slot name="footer"></slot>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import PricingBoardCover from './PricingBoardCover.vue'
import PricingBoardFare from './PricingBoardFare.vue'
import PricingBoardCompare from './PricingBoardCompare.vue'
import PricingBoardVendorIcon from './PricingBoardVendorIcon.vue'
import { usePricingBoardText } from './usePricingBoardText'
import type { PricingBoardResponse } from '@/api/pricingBoard'
import { useAuthStore } from '@/stores/auth'
import {
  buildBoard,
  buildModelIndex,
  formatRate,
  unitSymbol,
  vendorName,
  type BoardGroupView,
  type BoardUnit,
  type BoardVendorId
} from '@/utils/pricingBoard'

const props = defineProps<{
  response: PricingBoardResponse | null
  loading: boolean
  error?: boolean
  /** 后台内嵌形态（AppLayout 内）：筛选栏不吸顶。 */
  embedded?: boolean
}>()

const { t } = useI18n()
const { figure } = usePricingBoardText()
const authStore = useAuthStore()
const isAuthenticated = computed(() => authStore.isAuthenticated)

const board = computed(() => buildBoard(props.response))
const credit = computed(() => formatRate(board.value.creditPerCny))
const fxText = computed(() => formatRate(board.value.fx))

const vendor = ref<BoardVendorId | 'all'>('all')
const search = ref('')
const view = ref<'group' | 'model'>('group')
/** 默认按 $ 额度展示（与余额、用量明细同口径）；可切到折合人民币实付。 */
const unit = ref<BoardUnit>('credit')
const query = computed(() => search.value.trim().toLowerCase())

function vendorLabel(id: BoardVendorId): string {
  return id === 'other' ? t('pricingBoard.filters.other') : vendorName(id)
}

const vendorTabs = computed(() =>
  board.value.vendors.map((id) => ({
    id,
    label: vendorLabel(id),
    count: board.value.groups.filter((g) => g.vendor === id).length
  }))
)

function matchesQuery(name: string): boolean {
  return name.toLowerCase().includes(query.value)
}

function groupMatches(group: BoardGroupView): boolean {
  if (query.value === '') return true
  return (
    group.models.some((m) => matchesQuery(m.name) || m.aliases.some(matchesQuery)) ||
    group.mediaModels.some(matchesQuery)
  )
}

const activeVendors = computed(() =>
  board.value.vendors.filter((id) => vendor.value === 'all' || vendor.value === id)
)

const groupSections = computed(() =>
  activeVendors.value
    .map((id) => {
      const all = board.value.groups.filter((g) => g.vendor === id)
      const ratios = all.map((g) => g.ratio).filter((r): r is number => r !== null)
      return {
        id,
        label: vendorLabel(id),
        usd: all.some((g) => g.currency === 'USD'),
        best: ratios.length > 0 ? figure(Math.min(...ratios)) : null,
        groups: all.filter(groupMatches)
      }
    })
    .filter((section) => section.groups.length > 0)
)

const modelIndex = computed(() => buildModelIndex(board.value.groups))

const modelSections = computed(() =>
  activeVendors.value
    .map((id) => ({
      id,
      label: vendorLabel(id),
      entries: modelIndex.value.filter((entry) => entry.vendor === id && (query.value === '' || matchesQuery(entry.name)))
    }))
    .filter((section) => section.entries.length > 0)
)

const nothingShown = computed(() =>
  view.value === 'group' ? groupSections.value.length === 0 : modelSections.value.length === 0
)

/* ---------- 分区标题下的分组快捷入口 ---------- */

/** 后台内嵌形态下，页面顶部是后台布局自己的吸顶栏（h-16 + 1px 边线）。 */
const EMBEDDED_HEADER_HEIGHT = 65
/** 跳转后目标卡片保持高亮的时长，与 pb-flash 动画一致。 */
const FLASH_MS = 1600

const rootRef = ref<HTMLElement | null>(null)
const barRef = ref<HTMLElement | null>(null)
const barHeight = ref(0)
/** 滚动定位时要让出的吸顶高度：独立形态是筛选栏，内嵌形态是后台顶栏。 */
const stickyOffset = computed(() => (props.embedded ? EMBEDDED_HEADER_HEIGHT : barHeight.value))

let barObserver: ResizeObserver | null = null
watch(
  barRef,
  (bar) => {
    barObserver?.disconnect()
    barObserver = null
    if (!bar || typeof ResizeObserver === 'undefined') return
    barObserver = new ResizeObserver(() => {
      barHeight.value = Math.round(bar.getBoundingClientRect().height)
    })
    barObserver.observe(bar)
  },
  { flush: 'post' }
)

/** 入口上的角标：有折扣写折扣，否则写倍率。 */
function jumpFigure(group: BoardGroupView): string {
  const fig = figure(group.ratio)
  return fig ? `${fig.value} ${fig.unit}` : `×${formatRate(group.rate)}`
}

const flashedGroup = ref<number | null>(null)
let flashTimer: ReturnType<typeof setTimeout> | null = null

function jumpToGroup(id: number) {
  const card = rootRef.value?.querySelector<HTMLElement>(`[data-group-id="${id}"]`)
  if (!card) return
  const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches === true
  card.scrollIntoView?.({ behavior: reduced ? 'auto' : 'smooth', block: 'start' })
  if (flashTimer) clearTimeout(flashTimer)
  flashedGroup.value = id
  flashTimer = setTimeout(() => {
    flashedGroup.value = null
    flashTimer = null
  }, FLASH_MS)
}

onBeforeUnmount(() => {
  barObserver?.disconnect()
  if (flashTimer) clearTimeout(flashTimer)
})

/** 跑马灯：各家族最低折扣 + 充值口径 + 在售分组数。 */
const tickerItems = computed(() => {
  const items: { key: string; before: string; value: string; after: string }[] = []
  for (const id of board.value.vendors) {
    const ratios = board.value.groups
      .filter((g) => g.vendor === id)
      .map((g) => g.ratio)
      .filter((r): r is number => r !== null)
    const fig = ratios.length > 0 ? figure(Math.min(...ratios)) : null
    if (fig) {
      items.push({ key: id, before: t('pricingBoard.ticker.lowest', { vendor: vendorLabel(id) }), value: fig.value, after: fig.unit })
    }
  }
  items.push({
    key: 'topup',
    before: t('pricingBoard.ticker.topupBefore'),
    value: `$${credit.value}`,
    after: t('pricingBoard.ticker.topupAfter')
  })
  items.push({
    key: 'groups',
    before: t('pricingBoard.ticker.groupsBefore'),
    value: String(board.value.groups.length),
    after: t('pricingBoard.ticker.groupsAfter')
  })
  return items
})

const descriptionHtml = computed(() => {
  const md = props.response?.description?.trim()
  if (!md) return ''
  return DOMPurify.sanitize(marked.parse(md) as string)
})
</script>

<style scoped>
/* 版面：印刷「票价牌」。墨线分隔的通栏色带；每个模型家族一个分区，
   分区内是一叠票据形的分组卡（票根放身份与折扣印章，票面放价格行）。 */
.pb {
  --pb-paper: #f3efe5;
  --pb-card: #faf7ef;
  --pb-ink: #171714;
  --pb-muted: #666159;
  --pb-line: rgba(23, 23, 20, 0.16);
  --pb-blue: #1d48d8;
  --pb-blue-ink: #1d48d8;
  --pb-red: #d8442f;
  --pb-red-ink: #c8391f;
  --pb-yellow: #e6c84b;
  --pb-mark: rgba(230, 200, 75, 0.38);
  --pb-shadow: #171714;
  --pb-band: #171714;
  --pb-band-ink: #f3efe5;
  --pb-gutter: 16px;
  --pb-sticky-top: 0px;
  position: relative;
  min-height: 100%;
  overflow-x: clip;
  background: var(--pb-paper);
  color: var(--pb-ink);
  font-family: var(--bird-font-body);
  font-size: 15px;
  font-synthesis: none;
  line-height: 1.5;
}

/* 祖先选择器直接写 .dark：scoped 下 :global(.dark) .pb 会被编译成裸的 .dark，变量落到 html 上而不生效。 */
.dark .pb {
  --pb-paper: #171817;
  --pb-card: #1f201e;
  --pb-ink: #f1eee5;
  --pb-muted: #aaa59c;
  --pb-line: rgba(241, 238, 229, 0.17);
  --pb-blue-ink: #92a8ff;
  --pb-red-ink: #f2715c;
  --pb-mark: rgba(230, 200, 75, 0.17);
  --pb-shadow: #e6c84b;
  --pb-band: #0c0d0c;
  --pb-band-ink: #f1eee5;
}

@media (min-width: 900px) {
  .pb {
    --pb-gutter: 36px;
  }
}

/* 纸面扫描线纹理（与首页一致） */
.pb::after {
  position: absolute;
  z-index: 30;
  background: repeating-linear-gradient(0deg, transparent 0 3px, rgba(23, 23, 20, 0.035) 4px);
  content: '';
  inset: 0;
  mix-blend-mode: multiply;
  opacity: 0.12;
  pointer-events: none;
}

.dark .pb::after {
  mix-blend-mode: screen;
}

.pb-defs {
  position: absolute;
}

.pb :deep(*),
.pb :deep(*::before),
.pb :deep(*::after) {
  box-sizing: border-box;
}

.pb :deep(:focus-visible) {
  outline: 3px solid var(--pb-yellow);
  outline-offset: 2px;
}

.pb-wrap {
  width: 100%;
  max-width: 1380px;
  margin-inline: auto;
  padding-inline: var(--pb-gutter);
}

.pb-state {
  display: flex;
  min-height: 320px;
  align-items: center;
  justify-content: center;
  padding: 40px var(--pb-gutter);
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 13px;
  gap: 12px;
  letter-spacing: 0.06em;
}

.pb-state.error {
  color: var(--pb-red-ink);
}

.pb-spinner {
  width: 18px;
  height: 18px;
  border: 2px solid var(--pb-line);
  border-top-color: var(--pb-ink);
  border-radius: 50%;
  animation: pb-spin 0.8s linear infinite;
}

@keyframes pb-spin {
  to {
    transform: rotate(360deg);
  }
}

/* ---------- 跑马灯 ---------- */
.pb-ticker {
  overflow: hidden;
  border-bottom: 1px solid var(--pb-ink);
  background: var(--pb-band);
  color: var(--pb-band-ink);
}

.pb-ticker-track {
  display: flex;
  width: max-content;
  animation: pb-ticker 46s linear infinite;
}

.pb-ticker:hover .pb-ticker-track {
  animation-play-state: paused;
}

.pb-ticker span {
  display: inline-flex;
  align-items: baseline;
  padding: 11px 26px;
  font-family: var(--bird-font-mono);
  font-size: 12.5px;
  font-weight: 600;
  gap: 8px;
  letter-spacing: 0.1em;
  line-height: 1;
  white-space: nowrap;
}

.pb-ticker span b {
  color: var(--pb-yellow);
  font-family: var(--bird-font-headline);
  font-size: 20px;
  font-weight: 400;
  letter-spacing: 0;
  line-height: 1;
}

.pb-ticker span::after {
  margin-left: 44px;
  color: var(--pb-red);
  content: '/';
}

@keyframes pb-ticker {
  to {
    transform: translateX(-50%);
  }
}

/* ---------- 筛选栏 ---------- */
.pb-bar {
  position: sticky;
  z-index: 20;
  top: var(--pb-sticky-top);
  border-bottom: 1px solid var(--pb-ink);
  background: var(--pb-paper);
}

.pb.embedded .pb-bar {
  position: static;
}

.pb-bar-in {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  padding-block: 10px;
  gap: 10px 18px;
}

.pb-tabs {
  display: flex;
  min-width: 0;
  padding: 2px;
  gap: 6px;
  overflow-x: auto;
  scrollbar-width: none;
}

.pb-tabs::-webkit-scrollbar {
  display: none;
}

.pb-tab {
  display: inline-flex;
  align-items: baseline;
  padding: 7px 12px;
  border: 1px solid var(--pb-line);
  background: transparent;
  color: inherit;
  cursor: pointer;
  font-size: 14px;
  font-weight: 560;
  gap: 6px;
  transition:
    border-color 0.14s ease,
    background 0.14s ease,
    color 0.14s ease;
  white-space: nowrap;
}

.pb-tab i {
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-style: normal;
  font-weight: 600;
  line-height: 1;
}

.pb-tab :deep(.pb-vicon) {
  align-self: center;
}

/* 选中态是墨底：图标统一跟随文字颜色，避免品牌色压在深底上发灰。 */
.pb-tab[aria-pressed='true'] :deep(.pb-vicon path) {
  fill: currentColor;
}

.pb-tab:hover {
  border-color: var(--pb-ink);
}

.pb-tab[aria-pressed='true'] {
  border-color: var(--pb-ink);
  background: var(--pb-ink);
  color: var(--pb-paper);
}

.pb-tab[aria-pressed='true'] i {
  color: var(--pb-yellow);
}

.pb-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  margin-left: auto;
  gap: 10px;
}

.pb-search input {
  width: 220px;
  max-width: 100%;
  height: 36px;
  padding: 0 12px;
  border: 1px solid var(--pb-ink);
  border-radius: 0;
  background: var(--pb-card);
  color: var(--pb-ink);
  font: inherit;
  font-size: 14px;
}

.pb-search input::placeholder {
  color: var(--pb-muted);
}

.pb-seg {
  display: inline-flex;
  border: 1px solid var(--pb-ink);
}

.pb-seg button {
  height: 34px;
  padding: 0 12px;
  border: 0;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font-size: 13px;
  font-weight: 560;
  white-space: nowrap;
}

.pb-seg button + button {
  border-left: 1px solid var(--pb-ink);
}

.pb-seg button[aria-pressed='true'] {
  background: var(--pb-ink);
  color: var(--pb-paper);
}

/* ---------- 分区 ---------- */
.pb-main {
  padding-bottom: 64px;
}

.pb-hint {
  margin: 18px 0 -22px;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  letter-spacing: 0.04em;
}

.pb-route-head {
  display: grid;
  align-items: end;
  padding: 46px 0 14px;
  border-bottom: 1px solid var(--pb-ink);
  gap: 6px 24px;
  grid-template-columns: minmax(0, 1fr) auto;
}

.pb-route-head h2 {
  display: flex;
  align-items: center;
  margin: 0;
  font-family: var(--bird-font-display);
  font-size: clamp(40px, 5vw, 64px);
  font-weight: 500;
  gap: 0.2em;
  letter-spacing: -0.025em;
  line-height: 0.95;
}

.pb-route-meta {
  margin: 0;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-weight: 500;
  grid-column: 1;
  letter-spacing: 0.06em;
  line-height: 1.5;
}

.pb-route-best {
  display: flex;
  align-items: baseline;
  color: var(--pb-red-ink);
  gap: 6px;
  grid-column: 2;
  grid-row: 1 / span 2;
  white-space: nowrap;
}

.pb-route-best small {
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 650;
  letter-spacing: 0.14em;
  line-height: 1;
  text-transform: uppercase;
}

.pb-route-best b {
  font-family: var(--bird-font-headline);
  font-size: clamp(38px, 4.4vw, 58px);
  font-weight: 400;
  line-height: 0.9;
}

.pb-route-best span {
  font-family: var(--bird-font-headline);
  font-size: 24px;
  font-weight: 400;
  line-height: 1;
}

/* 分组快捷入口：一排小票签，点击滚到对应分组卡 */
.pb-jump {
  display: flex;
  flex-wrap: wrap;
  margin-top: 10px;
  gap: 8px;
  grid-column: 1 / -1;
}

.pb-jump button {
  display: inline-flex;
  align-items: baseline;
  padding: 6px 10px;
  border: 1px solid var(--pb-line);
  background: var(--pb-card);
  color: inherit;
  cursor: pointer;
  font-size: 13px;
  font-weight: 560;
  gap: 7px;
  line-height: 1.2;
  transition:
    border-color 0.14s ease,
    box-shadow 0.14s ease,
    transform 0.14s ease;
  white-space: nowrap;
}

.pb-jump button i {
  color: var(--pb-red-ink);
  font-family: var(--bird-font-mono);
  font-size: 11px;
  font-style: normal;
  font-weight: 650;
  letter-spacing: 0.02em;
}

.pb-jump button::after {
  color: var(--pb-muted);
  content: '↓';
  font-family: var(--bird-font-mono);
  font-size: 11px;
}

.pb-jump button:hover {
  border-color: var(--pb-ink);
  box-shadow: 3px 3px 0 var(--pb-shadow);
  transform: translate(-2px, -2px);
}

.pb-fares {
  display: grid;
  padding-top: 22px;
  gap: 20px;
}

.pb-mlist {
  display: grid;
  padding-top: 22px;
  gap: 10px;
}

.pb-empty {
  margin: 40px 0;
  padding: 36px 20px;
  border: 1px dashed var(--pb-ink);
  color: var(--pb-muted);
  text-align: center;
}

/* ---------- 说明 ---------- */
.pb-notes {
  border-top: 1px solid var(--pb-ink);
}

.pb-description {
  padding: 26px 0;
  border-bottom: 1px solid var(--pb-line);
  font-size: 14px;
  line-height: 1.75;
  overflow-wrap: anywhere;
}

.pb-description :deep(h1),
.pb-description :deep(h2),
.pb-description :deep(h3) {
  margin: 14px 0 8px;
  font-size: 16px;
  font-weight: 680;
}

.pb-description :deep(p) {
  margin: 0 0 8px;
}

.pb-description :deep(a) {
  color: var(--pb-blue-ink);
  text-decoration: underline;
  text-underline-offset: 3px;
}

.pb-description :deep(ul),
.pb-description :deep(ol) {
  margin: 0 0 8px;
  padding-left: 20px;
}

.pb-description :deep(ul) {
  list-style: disc;
}

.pb-description :deep(ol) {
  list-style: decimal;
}

.pb-description :deep(code) {
  padding: 1px 5px;
  border: 1px solid var(--pb-line);
  font-family: var(--bird-font-mono);
  font-size: 12.5px;
}

.pb-notes-in {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.pb-notes article {
  padding: 28px 28px 32px 0;
}

.pb-notes article + article {
  padding-left: 28px;
  border-left: 1px solid var(--pb-line);
}

.pb-notes h4 {
  margin: 0 0 10px;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 650;
  letter-spacing: 0.14em;
  line-height: 1.4;
  text-transform: uppercase;
}

.pb-notes p {
  margin: 0;
  font-size: 14px;
  line-height: 1.75;
}

@media (max-width: 700px) {
  .pb-tools {
    width: 100%;
    margin-left: 0;
  }

  .pb-search {
    flex: 1 1 160px;
  }

  .pb-search input {
    width: 100%;
  }

  /* 手机上入口排成一行横向滑动，不占多行 */
  .pb-jump {
    flex-wrap: nowrap;
    margin-inline: calc(var(--pb-gutter) * -1);
    padding: 3px var(--pb-gutter);
    overflow-x: auto;
    scrollbar-width: none;
  }

  .pb-jump::-webkit-scrollbar {
    display: none;
  }

  .pb-notes-in {
    grid-template-columns: minmax(0, 1fr);
  }

  .pb-notes article,
  .pb-notes article + article {
    padding: 22px 0;
    border-left: 0;
  }

  .pb-notes article + article {
    border-top: 1px solid var(--pb-line);
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-ticker-track,
  .pb-spinner {
    animation: none;
  }

  .pb-jump button {
    transition: none;
  }
}
</style>
