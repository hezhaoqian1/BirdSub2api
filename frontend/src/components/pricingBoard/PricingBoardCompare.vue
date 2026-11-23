<template>
  <details class="pb-mrow">
    <summary>
      <span class="pb-mname">
        <code>{{ entry.name }}</code>
        <button
          class="pb-copy"
          type="button"
          :aria-label="t('pricingBoard.copyModel', { model: entry.name })"
          @click.prevent.stop="copyToClipboard(entry.name)"
        >
          {{ t('pricingBoard.copy') }}
        </button>
      </span>
      <span class="pb-off">
        <span class="pb-lbl">{{ t('pricingBoard.compare.official') }}</span>
        {{ pair(best.model, officialPart) }}
      </span>
      <span class="pb-best">
        <span class="pb-lbl">{{ t('pricingBoard.compare.lowest', { group: best.group.name }) }}</span>
        {{ symbol }}{{ pair(best.model, oursPart) }}
        <em v-if="bestFigure">{{ bestFigure.value }} {{ bestFigure.unit }}</em>
      </span>
      <span class="pb-n">{{ t('pricingBoard.compare.groupCount', { n: entry.offers.length }) }}</span>
    </summary>

    <!-- 条形对比：斜纹底为官方价，红条为各分组实付占官方价的比例 -->
    <div class="pb-cmp">
      <div v-if="hasOfficial" class="pb-cmp-row ref">
        <span class="pb-g">{{ t('pricingBoard.compare.official') }}</span>
        <span class="pb-z">{{ t('pricingBoard.compare.listPrice') }}</span>
        <span class="pb-track"></span>
        <span class="pb-p">{{ pair(best.model, officialPart) }}</span>
      </div>
      <div v-for="offer in entry.offers" :key="offer.group.id" class="pb-cmp-row">
        <span class="pb-g" :title="offer.group.name">{{ offer.group.name }}</span>
        <span class="pb-z">{{ offerLabel(offer) }}</span>
        <span class="pb-track"><i :style="{ '--pb-w': barWidth(offer) }"></i></span>
        <span class="pb-p">{{ symbol }}{{ pair(offer.model, oursPart) }}</span>
      </div>
    </div>
  </details>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { usePricingBoardText } from './usePricingBoardText'
import { useClipboard } from '@/composables/useClipboard'
import {
  formatMoney,
  formatOfficial,
  formatRate,
  unitSymbol,
  type BoardMetric,
  type BoardModelOffers,
  type BoardModelView,
  type BoardUnit
} from '@/utils/pricingBoard'

const props = defineProps<{
  entry: BoardModelOffers
  /** 价格单位：本站额度（$）或折合人民币实付（¥）。 */
  unit: BoardUnit
}>()

const { t } = useI18n()
const { figure } = usePricingBoardText()
const { copyToClipboard } = useClipboard()

type Offer = BoardModelOffers['offers'][number]

/** offers 已按实付价升序，首项即最低价。 */
const best = computed(() => props.entry.offers[0])
const bestFigure = computed(() => figure(best.value.model.ratio))
const hasOfficial = computed(() => best.value.model.output?.official != null || best.value.model.input?.official != null)

/** 「输入 / 输出」成对展示。 */
function pair(m: BoardModelView, part: (metric: BoardMetric) => string): string {
  return `${m.input ? part(m.input) : '—'} / ${m.output ? part(m.output) : '—'}`
}

const symbol = computed(() => unitSymbol(props.unit))
const oursPart = (metric: BoardMetric) => formatMoney(props.unit === 'cny' ? metric.paid : metric.credit)
const officialPart = (metric: BoardMetric) => formatOfficial(metric, props.entry.currency, props.unit) || '—'

function offerLabel(offer: Offer): string {
  const fig = figure(offer.model.ratio)
  return fig ? `${fig.value} ${fig.unit}` : `×${formatRate(offer.group.rate)}`
}

