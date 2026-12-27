<template>
  <div data-testid="crypto-deposit-settings">
    <div v-if="loading" class="flex items-center justify-center py-12">
      <LoadingSpinner />
    </div>
    <form v-else-if="form" class="space-y-8" @submit.prevent="save">
      <!-- Basics -->
      <section>
        <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.settings.basic') }}</h3>
        <div class="mt-3 flex items-center justify-between rounded-xl border border-gray-200 px-4 py-3 dark:border-dark-600">
          <div>
            <p class="text-sm font-medium text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.settings.enabled') }}</p>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.settings.enabledHint') }}</p>
          </div>
          <Toggle v-model="form.enabled" data-testid="crypto-deposit-enabled" />
        </div>
        <div class="mt-4 grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.creditRate') }}</span>
            <input v-model.trim="form.credit_rate" type="text" inputmode="decimal" class="input" data-testid="crypto-deposit-rate-input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.creditRateHint', { rate: form.credit_rate || '0' }) }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.minDeposit') }}</span>
            <input v-model.trim="form.min_deposit" type="text" inputmode="decimal" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.minDepositHint') }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.scanInterval') }}</span>
            <input v-model.number="form.scan_interval_seconds" type="number" min="3" max="300" step="1" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.scanIntervalHint') }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.addressLimit') }}</span>
            <input v-model.number="form.address_daily_limit" type="number" min="1" step="1" class="input" data-testid="crypto-deposit-address-limit" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.addressLimitHint') }}</span>
          </label>
        </div>
      </section>

      <!-- Networks -->
      <section v-for="option in options" :key="option.chain">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <h3 class="flex items-center gap-2 text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('cryptoDeposit.admin.settings.network') }}
            <span class="inline-flex items-center gap-1.5 rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-xs font-semibold text-amber-700 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
              <span class="h-1.5 w-1.5 rounded-full bg-amber-500"></span>
              {{ option.name }} · {{ option.standard }}
            </span>
          </h3>
          <Toggle v-model="chainOf(option).enabled" />
        </div>
        <div class="mt-3 grid grid-cols-1 gap-4 sm:grid-cols-3">
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.confirmations') }}</span>
            <input v-model.number="chainOf(option).confirmations" type="number" min="1" step="1" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.confirmationsHint', { count: option.default_confirmations }) }}</span>
          </label>
          <div class="sm:col-span-2">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.tokens') }}</span>
            <div class="flex flex-wrap gap-3 pt-1.5">
              <label v-for="token in option.tokens" :key="token.symbol" class="inline-flex cursor-pointer items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
                <input
                  type="checkbox"
                  class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
                  :checked="chainOf(option).tokens.includes(token.symbol)"
                  @change="toggleToken(option, token.symbol, ($event.target as HTMLInputElement).checked)"
                />
                {{ token.symbol }}
                <span class="font-mono text-xs text-gray-400">{{ shortHash(token.contract) }}</span>
              </label>
            </div>
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.tokensHint') }}</span>
          </div>
        </div>
        <div class="mt-4">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="input-label mb-0">{{ t('cryptoDeposit.admin.settings.rpc') }}</span>
            <div class="flex items-center gap-2">
              <button type="button" class="btn btn-secondary btn-sm" @click="restoreDefaultRPC(option)">
                {{ t('cryptoDeposit.admin.settings.rpcDefault') }}
              </button>
              <button type="button" class="btn btn-secondary btn-sm gap-1.5" :disabled="probing === option.chain" @click="probe(option)">
                <Icon name="bolt" size="sm" :class="probing === option.chain ? 'animate-pulse' : ''" />
                {{ t('cryptoDeposit.admin.settings.rpcTest') }}
              </button>
            </div>
          </div>
          <textarea
            v-model="rpcText[option.chain]"
            rows="6"
            spellcheck="false"
            class="input mt-1.5 font-mono text-xs leading-relaxed"
            :placeholder="option.default_rpc.join('\n')"
            data-testid="crypto-deposit-rpc"
          ></textarea>
          <span class="input-hint">{{ t('cryptoDeposit.admin.settings.rpcHint') }}</span>
          <ul v-if="probes[option.chain]?.length" class="mt-2 divide-y divide-gray-100 rounded-xl border border-gray-200 dark:divide-dark-700 dark:border-dark-600" data-testid="crypto-deposit-probes">
            <li v-for="probeRow in probes[option.chain]" :key="probeRow.host" class="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-xs">
              <span :class="['badge', probeRow.ok ? 'badge-success' : 'badge-danger']">
                {{ probeRow.ok ? t('cryptoDeposit.admin.settings.rpcOk') : t('cryptoDeposit.admin.settings.rpcFail') }}
              </span>
              <span class="font-mono text-gray-900 dark:text-white">{{ probeRow.host }}</span>
              <template v-if="probeRow.ok">
                <span
                  :class="['badge', probeRow.can_scan ? 'badge-success' : 'badge-gray']"
                  :title="probeRow.can_scan ? t('cryptoDeposit.admin.settings.rpcCanScanHint') : (probeRow.scan_error || '')"
                  :data-testid="probeRow.can_scan ? 'crypto-deposit-probe-scan' : 'crypto-deposit-probe-confirm-only'"
                >
                  {{ probeRow.can_scan ? t('cryptoDeposit.admin.settings.rpcCanScan') : t('cryptoDeposit.admin.settings.rpcConfirmOnly') }}
                </span>
                <span class="text-gray-500 dark:text-gray-400">
                  {{ t('cryptoDeposit.admin.settings.rpcHead', { block: probeRow.head.toLocaleString('en-US'), ms: probeRow.latency_ms }) }}
                </span>
              </template>
              <span v-else class="min-w-0 break-all text-red-500 dark:text-red-400">{{ probeRow.error }}</span>
            </li>
          </ul>
          <p v-if="probes[option.chain]?.length && distinctHealthyOperators(option.chain) < 2" class="mt-2 text-xs text-amber-600 dark:text-amber-300">
            {{ t('cryptoDeposit.admin.settings.rpcNeedTwo') }}
          </p>
          <p v-else-if="probes[option.chain]?.length && scanCapableCount(option.chain) === 0" class="mt-2 text-xs text-red-600 dark:text-red-400" data-testid="crypto-deposit-probe-no-scanner">
            {{ t('cryptoDeposit.admin.settings.rpcNoScanner') }}
          </p>
          <p v-else-if="probes[option.chain]?.length && scanCapableCount(option.chain) === 1" class="mt-2 text-xs text-amber-600 dark:text-amber-300" data-testid="crypto-deposit-probe-one-scanner">
            {{ t('cryptoDeposit.admin.settings.rpcOneScanner') }}
          </p>
        </div>
      </section>

      <!-- Forwarding -->
      <section>
        <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.settings.sweep') }}</h3>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.settings.sweepHint') }}</p>
        <div class="mt-3 flex items-center justify-between rounded-xl border border-gray-200 px-4 py-3 dark:border-dark-600">
          <div>
            <p class="text-sm font-medium text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.settings.sweepAuto') }}</p>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.settings.sweepAutoHint') }}</p>
          </div>
          <Toggle v-model="form.sweep.auto" />
        </div>
        <div class="mt-4 grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.sweepMin') }}</span>
            <input v-model.trim="form.sweep.min_amount" type="text" inputmode="decimal" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.sweepMinHint') }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.sweepMaxFee', { symbol: nativeSymbol }) }}</span>
            <input v-model.trim="form.sweep.max_fee_native" type="text" inputmode="decimal" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.sweepMaxFeeHint') }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.sweepDaily') }}</span>
            <input v-model.number="form.sweep.daily_tx_limit" type="number" min="1" step="1" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.sweepDailyHint') }}</span>
          </label>
          <label class="block">
            <span class="input-label">{{ t('cryptoDeposit.admin.settings.lowGas', { symbol: nativeSymbol }) }}</span>
            <input v-model.trim="form.sweep.low_gas_alert" type="text" inputmode="decimal" class="input" />
            <span class="input-hint">{{ t('cryptoDeposit.admin.settings.lowGasHint') }}</span>
          </label>
        </div>
      </section>

      <div class="flex flex-wrap items-center gap-3 border-t border-gray-100 pt-5 dark:border-dark-700">
        <button type="submit" class="btn btn-primary px-6" :disabled="saving" data-testid="crypto-deposit-save">
          <span v-if="saving" class="h-4 w-4 animate-spin rounded-full border-2 border-white border-t-transparent"></span>
          <span v-else>{{ t('common.save') }}</span>
        </button>
        <button type="button" class="btn btn-secondary" :disabled="saving" @click="load">{{ t('common.reset') }}</button>
        <p v-if="error" class="min-w-0 flex-1 break-words text-sm text-red-600 dark:text-red-400" data-testid="crypto-deposit-settings-error">{{ error }}</p>
      </div>

      <!-- Tools -->
      <section class="rounded-xl border border-gray-200 p-4 dark:border-dark-600">
        <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.settings.rescan') }}</h3>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.settings.rescanHint') }}</p>
        <div class="mt-3 flex flex-wrap items-center gap-2">
          <input v-model.number="rescanBlocks" type="number" min="1" max="1000000" step="1" class="input w-40" />
          <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.settings.rescanUnit') }}</span>
          <button type="button" class="btn btn-secondary" :disabled="rescanning || !(rescanBlocks > 0)" @click="rescan">
            {{ t('cryptoDeposit.admin.settings.rescanButton') }}
          </button>
        </div>
        <div v-if="rescanRemaining > 0" class="mt-3 flex flex-wrap items-center gap-2 text-sm text-gray-700 dark:text-gray-300" data-testid="crypto-deposit-rescan-running">
          <span>{{ t('cryptoDeposit.admin.settings.rescanRunning', { count: rescanRemaining.toLocaleString('en-US') }) }}</span>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="rescanning" data-testid="crypto-deposit-rescan-cancel" @click="cancelRescan">
            {{ t('cryptoDeposit.admin.settings.rescanCancel') }}
          </button>
        </div>
      </section>
    </form>
    <TotpStepUpDialog :controller="stepUp" />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminCryptoDepositAPI } from '@/api/admin/cryptoDeposit'
