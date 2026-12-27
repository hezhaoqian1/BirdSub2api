<template>
  <div class="space-y-6" data-testid="crypto-deposit-panel">
    <!-- Account, and what a deposit buys -->
    <div class="card p-5">
      <div class="flex flex-wrap items-start justify-between gap-x-10 gap-y-4">
        <div class="min-w-0">
          <p class="text-xs font-medium text-gray-400 dark:text-gray-500">{{ t('payment.rechargeAccount') }}</p>
          <p class="mt-1 text-base font-semibold text-gray-900 dark:text-white">{{ username }}</p>
          <p class="mt-0.5 text-sm font-medium text-green-600 dark:text-green-400">
            {{ t('payment.currentBalance') }}: {{ balance.toFixed(2) }}
          </p>
        </div>
        <div v-if="info.available" class="sm:text-right">
          <p class="text-xs font-medium text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.facts.rate') }}</p>
          <p class="mt-1 text-xl font-bold leading-tight tracking-tight text-primary-600 dark:text-primary-400" data-testid="crypto-deposit-rate">
            {{ t('cryptoDeposit.facts.rateValue', { token: tokenSymbol, rate: rateLabel }) }}
          </p>
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
            <span data-testid="crypto-deposit-min">{{ t('cryptoDeposit.facts.minInline', { amount: formatToken(info.min_deposit), token: tokenSymbol }) }}</span>
            <span class="mx-1.5 text-gray-300 dark:text-dark-500" aria-hidden="true">·</span>
            <span
              :title="network ? t('cryptoDeposit.facts.etaHint', { count: network.confirmations }) : undefined"
              data-testid="crypto-deposit-eta"
            >{{ t('cryptoDeposit.facts.etaInline', { eta: etaLabel }) }}</span>
          </p>
        </div>
      </div>
    </div>

    <!-- Maintenance -->
    <div
      v-if="!info.available"
      class="flex items-start gap-3 rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 dark:border-amber-500/30 dark:bg-amber-500/10"
      data-testid="crypto-deposit-maintenance"
    >
      <Icon name="exclamationTriangle" size="md" class="mt-0.5 shrink-0 text-amber-500" />
      <div>
        <p class="text-sm font-semibold text-amber-900 dark:text-amber-100">{{ t('cryptoDeposit.maintenance.title') }}</p>
        <p class="mt-0.5 text-sm leading-relaxed text-amber-800 dark:text-amber-200">{{ t('cryptoDeposit.maintenance.desc') }}</p>
      </div>
    </div>

    <template v-else>
      <!-- Step 1: which network and token to pick in the wallet or exchange -->
      <section class="card p-6" data-testid="crypto-deposit-step-choose">
        <h3 class="flex items-baseline gap-2.5">
          <span :class="STEP_NUMBER_CLASS">01</span>
          <span class="text-base font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.steps.choose.title') }}</span>
        </h3>
        <p class="mt-1 text-sm leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.steps.choose.hint') }}</p>
        <div class="mt-4 grid gap-x-6 gap-y-4 sm:grid-cols-2">
          <div>
            <p class="mb-2 text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.steps.choose.network') }}</p>
            <div class="flex flex-wrap gap-2" role="group" :aria-label="t('cryptoDeposit.steps.choose.network')">
              <button
                v-for="item in networks"
                :key="item.chain"
                type="button"
                :aria-pressed="item.chain === network?.chain"
                :class="tileClass(item.chain === network?.chain)"
                :data-testid="`crypto-deposit-network-${item.chain}`"
                @click="selectedChain = item.chain"
              >
                <img
                  v-if="NETWORK_ICONS[item.chain]"
                  :src="NETWORK_ICONS[item.chain]"
                  alt=""
                  :class="TILE_ICON_CLASS"
                  :data-testid="`crypto-deposit-network-icon-${item.chain}`"
                />
                <span class="flex min-w-0 items-baseline gap-2">
                  <span>{{ item.name }}</span>
                  <span class="text-xs font-normal opacity-70">{{ item.standard }}</span>
                </span>
              </button>
            </div>
          </div>
          <div>
            <p class="mb-2 text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.steps.choose.token') }}</p>
            <div class="flex flex-wrap gap-2" role="group" :aria-label="t('cryptoDeposit.steps.choose.token')">
              <button
                v-for="token in tokens"
                :key="token.symbol"
                type="button"
                :aria-pressed="token.symbol === tokenSymbol"
                :class="tileClass(token.symbol === tokenSymbol)"
                :data-testid="`crypto-deposit-token-${token.symbol}`"
                @click="selectedToken = token.symbol"
              >
                <img
                  v-if="TOKEN_ICONS[token.symbol]"
                  :src="TOKEN_ICONS[token.symbol]"
                  alt=""
                  :class="TILE_ICON_CLASS"
                  :data-testid="`crypto-deposit-token-icon-${token.symbol}`"
                />
                <span>{{ token.symbol }}</span>
              </button>
            </div>
          </div>
        </div>
      </section>

      <!-- Step 2: the address -->
      <section class="card p-6" data-testid="crypto-deposit-step-transfer">
        <h3 class="flex items-baseline gap-2.5">
          <span :class="STEP_NUMBER_CLASS">02</span>
          <span class="text-base font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.steps.transfer.title') }}</span>
        </h3>
        <p class="mt-1 text-sm leading-relaxed text-gray-500 dark:text-gray-400" data-testid="crypto-deposit-just-send">
          {{ t('cryptoDeposit.address.justSend') }}
        </p>

        <!-- No address yet -->
        <div
          v-if="!address"
          class="mt-4 flex flex-col items-center rounded-lg border border-dashed border-gray-300 px-6 py-8 text-center dark:border-dark-600"
        >
          <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.getAddress.title') }}</h4>
          <p class="mt-1 max-w-md text-sm leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.getAddress.desc') }}</p>
          <button
            type="button"
            class="btn btn-primary mt-4 px-6"
            :disabled="issuing"
            data-testid="crypto-deposit-get-address"
            @click="issueAddress"
          >
            <span v-if="issuing" class="flex items-center gap-2">
              <span class="h-4 w-4 animate-spin rounded-full border-2 border-white border-t-transparent"></span>
              {{ t('cryptoDeposit.getAddress.loading') }}
            </span>
            <span v-else>{{ t('cryptoDeposit.getAddress.button') }}</span>
          </button>
        </div>

        <!-- Address -->
        <template v-else>
          <div class="mt-4 flex flex-col gap-5 md:flex-row md:gap-6">
            <div class="flex shrink-0 flex-col items-center">
              <div class="rounded-lg border border-gray-200 bg-white p-2 dark:border-dark-600">
                <img v-if="qrDataUrl" :src="qrDataUrl" :alt="address" class="h-36 w-36" data-testid="crypto-deposit-qr" />
                <div v-else class="h-36 w-36 animate-pulse rounded bg-gray-100 dark:bg-dark-700"></div>
              </div>
              <!-- As wide as the code above it, so a longer caption wraps instead of pushing the code sideways -->
              <p class="mt-2 w-[10.125rem] text-center text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.address.scan') }}</p>
            </div>

            <div class="flex min-w-0 flex-1 flex-col">
              <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
                <p class="text-xs font-medium text-gray-500 dark:text-gray-400">
                  {{ t('cryptoDeposit.address.label') }}
                  <template v-if="network">
                    <span class="mx-1 text-gray-300 dark:text-dark-500" aria-hidden="true">·</span>{{ network.standard }}
                  </template>
                </p>
                <a
                  v-if="addressExplorerUrl"
                  :href="addressExplorerUrl"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="inline-flex items-center gap-1 text-xs text-gray-400 hover:text-primary-600 dark:text-gray-500 dark:hover:text-primary-400"
                  data-testid="crypto-deposit-explorer"
                >
                  {{ t('cryptoDeposit.address.viewOnExplorer') }}
                  <Icon name="externalLink" size="xs" />
                </a>
              </div>
              <code
                class="mt-2 block select-all break-all rounded border border-gray-200 bg-white/70 px-4 py-3 font-mono text-[15px] leading-snug text-gray-900 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-100"
                data-testid="crypto-deposit-address"
              >{{ address }}</code>
              <button
                type="button"
                class="btn btn-primary mt-2.5 w-full"
                data-testid="crypto-deposit-copy"
                @click="copyAddress"
              >
                <Icon :name="copied ? 'check' : 'copy'" size="sm" />
                {{ t('cryptoDeposit.address.copy') }}
              </button>

              <!-- Estimate -->
              <!-- Two groups, so the figure never wraps away from its label -->
              <div class="mt-4 flex flex-wrap items-center justify-between gap-x-3 gap-y-2 text-sm md:mt-auto md:justify-start md:pt-4">
                <div class="flex items-center gap-3 whitespace-nowrap">
                  <span class="text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.estimate.pay') }}</span>
                  <div class="relative w-24 sm:w-32">
                    <input
                      v-model="estimateAmount"
                      type="text"
                      inputmode="decimal"
                      class="input py-2 pl-2 pr-12 text-right font-semibold sm:pr-14"
                      :aria-label="t('cryptoDeposit.estimate.pay')"
                      data-testid="crypto-deposit-estimate-input"
                    />
                    <span
                      class="pointer-events-none absolute inset-y-0 right-2.5 flex items-center text-xs font-medium text-gray-400 sm:right-3"
                      data-testid="crypto-deposit-estimate-unit"
                    >{{ tokenSymbol }}</span>
                  </div>
                </div>
                <Icon name="arrowRight" size="sm" class="hidden text-gray-300 dark:text-dark-500 md:block" />
                <div class="flex items-baseline gap-3 whitespace-nowrap">
                  <span class="text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.estimate.get') }}</span>
                  <span class="text-lg font-bold leading-none text-primary-600 dark:text-primary-400" data-testid="crypto-deposit-estimate">${{ formatCredit(estimate) }}</span>
                </div>
              </div>
              <p v-if="belowMinimum" class="mt-2 text-xs text-amber-600 dark:text-amber-300">
                {{ t('cryptoDeposit.warn.min', { amount: formatToken(info.min_deposit), token: tokenSymbol }) }}
              </p>
            </div>
          </div>

          <!-- What must match, said with the network and token picked above -->
          <div
            class="mt-5 rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 dark:border-amber-500/30 dark:bg-amber-500/10"
            data-testid="crypto-deposit-warn"
          >
            <p class="flex items-start gap-2 text-sm font-semibold text-amber-900 dark:text-amber-100">
              <Icon name="exclamationTriangle" size="sm" class="mt-0.5 shrink-0 text-amber-500" />
              <span>{{ t('cryptoDeposit.warn.only', { network: network?.name || '', standard: network?.standard || '', token: tokenSymbol }) }}</span>
            </p>
            <ul class="mt-1.5 list-disc space-y-0.5 pl-10 text-sm leading-relaxed text-amber-800 dark:text-amber-200">
              <li>{{ t('cryptoDeposit.warn.exchange', { label: exchangeLabel }) }}</li>
              <li>{{ t('cryptoDeposit.warn.other', { tokens: tokenLabel, others: otherStandards }) }}</li>
              <li>{{ t('cryptoDeposit.warn.min', { amount: formatToken(info.min_deposit), token: tokenSymbol }) }}</li>
            </ul>
          </div>
        </template>
      </section>
    </template>

    <!-- Step 3: deposit records -->
    <section v-if="address || deposits.length > 0" class="card p-6" data-testid="crypto-deposit-records">
      <div class="flex items-start justify-between gap-3">
        <h3 class="flex items-baseline gap-2.5">
          <span v-if="info.available" :class="STEP_NUMBER_CLASS">03</span>
          <span class="text-base font-semibold text-gray-900 dark:text-white" data-testid="crypto-deposit-records-title">
            {{ info.available ? t('cryptoDeposit.steps.wait.title') : t('cryptoDeposit.records.title') }}
          </span>
        </h3>
        <div class="flex shrink-0 items-center gap-2">
          <span class="flex items-center gap-1.5 text-xs text-gray-400 dark:text-gray-500">
            <span class="relative flex h-2 w-2">
              <span class="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-75"></span>
              <span class="relative inline-flex h-2 w-2 rounded-full bg-emerald-500"></span>
            </span>
            {{ t('cryptoDeposit.records.live') }}
          </span>
          <button
            type="button"
            class="rounded p-1.5 text-gray-400 transition-colors hover:bg-gray-100 hover:text-gray-600 dark:hover:bg-dark-700 dark:hover:text-gray-200"
            :title="t('common.refresh')"
            :disabled="refreshing"
            @click="loadDeposits(true)"
          >
            <Icon name="refresh" size="sm" :class="refreshing ? 'animate-spin' : ''" />
          </button>
        </div>
      </div>
      <p v-if="info.available" class="mt-1 text-sm leading-relaxed text-gray-500 dark:text-gray-400">
        {{ t('cryptoDeposit.steps.wait.hint') }}
      </p>

      <div
        v-if="deposits.length === 0"
        class="mt-4 rounded-lg border border-dashed border-gray-300 px-6 py-8 text-center dark:border-dark-600"
        data-testid="crypto-deposit-empty"
      >
        <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.records.empty') }}</p>
        <p v-if="!info.available" class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.records.emptyHint') }}</p>
      </div>

      <ul v-else class="mt-4 divide-y divide-gray-100 border-t border-gray-100 dark:divide-dark-700 dark:border-dark-700">
        <li v-for="deposit in deposits" :key="deposit.id" class="py-3 last:pb-0" :data-testid="`crypto-deposit-row-${deposit.status}`">
          <div class="flex items-start gap-3">
            <span :class="['mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full', statusIconClass(deposit.status)]">
              <Icon :name="statusIcon(deposit.status)" size="sm" />
            </span>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-baseline justify-between gap-x-3">
                <p class="text-sm font-semibold text-gray-900 dark:text-white">
                  {{ formatToken(deposit.amount) }} <span class="font-medium text-gray-500 dark:text-gray-400">{{ deposit.token }}</span>
                </p>
                <p v-if="deposit.status === 'credited'" class="text-sm font-semibold text-green-600 dark:text-green-400">
                  +${{ formatCredit(deposit.credit_amount) }}
                </p>
                <span v-else :class="['badge', statusBadgeClass(deposit.status)]">{{ t('cryptoDeposit.status.' + deposit.status) }}</span>
              </div>
              <div class="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-gray-400 dark:text-gray-500">
                <span>{{ formatOrderDateTime(deposit.detected_at) }}</span>
                <span aria-hidden="true">·</span>
                <a
                  :href="deposit.explorer_url"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="inline-flex items-center gap-1 font-mono hover:text-primary-600 dark:hover:text-primary-400"
                  :title="deposit.tx_hash"
                >
                  {{ shortHash(deposit.tx_hash) }}
                  <Icon name="externalLink" size="xs" />
                </a>
                <span v-if="deposit.status === 'credited'" class="hidden items-center gap-x-2 sm:inline-flex">
                  <span aria-hidden="true">·</span>
                  <span>{{ t('cryptoDeposit.status.credited') }}</span>
                </span>
              </div>
              <template v-if="deposit.status === 'confirming'">
                <div class="mt-2 h-1.5 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
                  <div
                    class="h-full rounded-full bg-primary-500 transition-all duration-500"
                    :style="{ width: confirmationPercent(deposit.confirmations, deposit.required_confirmations) + '%' }"
                  ></div>
                </div>
                <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
                  {{ t('cryptoDeposit.statusHint.confirming', { current: Math.min(deposit.confirmations, deposit.required_confirmations), required: deposit.required_confirmations }) }}
                </p>
              </template>
              <p v-else-if="deposit.status === 'below_min'" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
                {{ t('cryptoDeposit.statusHint.below_min') }}
              </p>
              <p v-else-if="deposit.status === 'dropped'" class="mt-1 text-xs text-red-500 dark:text-red-400">
                {{ t('cryptoDeposit.statusHint.dropped') }}
              </p>
            </div>
          </div>
        </li>
      </ul>
    </section>

    <!-- Missing deposit -->
    <div v-if="info.available && address" class="card px-6 py-4">
      <button type="button" class="flex w-full items-center justify-between text-left" @click="lookupOpen = !lookupOpen">
        <span class="flex items-center gap-2 text-sm font-semibold text-gray-900 dark:text-white">
          <Icon name="questionCircle" size="sm" class="text-gray-400" />
          {{ t('cryptoDeposit.lookup.title') }}
        </span>
        <Icon name="chevronDown" size="sm" :class="['text-gray-400 transition-transform', lookupOpen ? 'rotate-180' : '']" />
      </button>
      <div v-if="lookupOpen" class="mt-3 space-y-3">
        <p class="text-sm leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.lookup.desc') }}</p>
        <form class="flex flex-col gap-2 sm:flex-row" @submit.prevent="submitLookup">
          <input
            v-model.trim="lookupHash"
            type="text"
            class="input flex-1 font-mono text-sm"
            :placeholder="t('cryptoDeposit.lookup.placeholder')"
            autocomplete="off"
            spellcheck="false"
            data-testid="crypto-deposit-lookup-input"
          />
          <button type="submit" class="btn btn-secondary shrink-0 px-5" :disabled="!lookupHash || lookingUp">
            <span v-if="lookingUp" class="h-4 w-4 animate-spin rounded-full border-2 border-gray-400 border-t-transparent"></span>
            <span v-else>{{ t('cryptoDeposit.lookup.button') }}</span>
          </button>
        </form>
        <p
          v-if="lookupMessage"
          :class="['rounded-lg px-3 py-2 text-sm', lookupOk
            ? 'bg-green-50 text-green-700 dark:bg-green-500/10 dark:text-green-300'
            : 'bg-gray-50 text-gray-700 dark:bg-dark-800 dark:text-gray-300']"
          data-testid="crypto-deposit-lookup-result"
        >{{ lookupMessage }}</p>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import QRCode from 'qrcode'