function barWidth(offer: Offer): string {
  const ratio = offer.model.ratio ?? offer.group.ratio ?? 1
  return `${Math.min(100, Math.max(0, ratio * 100)).toFixed(2)}%`
}
</script>

<style scoped>
.pb-mrow {
  border: 1px solid var(--pb-ink);
  background: var(--pb-card);
}

.pb-mrow summary {
  display: grid;
  align-items: center;
  padding: 13px 18px;
  cursor: pointer;
  font-variant-numeric: tabular-nums;
  gap: 8px 20px;
  grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr) minmax(0, 1.25fr) auto;
  list-style: none;
}

.pb-mrow summary::-webkit-details-marker {
  display: none;
}

.pb-mrow summary:hover {
  background: var(--pb-mark);
}

.pb-mname {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 8px;
}

.pb-mname code {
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

.pb-mrow summary:hover .pb-copy,
.pb-copy:focus-visible {
  opacity: 1;
}

.pb-copy:hover {
  border-color: var(--pb-ink);
  color: var(--pb-ink);
}

.pb-lbl {
  display: block;
  overflow: hidden;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10px;
  font-weight: 620;
  letter-spacing: 0.12em;
  line-height: 1.4;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.pb-off {
  min-width: 0;
  color: var(--pb-muted);
  font-size: 13.5px;
}

.pb-best {
  min-width: 0;
  font-size: 15px;
  font-weight: 660;
}

.pb-best em {
  margin-left: 4px;
  color: var(--pb-red-ink);
  font-style: normal;
  font-weight: 700;
}

.pb-n {
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-weight: 620;
  letter-spacing: 0.06em;
  line-height: 1;
  white-space: nowrap;
}

.pb-n::after {
  content: ' +';
}

.pb-mrow[open] .pb-n::after {
  content: ' −';
}

.pb-cmp {
  display: grid;
  padding: 14px 18px 18px;
  border-top: 1px dashed var(--pb-line);
  gap: 9px;
}

.pb-cmp-row {
  display: grid;
  align-items: center;
  font-size: 13.5px;
  font-variant-numeric: tabular-nums;
  gap: 12px;
  grid-template-columns: minmax(0, 220px) 78px minmax(0, 1fr) minmax(128px, auto);
}

.pb-g {
  overflow: hidden;
  font-weight: 560;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.pb-z {
  color: var(--pb-red-ink);
  font-weight: 700;
  white-space: nowrap;
}

.pb-p {
  text-align: right;
  white-space: nowrap;
}

.pb-cmp-row.ref,
.pb-cmp-row.ref .pb-z {
  color: var(--pb-muted);
  font-weight: 500;
}

.pb-track {
  position: relative;
  height: 14px;
  background: repeating-linear-gradient(135deg, var(--pb-line) 0 4px, transparent 4px 8px);
}

.pb-track i {
  position: absolute;
  width: var(--pb-w);
  min-width: 3px;
  background: var(--pb-red-ink);
  inset: 0 auto 0 0;
  transform-origin: left;
}

.pb-mrow[open] .pb-track i {
  animation: pb-grow 0.5s cubic-bezier(0.2, 0.8, 0.2, 1) both;
}

.pb-cmp-row.ref .pb-track {
  background: var(--pb-muted);
  opacity: 0.55;
}

@keyframes pb-grow {
  from {
    transform: scaleX(0);
  }
  to {
    transform: scaleX(1);
  }
}

@media (max-width: 1040px) {
  .pb-mrow summary {
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .pb-mrow summary .pb-off,
  .pb-mrow summary .pb-best {
    grid-column: 1 / -1;
  }
}

@media (max-width: 700px) {
  .pb-copy {
    opacity: 1;
  }

  .pb-cmp-row {
    grid-template-columns: minmax(0, 1fr) auto;
  }

  .pb-cmp-row .pb-track {
    grid-column: 1 / -1;
    grid-row: 2;
  }

  .pb-cmp-row .pb-p {
    text-align: left;
    grid-column: 1 / -1;
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-mrow[open] .pb-track i {
    animation: none;
  }
}
</style>