import type {
  CryptoChainConfig,
  CryptoChainOption,
  CryptoDepositConfig,
  CryptoEndpointProbe,
} from '@/api/admin/cryptoDeposit'
import { extractApiErrorMessage } from '@/utils/apiError'
import { isStepUpCancelled, useStepUp } from '@/composables/useStepUp'
import { shortHash } from '@/components/payment/cryptoDeposit'
import Icon from '@/components/icons/Icon.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Toggle from '@/components/common/Toggle.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'

withDefaults(defineProps<{
  /** Blocks of a requested rescan that are still to be read. */
  rescanRemaining?: number
}>(), { rescanRemaining: 0 })

const emit = defineEmits<{
  /** Settings were saved, a rescan was started or cancelled: status figures are stale. */
  (e: 'changed'): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const stepUp = useStepUp()

const loading = ref(true)
const saving = ref(false)
const error = ref('')
const form = ref<CryptoDepositConfig | null>(null)
const options = ref<CryptoChainOption[]>([])
/** RPC lists are edited as text, one endpoint per line. */
const rpcText = reactive<Record<string, string>>({})
const probes = reactive<Record<string, CryptoEndpointProbe[]>>({})
const probing = ref('')
const rescanBlocks = ref(2000)
const rescanning = ref(false)

const nativeSymbol = computed(() => options.value[0]?.native_symbol || 'BNB')

function chainOf(option: CryptoChainOption): CryptoChainConfig {
  const config = form.value as CryptoDepositConfig
  if (!config.chains[option.chain]) {
    config.chains[option.chain] = {
      enabled: false,
      rpc: [...option.default_rpc],
      confirmations: option.default_confirmations,
      tokens: option.tokens.slice(0, 1).map((token) => token.symbol),
    }
  }
  return config.chains[option.chain]
}

function parseRPC(text: string): string[] {
  return (text || '').split(/[\s,]+/).map((line) => line.trim()).filter(Boolean)
}

function apply(config: CryptoDepositConfig, chainOptions: CryptoChainOption[]) {
  const copy: CryptoDepositConfig = JSON.parse(JSON.stringify(config))
  copy.chains = copy.chains || {}
  form.value = copy
  options.value = chainOptions
  for (const option of chainOptions) {
    rpcText[option.chain] = (chainOf(option).rpc || []).join('\n')
  }
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const res = await adminCryptoDepositAPI.getConfig()
    apply(res.data.config, res.data.options || [])
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    loading.value = false
  }
}

