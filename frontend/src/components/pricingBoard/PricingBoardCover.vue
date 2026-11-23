<template>
  <section class="pb-cover">
    <div class="pb-cover-main">
      <div class="pb-index">
        <span>{{ t('pricingBoard.cover.eyebrow') }}</span>
        <span>{{ t('pricingBoard.cover.unit') }}</span>
      </div>
      <h1>
        <span class="pb-hl">{{ t('pricingBoard.cover.headlineLead') }}</span>
        <span v-if="bestFigure" class="pb-hl blue">
          {{ t('pricingBoard.cover.headlineBefore') }}<span class="pb-num">{{ bestFigure.value }}</span>{{ bestFigure.unit }}
        </span>
        <span v-else class="pb-hl blue">{{ t('pricingBoard.cover.headlinePlain') }}</span>
      </h1>
      <p class="pb-deck">{{ t('pricingBoard.cover.deck', { credit }) }}</p>
      <dl class="pb-facts">
        <div>
          <dt>{{ t('pricingBoard.cover.factGroups') }}</dt>
          <dd>{{ board.groups.length }}</dd>
        </div>
        <div>
          <dt>{{ t('pricingBoard.cover.factModels') }}</dt>
          <dd>{{ board.modelCount }}</dd>
        </div>
        <div>
          <dt>{{ t('pricingBoard.cover.factFx') }}</dt>
          <dd>$1 ≈ ¥{{ fxText }}</dd>
        </div>
      </dl>
    </div>

    <!-- 折扣换算演示：官方价 → 乘倍率得本站价（$ 额度）→ 按充值口径折成人民币实付 → 相当于官方几折 -->
    <aside v-if="preset && calc" class="pb-stage" :aria-label="t('pricingBoard.stage.title')">
      <div class="pb-stage-top">
        <span>{{ t('pricingBoard.stage.title') }}</span>
        <span>{{ t('pricingBoard.stage.titleAlt') }}</span>
      </div>
      <div class="pb-picker" role="group" :aria-label="t('pricingBoard.stage.pickLabel')">
        <button
          v-for="(item, index) in presets"
          :key="item.group.id"
          type="button"
          :aria-pressed="index === presetIndex"
          @click="selectPreset(index)"
        >
          {{ item.group.name }} ×{{ formatRate(item.group.rate) }}
        </button>
      </div>
      <ol class="pb-calc">
        <li>
          <span class="pb-k">{{ t('pricingBoard.stage.official') }}</span>
          <span class="pb-what"><code>{{ preset.model.name }}</code> {{ t('pricingBoard.stage.outputPerM') }}</span>
          <span class="pb-v">
            <template v-if="calc.usd">${{ formatMoney(calc.official) }}<small>≈ ¥{{ formatMoney(calc.officialCny) }}</small></template>
            <template v-else>¥{{ formatMoney(calc.official) }}</template>
          </span>
        </li>
        <li>
          <span class="pb-k">{{ t('pricingBoard.stage.ours') }}</span>
          <span class="pb-what">{{ customRate === null ? preset.group.name : t('pricingBoard.stage.customRate') }} ×{{ rateText }}</span>
          <span class="pb-v">${{ formatMoney(calc.credit) }}<small>{{ t('pricingBoard.stage.oursNote') }}</small></span>
        </li>
        <li class="final">
          <span class="pb-k">{{ t('pricingBoard.stage.paid') }}</span>
          <span class="pb-what">{{ t('pricingBoard.stage.paidWhat', { credit }) }}</span>
          <span class="pb-v">¥{{ formatMoney(calc.paid) }}</span>
        </li>
      </ol>
      <label class="pb-slider" for="pb-rate-range">
        <span>{{ t('pricingBoard.stage.drag') }}</span>
        <input id="pb-rate-range" type="range" min="0.05" max="3" step="0.01" :value="rate" @input="onRateInput" />
        <output for="pb-rate-range">×{{ rate.toFixed(2) }}</output>
      </label>
      <div class="pb-verdict">
        <span class="pb-lead">{{ t('pricingBoard.discount.eyebrow') }}</span>
        <PricingBoardFlaps :value="calc.flaps" :quick="quick" />
        <span v-if="calc.unit" class="pb-unit">{{ calc.unit }}</span>
        <span class="pb-save">{{ calc.badge }}</span>
      </div>
      <div class="pb-stage-note">
        <strong>{{ t('pricingBoard.stage.noteTitle') }}</strong>
        {{ calc.note }}
      </div>
    </aside>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import PricingBoardFlaps from './PricingBoardFlaps.vue'
