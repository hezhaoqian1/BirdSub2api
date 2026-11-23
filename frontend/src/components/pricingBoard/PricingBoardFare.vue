<template>
  <article ref="rootRef" class="pb-fare" :class="{ in: inView, flash }" :data-group-id="group.id">
    <!-- 票根：分组身份 + 折扣印章 -->
    <div class="pb-stub">
      <div class="pb-stub-top">
        <span class="pb-tag"><PricingBoardVendorIcon :vendor="group.vendor" size="12px" />{{ vendorLabel }}</span>
        <span class="pb-rate">
          <s v-if="group.hasUserRate">×{{ formatRate(group.baseRate) }}</s>
          {{ t('pricingBoard.group.rate', { rate: formatRate(group.rate) }) }}
          <template v-if="group.models.length > 0"> · {{ t('pricingBoard.group.modelCount', { n: group.models.length }) }}</template>
        </span>
      </div>
      <h3>{{ group.name }}</h3>
      <div v-if="group.hasUserRate || group.isExclusive || group.isSubscription" class="pb-badges">
        <span v-if="group.hasUserRate" class="pb-badge hot">{{ t('pricingBoard.group.userRate') }}</span>
        <span v-if="group.isExclusive" class="pb-badge">{{ t('pricingBoard.group.exclusive') }}</span>
        <span v-if="group.isSubscription" class="pb-badge">{{ t('pricingBoard.group.subscription') }}</span>
      </div>
      <p v-if="group.description" class="pb-desc" :title="group.description">{{ group.description }}</p>
      <p v-if="group.peak" class="pb-peak">
        {{ t('pricingBoard.group.peak', { start: group.peak.start, end: group.peak.end, mult: formatRate(group.peak.multiplier) }) }}
      </p>
      <div class="pb-stamp-slot">
        <PricingBoardStamp v-bind="stamp" />
      </div>
    </div>

    <!-- 票面：价格行 -->
    <div class="pb-lines">
      <dl v-if="group.image" class="pb-shots">
        <div v-for="shot in shots" :key="shot.label">
          <dt>{{ t('pricingBoard.image.resolution', { size: shot.label }) }}</dt>
          <dd>{{ symbol }}{{ ours(shot.price) }} <small>{{ t('pricingBoard.image.perImage') }}</small></dd>
        </div>
      </dl>

      <table v-if="group.models.length > 0">
        <thead>
          <tr>
            <th scope="col">{{ t('pricingBoard.table.model') }}</th>
            <th scope="col">{{ t('pricingBoard.table.input') }}</th>
            <th scope="col">{{ t('pricingBoard.table.output') }}</th>
            <th scope="col">{{ t('pricingBoard.table.cacheRead') }} <small>{{ t('pricingBoard.table.unit', { sym: symbol }) }}</small></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(m, index) in visibleModels" :key="m.name" :style="{ '--pb-i': index }">
            <th scope="row">
              <div class="pb-mname">
                <code>{{ m.name }}</code>
                <span v-if="ownFigure(m)" class="pb-chip hot" :title="t('pricingBoard.chips.ownDiscountTitle')">
                  {{ ownFigure(m)?.value }} {{ ownFigure(m)?.unit }}
                </span>
                <span v-if="m.peak" class="pb-chip hot" :title="peakTitle(m)">
                  {{ t('pricingBoard.chips.peak', { mult: formatRate(peakMultiplier(m)) }) }}
                </span>
                <span v-if="m.longContext.length > 0" class="pb-chip" :title="tierTitle(m)">
                  {{ t('pricingBoard.chips.longContext') }}
                </span>
                <span v-if="m.aliases.length > 0" class="pb-chip" :title="m.aliases.join(' · ')">
                  {{ t('pricingBoard.chips.aliases', { n: m.aliases.length }) }}
                </span>
                <button
                  class="pb-copy"
                  type="button"
                  :aria-label="t('pricingBoard.copyModel', { model: m.name })"
                  @click="copyToClipboard(m.name)"
                >
                  {{ t('pricingBoard.copy') }}
                </button>
              </div>
            </th>
            <td v-for="col in columns" :key="col.key" class="pb-px" :data-l="col.label">
              <template v-if="m[col.key]">
                <b><small>{{ symbol }}</small>{{ ours(m[col.key]?.credit) }}</b>
                <s v-if="m[col.key]?.official != null">{{ formatOfficial(m[col.key], m.currency, unit) }}</s>
              </template>
              <span v-else class="pb-na">—</span>
            </td>
          </tr>
        </tbody>
      </table>

      <p v-if="shownMedia.length > 0" class="pb-media">
        <span>{{ t(group.image ? 'pricingBoard.image.models' : 'pricingBoard.image.otherModels') }}</span>
        <code v-for="name in shownMedia" :key="name">{{ name }}</code>
      </p>

      <button v-if="hiddenCount > 0 && !searching" class="pb-more" type="button" :aria-expanded="expanded" @click="expanded = !expanded">
        {{ expanded ? t('pricingBoard.table.collapse') : t('pricingBoard.table.expand', { n: hiddenCount }) }}
      </button>
    </div>
  </article>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import PricingBoardStamp from './PricingBoardStamp.vue'