function toggleToken(option: CryptoChainOption, symbol: string, checked: boolean) {
  const chain = chainOf(option)
  const selected = new Set(chain.tokens)
  if (checked) selected.add(symbol)
  else selected.delete(symbol)
  // Keep the registry's order whatever order the boxes were ticked in.
  chain.tokens = option.tokens.map((token) => token.symbol).filter((s) => selected.has(s))
}

function restoreDefaultRPC(option: CryptoChainOption) {
  rpcText[option.chain] = option.default_rpc.join('\n')
}

function distinctHealthyOperators(chain: string): number {
  return new Set((probes[chain] || []).filter((row) => row.ok).map((row) => row.operator)).size
}

function scanCapableCount(chain: string): number {
  return (probes[chain] || []).filter((row) => row.ok && row.can_scan).length
}

async function probe(option: CryptoChainOption) {
  probing.value = option.chain
  try {
    const res = await adminCryptoDepositAPI.probeRPC(option.chain, parseRPC(rpcText[option.chain]))
    probes[option.chain] = res.data.items || []
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    probing.value = ''
  }
}

async function save() {
  if (!form.value || saving.value) return
  const payload: CryptoDepositConfig = JSON.parse(JSON.stringify(form.value))
  for (const option of options.value) {
    if (payload.chains[option.chain]) payload.chains[option.chain].rpc = parseRPC(rpcText[option.chain])
  }
  saving.value = true
  error.value = ''
  try {
    await stepUp.run(async () => {
      const res = await adminCryptoDepositAPI.updateConfig(payload)
      apply(res.data, options.value)
    })
    appStore.showSuccess(t('cryptoDeposit.admin.settings.saved'))
    emit('changed')
  } catch (err: unknown) {
    // The server's reason is shown as is: these are money settings and the
    // admin has to see exactly which value was refused.
    if (!isStepUpCancelled(err)) error.value = extractApiErrorMessage(err, t('common.error'))
  } finally {
    saving.value = false
  }
}

async function rescan() {
  const chain = options.value[0]?.chain
  if (!chain || rescanning.value) return
  rescanning.value = true
  try {
    const res = await adminCryptoDepositAPI.rescan(chain, Math.round(rescanBlocks.value))
    appStore.showSuccess(t('cryptoDeposit.admin.settings.rescanDone', { block: res.data.from_block.toLocaleString('en-US') }))
    emit('changed')
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    rescanning.value = false
  }
}

async function cancelRescan() {
  const chain = options.value[0]?.chain
  if (!chain || rescanning.value) return
  rescanning.value = true
  try {
    await adminCryptoDepositAPI.cancelRescan(chain)
    appStore.showSuccess(t('cryptoDeposit.admin.settings.rescanCancelled'))
    emit('changed')
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    rescanning.value = false
  }
}

onMounted(load)
</script>