import { usePricingBoardText } from './usePricingBoardText'
import {
  formatMoney,
  formatRate,
  type BoardGroupView,
  type BoardModelView,
  type BoardView
} from '@/utils/pricingBoard'

const props = defineProps<{ board: BoardView }>()

const { t } = useI18n()
const { figure, isZh } = usePricingBoardText()

const bestFigure = computed(() => figure(props.board.bestRatio))
const credit = computed(() => formatRate(props.board.creditPerCny))
const fxText = computed(() => formatRate(props.board.fx))

interface Preset {
  group: BoardGroupView
  model: BoardModelView
}

const MAX_PRESETS = 4

/** 一个分组能当例子的前提：有可比的折扣，且至少有一个带官方输出价的模型；取首个（最新）模型。 */
function presetOf(group: BoardGroupView): Preset | null {
  if (group.ratio === null || group.rate <= 0) return null
  const model = group.models.find((m) => m.output?.officialCny != null)
  return model ? { group, model } : null
}

/** 管理员指定的演示分组：按配置顺序，跳过当前看不到或没法比价的分组。 */
const pinnedPresets = computed<Preset[]>(() => {
  const picked: Preset[] = []
  for (const id of props.board.exampleGroupIds) {
    const group = props.board.groups.find((g) => g.id === id)
    const preset = group ? presetOf(group) : null
    if (preset) picked.push(preset)
  }
  return picked
})

/**
 * 演示用的例子。管理员指定了分组就按指定的来；否则自动挑：每个家族取最便宜的分组，
 * 折扣最大的排在前面（默认例子与标题里的「低至」一致），并且只要有人民币计价的家族，
 * 就保证其中一个例子是它，这样两种算法（美元 ÷ 汇率、人民币倍率即折扣）都能演示到。
 */
const presets = computed<Preset[]>(() => {
  if (pinnedPresets.value.length > 0) return pinnedPresets.value
  const candidates: Preset[] = []
  for (const vendor of props.board.vendors) {
    for (const group of props.board.groups) {
      if (group.vendor !== vendor) continue
      const preset = presetOf(group)
      if (preset) {
        candidates.push(preset)
        break
      }
    }
  }
  candidates.sort((a, b) => (a.group.ratio ?? 1) - (b.group.ratio ?? 1))
  const picked = candidates.slice(0, MAX_PRESETS)
  const isCny = (p: Preset) => p.model.currency === 'CNY'
  if (!picked.some(isCny)) {
    const cny = candidates.find(isCny)
    if (cny) picked[picked.length - 1] = cny
  }
  return picked
})

const presetIndex = ref(0)
/** 用户拖动滑块后的自定义倍率；null 表示使用所选分组的倍率。 */
const customRate = ref<number | null>(null)
/** 拖动中：翻牌只翻一下，不滚动数字。 */
const quick = ref(false)

const preset = computed<Preset | null>(() => presets.value[presetIndex.value] ?? presets.value[0] ?? null)
const rate = computed(() => customRate.value ?? preset.value?.group.rate ?? 1)
const rateText = computed(() => formatRate(Number(rate.value.toFixed(2))))

watch(presets, () => {
  if (presetIndex.value >= presets.value.length) presetIndex.value = 0
})

function selectPreset(index: number) {
  presetIndex.value = index
  customRate.value = null
  quick.value = false
}

function onRateInput(event: Event) {
  const value = Number((event.target as HTMLInputElement).value)
  if (!Number.isFinite(value)) return
  quick.value = true
  customRate.value = value
}