import PricingBoardVendorIcon from './PricingBoardVendorIcon.vue'
import { usePricingBoardText } from './usePricingBoardText'
import { useClipboard } from '@/composables/useClipboard'
import {
  formatMoney,
  formatOfficial,
  formatRate,
  inUnit,
  unitSymbol,
  vendorName,
  type BoardGroupView,
  type BoardModelView,
  type BoardUnit
} from '@/utils/pricingBoard'

const props = defineProps<{
  group: BoardGroupView
  /** 价格单位：本站额度（$）或折合人民币实付（¥）。 */
  unit: BoardUnit
  /** 充值 ¥1 到账的额度，用于把额度折成人民币。 */
  creditPerCny: number
  /** 已转小写的模型搜索词；空串表示不过滤。 */
  query: string
  /** 从分区标题的快捷入口跳转过来时闪一下，帮用户定位。 */
  flash?: boolean
}>()

/** 未展开时展示的模型行数。 */
const COLLAPSED_ROWS = 5

const { t } = useI18n()
const { figure } = usePricingBoardText()
const { copyToClipboard } = useClipboard()

const symbol = computed(() => unitSymbol(props.unit))

/** 本站价（$ 额度）按当前单位写成数字，不带货币符号。 */
function ours(credit: number | null | undefined): string {
  return formatMoney(inUnit(credit, props.unit, props.creditPerCny))
}

const expanded = ref(false)
const searching = computed(() => props.query !== '')

function matches(name: string): boolean {
  return name.toLowerCase().includes(props.query)
}

const matchedModels = computed(() =>
  searching.value
    ? props.group.models.filter((m) => matches(m.name) || m.aliases.some(matches))
    : props.group.models
)
const visibleModels = computed(() =>
  searching.value || expanded.value ? matchedModels.value : matchedModels.value.slice(0, COLLAPSED_ROWS)
)
const hiddenCount = computed(() => Math.max(0, props.group.models.length - COLLAPSED_ROWS))
const shownMedia = computed(() =>
  searching.value ? props.group.mediaModels.filter(matches) : props.group.mediaModels
)

const vendorLabel = computed(() =>
  props.group.vendor === 'other' ? t('pricingBoard.filters.other') : vendorName(props.group.vendor)
)

type PriceColumn = { key: 'input' | 'output' | 'cacheRead'; label: string }
const columns = computed<PriceColumn[]>(() => [
  { key: 'input', label: t('pricingBoard.table.input') },
  { key: 'output', label: t('pricingBoard.table.output') },
  { key: 'cacheRead', label: t('pricingBoard.table.cacheRead') }
])

const shots = computed(() => {
  const image = props.group.image
  if (!image) return []
  return (['1k', '2k', '4k'] as const)
    .filter((size) => image[size] != null)
    .map((size) => ({ label: size.toUpperCase(), price: image[size] }))
})

const stamp = computed(() => {
  const g = props.group
  const rate = formatRate(g.models.length === 0 && g.image ? g.image.rate : g.rate)
  if (g.models.length === 0) {
    return {
      plain: true,
      eyebrow: t('pricingBoard.image.stampEyebrow'),
      value: t('pricingBoard.image.stampValue'),
      unit: t('pricingBoard.image.stampUnit'),
      note: t('pricingBoard.group.rate', { rate }),
      label: t('pricingBoard.image.stampLabel')
    }
  }
  const fig = figure(g.ratio)
  if (!fig) {
    return {
      plain: true,
      eyebrow: t('pricingBoard.group.listPrice'),
      value: `×${rate}`,
      note: t('pricingBoard.group.byRate'),
      label: t('pricingBoard.group.rate', { rate })
    }
  }
  return {
    plain: false,
    eyebrow: t('pricingBoard.discount.eyebrow'),
    value: fig.value,
    unit: fig.unit,
    note: fig.note,
    label: `${t('pricingBoard.discount.eyebrow')} ${fig.value} ${fig.unit}`
  }
})