import bnbIcon from '@/assets/icons/bnb.svg'
import usdtIcon from '@/assets/icons/usdt.svg'
import usdcIcon from '@/assets/icons/usdc.svg'
import { useAppStore } from '@/stores'
import { useClipboard } from '@/composables/useClipboard'
import { extractI18nErrorMessage } from '@/utils/apiError'
import Icon from '@/components/icons/Icon.vue'
import { formatOrderDateTime } from '@/components/payment/orderUtils'
import { cryptoDepositAPI } from '@/api/cryptoDeposit'
import type { CryptoDeposit, CryptoDepositInfo, CryptoDepositStatus } from '@/api/cryptoDeposit'
import {
  confirmationPercent,
  estimateCredit,
  estimatedMinutes,
  formatCredit,
  formatToken,
  shortHash,
  trimDecimals,
} from './cryptoDeposit'

const props = defineProps<{
  info: CryptoDepositInfo
  username: string
  balance: number
}>()

const emit = defineEmits<{
  /** A deposit was credited while the panel was open: the balance changed. */
  (e: 'credited'): void
  /** The caller's address was issued. */
  (e: 'address', address: string): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const { copied, copyToClipboard } = useClipboard()

const STEP_NUMBER_CLASS = 'text-xs font-bold tabular-nums tracking-[0.08em] text-primary-600 dark:text-primary-400'
// The marks people already know from their wallet or exchange. A chain or coin without one shows its name alone.
const NETWORK_ICONS: Record<string, string> = { bsc: bnbIcon }
const TOKEN_ICONS: Record<string, string> = { USDT: usdtIcon, USDC: usdcIcon }
// The name beside it says what it is, so the mark itself stays silent for screen readers (alt="").
const TILE_ICON_CLASS = 'h-5 w-5 shrink-0 self-center'
const EXCHANGE_NETWORK_LABELS: Record<string, string> = { bsc: 'BSC / BEP20' }
const COMMON_OTHER_STANDARDS = ['TRC20', 'ERC20']
/** Poll faster while something is waiting for confirmations. */
const POLL_ACTIVE_MS = 4000
const POLL_IDLE_MS = 15000

const address = ref(props.info.address || '')
const issuing = ref(false)
const qrDataUrl = ref('')
const deposits = ref<CryptoDeposit[]>([])
const refreshing = ref(false)
const estimateAmount = ref('100')
const lookupOpen = ref(false)
const lookupHash = ref('')
const lookingUp = ref(false)
const lookupMessage = ref('')
const lookupOk = ref(false)

// The address is the same on every network and for every token. Picking one
// here only makes the page say exactly what to choose in the wallet or
// exchange; with a single network and token the chips simply state it.
const selectedChain = ref('')
const selectedToken = ref('')
const networks = computed(() => props.info.networks ?? [])
const network = computed(
  () => networks.value.find((item) => item.chain === selectedChain.value) ?? networks.value[0] ?? null,
)
const tokens = computed(() => network.value?.tokens ?? [])
/** The picked token, or the network's first one when the pick is not offered there. */
const tokenSymbol = computed(
  () => tokens.value.find((token) => token.symbol === selectedToken.value)?.symbol ?? tokens.value[0]?.symbol ?? 'USDT',
)
const tokenLabel = computed(() => tokens.value.map((token) => token.symbol).join(' / ') || 'USDT')
/** What exchanges call the network on their withdrawal page. */
const exchangeLabel = computed(() => {
  const current = network.value
  if (!current) return ''
  return EXCHANGE_NETWORK_LABELS[current.chain] ?? current.standard
})
/** Networks people pick by mistake, minus any that this site does accept. */
const otherStandards = computed(() =>
  COMMON_OTHER_STANDARDS.filter((standard) => !networks.value.some((item) => item.standard === standard)).join(' / '),
)
const rateLabel = computed(() => trimDecimals(props.info.credit_rate, 4))
const etaLabel = computed(() => {
  const seconds = network.value?.estimated_seconds ?? 60
  // "About 1 minute" undersells a chain that confirms in seconds.
  if (seconds > 0 && seconds < 60) return t('cryptoDeposit.facts.etaWithinMinute')
  return t('cryptoDeposit.facts.etaValue', { minutes: estimatedMinutes(seconds) })
})
const estimate = computed(() => estimateCredit(estimateAmount.value, props.info.credit_rate))
const belowMinimum = computed(() => {
  const amount = Number(estimateAmount.value)
  return Number.isFinite(amount) && amount > 0 && amount < Number(props.info.min_deposit)
})
const addressExplorerUrl = computed(() =>
  network.value?.explorer_address && address.value ? network.value.explorer_address + address.value : '',
)

watch(() => props.info.address, (next) => {
  if (next) address.value = next
})

watch(address, async (next) => {
  qrDataUrl.value = ''
  if (!next) return
  try {
    qrDataUrl.value = await QRCode.toDataURL(next, { width: 320, margin: 1, errorCorrectionLevel: 'M' })
  } catch {
    qrDataUrl.value = ''
  }
}, { immediate: true })

/** Option tiles, drawn like the amount tiles on the recharge tab. */
function tileClass(active: boolean): string {
  const base = 'flex min-w-[7rem] flex-1 items-center justify-center gap-2 rounded-lg border-2 px-3 py-2.5 text-sm font-medium transition-colors'
  return active
    ? `${base} border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-400 dark:bg-primary-900/40 dark:text-primary-300`
    : `${base} border-gray-200 bg-white text-gray-700 hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-200 dark:hover:border-dark-500`
}

function statusBadgeClass(status: CryptoDepositStatus): string {
  if (status === 'confirming') return 'badge-warning'
  if (status === 'dropped') return 'badge-danger'
  return 'badge-gray'
}

function statusIcon(status: CryptoDepositStatus): 'check' | 'clock' | 'x' | 'exclamationCircle' {
  if (status === 'credited') return 'check'
  if (status === 'confirming') return 'clock'
  if (status === 'dropped') return 'x'
  return 'exclamationCircle'
}

function statusIconClass(status: CryptoDepositStatus): string {
  if (status === 'credited') return 'bg-green-100 text-green-600 dark:bg-green-500/15 dark:text-green-400'
  if (status === 'confirming') return 'bg-amber-100 text-amber-600 dark:bg-amber-500/15 dark:text-amber-400'
  if (status === 'dropped') return 'bg-red-100 text-red-600 dark:bg-red-500/15 dark:text-red-400'
  return 'bg-gray-100 text-gray-500 dark:bg-dark-700 dark:text-gray-400'
}

async function issueAddress() {
  if (issuing.value) return
  issuing.value = true
  try {
    const res = await cryptoDepositAPI.ensureAddress()
    address.value = res.data.address
    emit('address', res.data.address)
    schedulePoll(POLL_ACTIVE_MS)
  } catch (err: unknown) {
    appStore.showError(extractI18nErrorMessage(err, t, 'cryptoDeposit.errors', t('common.error')))
  } finally {
    issuing.value = false
  }
}

function copyAddress() {
  void copyToClipboard(address.value, t('cryptoDeposit.address.copied'))
}

// ---- deposit list, kept fresh while the panel is open ----

/** Deposits already seen as credited, so a later credit can be announced once. */
let creditedSeen: Set<number> | null = null
let pollTimer: ReturnType<typeof setTimeout> | null = null
let disposed = false

function applyDeposits(items: CryptoDeposit[]) {
  const credited = items.filter((item) => item.status === 'credited')
  if (creditedSeen === null) {
    creditedSeen = new Set(credited.map((item) => item.id))
  } else {
    const fresh = credited.filter((item) => !creditedSeen?.has(item.id))
    for (const item of fresh) creditedSeen.add(item.id)
    if (fresh.length > 0) {
      const total = fresh.reduce((sum, item) => sum + Number(item.credit_amount || 0), 0)
      appStore.showSuccess(t('cryptoDeposit.creditedToast', { amount: formatCredit(total) }))
      emit('credited')
    }
  }
  deposits.value = items
}

async function loadDeposits(manual = false) {
  if (manual) refreshing.value = true
  try {
    const res = await cryptoDepositAPI.getDeposits()
    applyDeposits(res.data.items || [])
  } catch (err: unknown) {
    // A background refresh that fails is retried on the next tick; only a
    // refresh the user asked for reports the error.
    if (manual) appStore.showError(extractI18nErrorMessage(err, t, 'cryptoDeposit.errors', t('common.error')))
  } finally {
    if (manual) refreshing.value = false
  }
}

function schedulePoll(delay?: number) {
  if (disposed) return
  if (pollTimer) clearTimeout(pollTimer)
  const waiting = deposits.value.some((item) => item.status === 'confirming')
  pollTimer = setTimeout(async () => {
    if (typeof document === 'undefined' || !document.hidden) await loadDeposits()
    schedulePoll()
  }, delay ?? (waiting ? POLL_ACTIVE_MS : POLL_IDLE_MS))
}

function onVisibilityChange() {
  if (typeof document !== 'undefined' && !document.hidden) schedulePoll(0)
}

async function submitLookup() {
  if (!lookupHash.value || lookingUp.value) return
  lookingUp.value = true
  lookupMessage.value = ''
  try {
    const res = await cryptoDepositAPI.lookup(lookupHash.value)
    lookupOk.value = res.data.status === 'found'
    lookupMessage.value = t('cryptoDeposit.lookup.' + res.data.status)
    if (lookupOk.value) {
      lookupHash.value = ''
      await loadDeposits()
      schedulePoll(POLL_ACTIVE_MS)
    }
  } catch (err: unknown) {
    lookupOk.value = false
    lookupMessage.value = extractI18nErrorMessage(err, t, 'cryptoDeposit.errors', t('common.error'))
  } finally {
    lookingUp.value = false
  }
}

onMounted(async () => {
  await loadDeposits()
  schedulePoll()
  if (typeof document !== 'undefined') document.addEventListener('visibilitychange', onVisibilityChange)
})

onBeforeUnmount(() => {
  disposed = true
  if (pollTimer) clearTimeout(pollTimer)
  if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisibilityChange)
})
</script>