const calc = computed(() => {
  const p = preset.value
  const output = p?.model.output
  if (!p || !output || output.official == null || output.officialCny == null) return null
  const usd = p.model.currency === 'USD'
  // 本站价（$ 额度）随滑块倍率变化；实付按充值口径折成人民币。
  const deducted = (output.credit / p.group.rate) * rate.value
  const paid = deducted / props.board.creditPerCny
  const ratio = paid / output.officialCny
  const fig = figure(ratio)
  const more = String(Number(((ratio - 1) * 100).toFixed(1)))
  const result = fig ? `${fig.value} ${fig.unit}` : t('pricingBoard.stage.more', { pct: more })
  return {
    usd,
    official: output.official,
    officialCny: output.officialCny,
    credit: deducted,
    paid,
    flaps: fig ? fig.value : isZh.value ? (ratio * 10).toFixed(1) : `${Math.round(ratio * 100)}%`,
    unit: fig ? fig.unit : isZh.value ? t('pricingBoard.discount.unit') : '',
    badge: fig ? fig.note : t('pricingBoard.stage.more', { pct: more }),
    note: usd
      ? t('pricingBoard.stage.noteUsd', { credit: credit.value, fx: fxText.value, rate: rateText.value, result })
      : t('pricingBoard.stage.noteCny', { rate: rateText.value, result })
  }
})
</script>

<style scoped>
.pb-cover {
  display: grid;
  border-bottom: 1px solid var(--pb-ink);
  grid-template-columns: minmax(0, 1.06fr) minmax(0, 0.94fr);
}

.pb-cover-main {
  display: flex;
  flex-direction: column;
  padding: clamp(30px, 4.4vw, 64px) clamp(20px, 3vw, 48px) clamp(30px, 4.4vw, 64px) var(--pb-gutter);
  gap: 26px;
}

.pb-index {
  display: flex;
  justify-content: space-between;
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 600;
  gap: 16px;
  letter-spacing: 0.14em;
  line-height: 1.4;
  text-transform: uppercase;
}

.pb-cover h1 {
  margin: 0;
  font-family: var(--bird-font-headline);
  font-size: clamp(46px, 7.1vw, 112px);
  font-weight: 400;
  letter-spacing: -0.012em;
  line-height: 1;
}

.pb-hl {
  display: block;
  white-space: nowrap;
}

.pb-hl.blue {
  color: var(--pb-blue-ink);
}

.pb-num {
  display: inline-block;
  margin: 0 0.1em;
  padding: 0 0.12em;
  background: var(--pb-yellow);
  box-shadow: 5px 5px 0 var(--pb-ink);
  color: #171714;
  transform: rotate(-2deg);
}

.pb-deck {
  max-width: 33em;
  margin: 0;
  font-size: 17px;
  line-height: 1.7;
}