/** 模型自身折扣与分组整体不同（分组/渠道自定义基准价）时，在行内单独标出。 */
function ownFigure(m: BoardModelView) {
  const own = figure(m.ratio)
  if (!own) return null
  const head = figure(props.group.ratio)
  return head && head.value === own.value ? null : own
}

function peakMultiplier(m: BoardModelView): number {
  return Math.max(...(m.peak?.periods.map((p) => p.multiplier) ?? [1]))
}

function peakTitle(m: BoardModelView): string {
  if (!m.peak) return ''
  const windows = m.peak.periods.map((p) => `${p.start_time}–${p.end_time}`).join(' / ')
  const zone = m.peak.timezone === 'Asia/Shanghai' ? t('pricingBoard.chips.beijingTime') : m.peak.timezone
  return t('pricingBoard.chips.peakTitle', { zone, windows, mult: formatRate(peakMultiplier(m)) })
}

function tierTitle(m: BoardModelView): string {
  return m.longContext
    .map((tier) =>
      t('pricingBoard.chips.longContextTitle', {
        label: tier.label,
        input: `${symbol.value}${ours(tier.input)}`,
        output: `${symbol.value}${ours(tier.output)}`
      })
    )
    .join('\n')
}

// 卡片第一次进入视口时触发「盖章」和划线动画；不支持或用户偏好减少动效时保持静止。
const rootRef = ref<HTMLElement | null>(null)
const inView = ref(false)
let observer: IntersectionObserver | null = null

onMounted(() => {
  const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches === true
  if (reduced || typeof IntersectionObserver === 'undefined' || !rootRef.value) return
  observer = new IntersectionObserver(
    (entries) => {
      if (entries.some((entry) => entry.isIntersecting)) {
        inView.value = true
        observer?.disconnect()
        observer = null
      }
    },
    { rootMargin: '0px 0px -12% 0px', threshold: 0.12 }
  )
  observer.observe(rootRef.value)
})

onBeforeUnmount(() => {
  observer?.disconnect()
})
</script>

<style scoped>
.pb-fare {
  position: relative;
  display: grid;
  border: 1px solid var(--pb-ink);
  background: var(--pb-card);
  grid-template-columns: 296px minmax(0, 1fr);
  /* 跳转定位时让出吸顶筛选栏的高度 */
  scroll-margin-top: calc(var(--pb-bar-h, 0px) + 18px);
  transition:
    transform 0.18s ease,
    box-shadow 0.18s ease;
}

/* 从快捷入口跳转过来：黄色硬投影闪两下 */
.pb-fare.flash {
  animation: pb-flash 1.5s ease-out both;
}

@keyframes pb-flash {
  0%,
  36% {
    box-shadow: 8px 8px 0 var(--pb-yellow);
    transform: translate(-4px, -4px);
  }
  18%,
  100% {
    box-shadow: 0 0 0 var(--pb-yellow);
    transform: none;
  }
}

.pb-fare:hover {
  box-shadow: 6px 6px 0 var(--pb-shadow);
  transform: translate(-3px, -3px);
}

.pb-stub {
  position: relative;
  display: flex;
  min-width: 0;
  flex-direction: column;
  padding: 20px 22px 22px;
  border-right: 1px dashed var(--pb-ink);
  gap: 10px;
}

/* 票根与票面之间的打孔缺口 */
.pb-stub::before,
.pb-stub::after {
  position: absolute;
  right: -9px;
  width: 17px;
  height: 17px;
  border: 1px solid var(--pb-ink);
  border-radius: 50%;
  background: var(--pb-paper);
  content: '';
}

.pb-stub::before {
  top: -10px;
  clip-path: inset(calc(50% - 1.5px) 0 0 0);
}

.pb-stub::after {
  bottom: -10px;
  clip-path: inset(0 0 calc(50% - 1.5px) 0);
}

.pb-stub-top {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 620;
  gap: 8px 10px;
  letter-spacing: 0.12em;
  line-height: 1;
}

.pb-tag {
  display: inline-flex;
  align-items: center;
  padding: 4px 6px;
  border: 1px solid var(--pb-ink);
  gap: 5px;
  text-transform: uppercase;
}