.pb-facts {
  display: grid;
  margin: auto 0 0;
  border-top: 1px solid var(--pb-ink);
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.pb-facts div {
  padding: 14px 16px 0 0;
}

.pb-facts div + div {
  padding-left: 16px;
  border-left: 1px solid var(--pb-line);
}

.pb-facts dt {
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 600;
  letter-spacing: 0.14em;
  line-height: 1.4;
}

.pb-facts dd {
  margin: 4px 0 0;
  font-size: clamp(20px, 2.3vw, 30px);
  font-variant-numeric: tabular-nums;
  font-weight: 640;
  letter-spacing: -0.02em;
  white-space: nowrap;
}

/* 舞台固定为黄底黑字，深色模式下也不反色（与首页航线舞台一致）。 */
.pb-stage {
  --pb-stage-pad: clamp(18px, 2.6vw, 36px);
  display: flex;
  min-width: 0;
  flex-direction: column;
  padding: 26px var(--pb-stage-pad) 0;
  border-left: 1px solid var(--pb-ink);
  background-color: var(--pb-yellow);
  background-image: radial-gradient(rgba(23, 23, 20, 0.17) 1px, transparent 1.3px);
  background-size: 14px 14px;
  color: #171714;
  gap: 16px;
}

.pb-stage-top {
  display: flex;
  justify-content: space-between;
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 650;
  gap: 12px;
  letter-spacing: 0.14em;
  line-height: 1.4;
  text-transform: uppercase;
}

.pb-picker {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.pb-picker button {
  padding: 6px 11px;
  border: 1px solid #171714;
  background: #f6f2e8;
  color: #171714;
  cursor: pointer;
  font-size: 13px;
  font-weight: 560;
  transition:
    transform 0.14s ease,
    background 0.14s ease;
}

.pb-picker button:hover {
  transform: translateY(-2px);
}

.pb-picker button[aria-pressed='true'] {
  background: #171714;
  color: var(--pb-yellow);
}

.pb-calc {
  margin: 0;
  padding: 0;
  border: 1px solid #171714;
  background: #f6f2e8;
  box-shadow: 6px 6px 0 #171714;
  list-style: none;
}

.pb-calc li {
  display: grid;
  align-items: baseline;
  padding: 13px 16px;
  gap: 10px;
  grid-template-columns: 54px minmax(0, 1fr) auto;
}

.pb-calc li + li {
  border-top: 1px dashed rgba(23, 23, 20, 0.45);
}

.pb-k {
  color: #666159;
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 650;
  letter-spacing: 0.12em;
  line-height: 1.4;
}

.pb-what {
  min-width: 0;
  font-size: 14px;
  overflow-wrap: anywhere;
}

.pb-what code {
  font-family: var(--bird-font-mono);
  font-weight: 620;
}

.pb-v {
  font-size: 19px;
  font-variant-numeric: tabular-nums;
  font-weight: 660;
  letter-spacing: -0.01em;
  text-align: right;
  white-space: nowrap;
}

.pb-v small {
  display: block;
  color: #666159;
  font-size: 11.5px;
  font-weight: 500;
}

.pb-calc li.final {
  background: #171714;
  color: #f6f2e8;
}

.pb-calc li.final .pb-k,
.pb-calc li.final .pb-v {
  color: var(--pb-yellow);
}

.pb-calc li.final .pb-v {
  font-size: 24px;
}

.pb-slider {
  display: grid;
  align-items: center;
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-weight: 600;
  gap: 12px;
  grid-template-columns: auto minmax(0, 1fr) auto;
  letter-spacing: 0.08em;
  line-height: 1.4;
}

.pb-slider input {
  width: 100%;
  accent-color: #171714;
}

.pb-slider output {
  min-width: 4.2em;
  font-size: 14px;
  font-variant-numeric: tabular-nums;
  text-align: right;
}

.pb-verdict {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  padding-bottom: 4px;
  gap: 12px 14px;
}

.pb-lead {
  font-size: 15px;
  font-weight: 640;
}

.pb-unit {
  font-family: var(--bird-font-headline);
  font-size: clamp(34px, 3.6vw, 50px);
  font-weight: 400;
  line-height: 1;
}

.pb-save {
  margin-left: auto;
  padding: 8px 12px;
  background: var(--pb-red);
  box-shadow: 4px 4px 0 #171714;
  color: #fff;
  font-family: var(--bird-font-mono);
  font-size: 14px;
  font-weight: 700;
  letter-spacing: 0.06em;
  line-height: 1.2;
  transform: rotate(3deg);
  white-space: nowrap;
}

.pb-stage-note {
  margin: auto calc(var(--pb-stage-pad) * -1) 0;
  padding: 18px var(--pb-stage-pad);
  border-top: 1px solid #171714;
  background: #171714;
  color: #f6f2e8;
  font-family: var(--bird-font-mono);
  font-size: 12px;
  font-weight: 500;
  line-height: 1.65;
}

.pb-stage-note strong {
  display: block;
  margin-bottom: 4px;
  color: var(--pb-yellow);
  font-family: var(--bird-font-body);
  font-size: 18px;
  font-weight: 680;
  line-height: 1.3;
}

@media (max-width: 1040px) {
  .pb-cover {
    grid-template-columns: minmax(0, 1fr);
  }

  .pb-cover-main {
    padding-right: var(--pb-gutter);
  }

  .pb-stage {
    --pb-stage-pad: var(--pb-gutter);
    border-top: 1px solid var(--pb-ink);
    border-left: 0;
  }
}

@media (max-width: 700px) {
  .pb-calc li {
    padding: 11px 12px;
    grid-template-columns: 46px minmax(0, 1fr) auto;
  }

  .pb-save {
    margin-left: 0;
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-picker button {
    transition: none;
  }
}
</style>