.pb-rate {
  color: var(--pb-muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  letter-spacing: 0.04em;
  white-space: nowrap;
}

.pb-rate s {
  margin-right: 4px;
  opacity: 0.7;
}

.pb-stub h3 {
  margin: 2px 0 0;
  font-size: 21px;
  font-weight: 680;
  letter-spacing: -0.01em;
  line-height: 1.25;
  overflow-wrap: anywhere;
}

.pb-badges {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.pb-badge {
  padding: 3px 6px;
  border: 1px solid var(--pb-line);
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 620;
  letter-spacing: 0.06em;
  line-height: 1.2;
}

.pb-badge.hot {
  border-color: currentColor;
  color: var(--pb-blue-ink);
}

.pb-desc {
  display: -webkit-box;
  overflow: hidden;
  margin: 0;
  -webkit-box-orient: vertical;
  color: var(--pb-muted);
  font-size: 13px;
  -webkit-line-clamp: 3;
  line-clamp: 3;
  line-height: 1.6;
}

.pb-peak {
  margin: 0;
  color: var(--pb-red-ink);
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-weight: 600;
}

.pb-stamp-slot {
  margin-top: auto;
  padding-top: 10px;
}

.pb-fare.in .pb-stamp-slot :deep(.pb-stamp) {
  animation: pb-stamp 0.52s cubic-bezier(0.2, 0.9, 0.3, 1) 0.1s both;
}

@keyframes pb-stamp {
  0% {
    opacity: 0;
    transform: rotate(-15deg) scale(2.2);
  }
  55% {
    opacity: 1;
    transform: rotate(-3deg) scale(0.92);
  }
  76% {
    transform: rotate(-4.8deg) scale(1.03);
  }
  100% {
    transform: rotate(-4deg) scale(1);
  }
}

.pb-lines {
  display: flex;
  min-width: 0;
  flex-direction: column;
}

.pb-lines table {
  width: 100%;
  border-collapse: collapse;
  font-variant-numeric: tabular-nums;
}

.pb-lines thead th {
  padding: 14px 20px 10px;
  border-bottom: 1px solid var(--pb-line);
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 620;
  letter-spacing: 0.14em;
  line-height: 1;
  text-align: right;
  text-transform: uppercase;
  white-space: nowrap;
}

.pb-lines thead th:first-child {
  text-align: left;
}

.pb-lines thead th small {
  font: inherit;
  letter-spacing: 0.04em;
  opacity: 0.8;
  text-transform: none;
}

/* 行悬停：黄色荧光笔从左划过 */
.pb-lines tbody tr {
  background: linear-gradient(var(--pb-mark), var(--pb-mark)) no-repeat 0 0 / 0% 100%;
  transition: background-size 0.3s ease;
}

.pb-lines tbody tr:hover {
  background-size: 100% 100%;
}

.pb-lines tbody tr + tr > * {
  border-top: 1px solid var(--pb-line);
}

.pb-lines tbody th {
  padding: 11px 20px;
  font-weight: 500;
  text-align: left;
}

.pb-lines tbody td {
  padding: 9px 20px;
  text-align: right;
  vertical-align: middle;
  white-space: nowrap;
}

.pb-mname {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 8px;
}

.pb-mname code,
.pb-media code {
  font-family: var(--bird-font-mono);
  font-size: 13.5px;
  font-weight: 580;
  line-height: 1.35;
  overflow-wrap: anywhere;
}

.pb-copy {
  padding: 2px 6px;
  border: 1px solid var(--pb-line);
  background: transparent;
  color: var(--pb-muted);
  cursor: pointer;
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 600;
  line-height: 1.3;
  opacity: 0;
  transition:
    opacity 0.14s ease,
    color 0.14s ease,
    border-color 0.14s ease;
}

.pb-lines tbody tr:hover .pb-copy,
.pb-copy:focus-visible {
  opacity: 1;
}

.pb-copy:hover {
  border-color: var(--pb-ink);
  color: var(--pb-ink);
}

.pb-chip {
  padding: 3px 5px;
  border: 1px solid var(--pb-line);
  color: var(--pb-muted);
  cursor: help;
  font-family: var(--bird-font-mono);
  font-size: 10px;
  font-weight: 600;
  letter-spacing: 0.04em;
  line-height: 1;
  white-space: nowrap;
}

.pb-chip.hot {
  border-color: currentColor;
  color: var(--pb-red-ink);
}

.pb-px b {
  display: block;
  font-size: 16.5px;
  font-weight: 680;
  letter-spacing: -0.012em;
}

.pb-px b small {
  margin-right: 1px;
  font-size: 0.72em;
  font-weight: 600;
}

/* 官方价：红笔划掉 */
.pb-px s {
  position: relative;
  display: inline-block;
  color: var(--pb-muted);
  font-size: 12px;
  text-decoration: none;
}

.pb-px s::after {
  position: absolute;
  top: 54%;
  right: -2px;
  left: -2px;
  height: 1.5px;
  background: var(--pb-red-ink);
  content: '';
  transform: rotate(-5deg);
  transform-origin: left center;
}

.pb-fare.in .pb-px s::after {
  animation: pb-strike 0.42s ease-out both;
  animation-delay: calc(0.22s + var(--pb-i, 0) * 45ms);
}

@keyframes pb-strike {
  from {
    transform: rotate(-5deg) scaleX(0);
  }
  to {
    transform: rotate(-5deg) scaleX(1);
  }
}

.pb-na {
  color: var(--pb-muted);
}

.pb-more {
  margin-top: auto;
  padding: 12px 20px;
  border: 0;
  border-top: 1px solid var(--pb-line);
  background: transparent;
  color: var(--pb-muted);
  cursor: pointer;
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-weight: 620;
  letter-spacing: 0.1em;
  line-height: 1;
  text-align: left;
  transition:
    color 0.14s ease,
    background 0.14s ease;
}

.pb-more:hover {
  background: var(--pb-mark);
  color: var(--pb-ink);
}

.pb-shots {
  display: grid;
  margin: 0;
  border-bottom: 1px solid var(--pb-line);
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.pb-shots div {
  padding: 18px 20px;
}

.pb-shots div + div {
  border-left: 1px solid var(--pb-line);
}

.pb-shots dt {
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 620;
  letter-spacing: 0.14em;
  line-height: 1;
}

.pb-shots dd {
  margin: 8px 0 0;
  font-size: 26px;
  font-variant-numeric: tabular-nums;
  font-weight: 680;
  letter-spacing: -0.02em;
}

.pb-shots dd small {
  color: var(--pb-muted);
  font-size: 12px;
  font-weight: 500;
  letter-spacing: 0;
}

.pb-media {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  margin: 0;
  padding: 14px 20px 16px;
  border-top: 1px solid var(--pb-line);
  gap: 6px;
}

.pb-lines > .pb-media:first-child,
.pb-shots + .pb-media {
  border-top: 0;
}

.pb-media span {
  margin-right: 4px;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.06em;
}

.pb-media code {
  padding: 4px 7px;
  border: 1px solid var(--pb-line);
  font-size: 12px;
  line-height: 1.2;
}

@media (max-width: 1040px) {
  .pb-fare {
    grid-template-columns: minmax(0, 1fr);
  }

  .pb-stub {
    display: grid;
    border-right: 0;
    border-bottom: 1px dashed var(--pb-ink);
    column-gap: 16px;
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .pb-stub::before,
  .pb-stub::after {
    display: none;
  }

  .pb-stub > * {
    grid-column: 1;
  }

  .pb-stub .pb-stamp-slot {
    align-self: center;
    margin: 0;
    padding: 0;
    grid-column: 2;
    grid-row: 1 / span 5;
  }
}

@media (max-width: 700px) {
  .pb-lines thead {
    display: none;
  }

  .pb-lines table,
  .pb-lines tbody {
    display: block;
  }

  .pb-lines tbody tr {
    display: grid;
    padding: 10px 14px 12px;
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .pb-lines tbody tr + tr {
    border-top: 1px solid var(--pb-line);
  }

  .pb-lines tbody tr + tr > * {
    border-top: 0;
  }

  .pb-lines tbody th {
    padding: 0 0 8px;
    grid-column: 1 / -1;
  }

  .pb-lines tbody td {
    padding: 0;
    text-align: left;
    white-space: normal;
  }

  .pb-lines tbody td::before {
    display: block;
    margin-bottom: 2px;
    color: var(--pb-muted);
    content: attr(data-l);
    font-family: var(--bird-font-mono);
    font-size: 10px;
    font-weight: 620;
    letter-spacing: 0.12em;
    line-height: 1.2;
  }

  .pb-px b {
    font-size: 15.5px;
  }

  .pb-copy {
    opacity: 1;
  }

  .pb-shots {
    grid-template-columns: minmax(0, 1fr);
  }

  .pb-shots div + div {
    border-top: 1px solid var(--pb-line);
    border-left: 0;
  }

  .pb-more,
  .pb-media {
    padding-right: 14px;
    padding-left: 14px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-fare,
  .pb-lines tbody tr {
    transition: none;
  }

  .pb-fare.flash,
  .pb-fare.in .pb-stamp-slot :deep(.pb-stamp),
  .pb-fare.in .pb-px s::after {
    animation: none;
  }

  /* 不做动画时用静态的黄色投影标出跳转目标 */
  .pb-fare.flash {
    box-shadow: 6px 6px 0 var(--pb-yellow);
  }
}
</style>
