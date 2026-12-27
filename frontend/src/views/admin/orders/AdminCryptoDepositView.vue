<template>
  <AppLayout>
    <div class="space-y-6">
      <div v-if="statusLoading && !status" class="flex items-center justify-center py-16">
        <LoadingSpinner />
      </div>

      <template v-else-if="status">
        <!-- Not set up -->
        <div
          v-if="!status.configured"
          class="flex items-start gap-3 rounded-xl border border-amber-200 bg-amber-50 px-4 py-3 dark:border-amber-500/30 dark:bg-amber-500/10"
          data-testid="crypto-admin-not-configured"
        >
          <Icon name="exclamationTriangle" size="md" class="mt-0.5 shrink-0 text-amber-500" />
          <div class="min-w-0">
            <p class="text-sm font-semibold text-amber-900 dark:text-amber-100">{{ t('cryptoDeposit.admin.notConfigured.title') }}</p>
            <p class="mt-0.5 text-sm leading-relaxed text-amber-800 dark:text-amber-200">{{ t('cryptoDeposit.admin.notConfigured.desc') }}</p>
            <p v-if="status.config_error" class="mt-1 break-words font-mono text-xs text-amber-700 dark:text-amber-300">{{ status.config_error }}</p>
          </div>
        </div>

        <!-- Totals -->
        <div class="grid grid-cols-2 gap-4 lg:grid-cols-4">
          <div class="card p-4" data-testid="crypto-admin-stat-today">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.stats.today') }}</p>
            <p class="mt-1 text-2xl font-bold text-gray-900 dark:text-white">{{ formatToken(status.stats.today_amount, 2) }} <span class="text-sm font-medium text-gray-400">USDT</span></p>
            <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.admin.stats.count', { count: status.stats.today_count }) }}</p>
          </div>
          <div class="card p-4">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.stats.total') }}</p>
            <p class="mt-1 text-2xl font-bold text-gray-900 dark:text-white">{{ formatToken(status.stats.total_amount, 2) }} <span class="text-sm font-medium text-gray-400">USDT</span></p>
            <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">
              {{ t('cryptoDeposit.admin.stats.totalHint', { count: status.stats.deposit_count, credit: formatCredit(status.stats.total_credit) }) }}
            </p>
          </div>
          <div class="card p-4">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.stats.unswept') }}</p>
            <p :class="['mt-1 text-2xl font-bold', Number(status.stats.unswept_amount) > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-gray-900 dark:text-white']">
              {{ formatToken(status.stats.unswept_amount, 2) }} <span class="text-sm font-medium text-gray-400">USDT</span>
            </p>
            <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.admin.stats.unsweptHint') }}</p>
          </div>
          <div class="card p-4">
            <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.stats.swept') }}</p>
            <p class="mt-1 text-2xl font-bold text-gray-900 dark:text-white">{{ formatToken(status.stats.swept_amount, 2) }} <span class="text-sm font-medium text-gray-400">USDT</span></p>
            <p class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">
              {{ t('cryptoDeposit.admin.stats.sweptHint', { fee: trimDecimals(status.stats.sweep_fees, 6), symbol: chain?.native_symbol || 'BNB' }) }}
            </p>
          </div>
        </div>

        <!-- Health -->
        <div class="card overflow-hidden">
          <div class="flex flex-wrap items-center gap-3 border-b border-gray-100 px-5 py-3.5 dark:border-dark-700">
            <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('cryptoDeposit.admin.health.title') }}</h2>
            <span :class="['badge', status.enabled ? 'badge-success' : 'badge-gray']" data-testid="crypto-admin-enabled">
              {{ status.enabled ? t('cryptoDeposit.admin.health.on') : t('cryptoDeposit.admin.health.off') }}
            </span>
            <span v-if="chain" class="inline-flex items-center gap-1.5 rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-xs font-semibold text-amber-700 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300">
              <span class="h-1.5 w-1.5 rounded-full bg-amber-500"></span>
              {{ chain.name }} · {{ chain.standard }}
            </span>
            <span class="text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.admin.health.rate', { rate: trimDecimals(status.credit_rate, 4) }) }}</span>
            <button class="btn btn-secondary btn-sm ml-auto" :disabled="statusLoading" :title="t('common.refresh')" @click="loadStatus">
              <Icon name="refresh" size="sm" :class="statusLoading ? 'animate-spin' : ''" />
            </button>
          </div>

          <dl class="grid grid-cols-1 divide-y divide-gray-100 dark:divide-dark-700 lg:grid-cols-2 lg:divide-x lg:divide-y-0">
            <div class="divide-y divide-gray-100 dark:divide-dark-700">
              <!-- Contract check -->
              <div class="px-5 py-3.5">
                <dt class="flex items-center justify-between gap-3">
                  <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.health.contract') }}</span>
                  <span v-if="!status.configured" class="badge badge-gray">{{ t('cryptoDeposit.admin.health.notSet') }}</span>
                  <span v-else-if="chain?.hub.verified" class="badge badge-success" data-testid="crypto-admin-verified">{{ t('cryptoDeposit.admin.health.verified') }}</span>
                  <span v-else class="badge badge-danger" data-testid="crypto-admin-unverified">{{ t('cryptoDeposit.admin.health.unverified') }}</span>
                </dt>
                <dd v-if="status.hub" class="mt-1.5">
                  <AddressLine :address="status.hub" :explorer="chain?.explorer_address" />
                </dd>
                <dd v-if="hubProblems.length" class="mt-1.5 space-y-0.5">
                  <p v-for="problem in hubProblems" :key="problem" class="text-xs text-red-600 dark:text-red-400">· {{ problem }}</p>
                </dd>
                <dd v-if="chain && hubCheckedAt" class="mt-1 text-xs text-gray-400 dark:text-gray-500">
                  {{ t('cryptoDeposit.admin.health.checkedAt', { time: hubCheckedAt }) }}
                </dd>
              </div>
              <!-- Cold wallet -->
              <div class="px-5 py-3.5">
                <dt class="flex items-center justify-between gap-3">
                  <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.health.treasury') }}</span>
                  <span class="text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.admin.health.treasuryHint') }}</span>
                </dt>
                <dd class="mt-1.5">
                  <AddressLine v-if="status.treasury" :address="status.treasury" :explorer="chain?.explorer_address" />
                  <span v-else class="text-sm text-gray-400">—</span>
                </dd>
              </div>
            </div>

            <div class="divide-y divide-gray-100 dark:divide-dark-700">
              <!-- Gas wallet -->
              <div class="px-5 py-3.5">
                <dt class="flex items-center justify-between gap-3">
                  <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.health.operator') }}</span>
                  <span v-if="!status.operator" class="badge badge-gray">{{ t('cryptoDeposit.admin.health.notSet') }}</span>
                  <span v-else-if="chain?.low_gas" class="badge badge-danger" data-testid="crypto-admin-low-gas">{{ t('cryptoDeposit.admin.health.lowGas') }}</span>
                  <span v-else-if="chain && !chain.hub.sweepable" class="badge badge-warning">{{ t('cryptoDeposit.admin.health.cannotSweep') }}</span>
                  <span v-else class="badge badge-success">{{ t('cryptoDeposit.admin.health.ready') }}</span>
                </dt>
                <dd v-if="status.operator" class="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1">
                  <AddressLine :address="status.operator" :explorer="chain?.explorer_address" />
                  <span v-if="chain?.operator_balance" class="text-sm font-semibold text-gray-900 dark:text-white">
                    {{ trimDecimals(chain.operator_balance, 5) }} {{ chain.native_symbol }}
                  </span>
                </dd>
                <dd v-else class="mt-1 text-xs leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.health.operatorMissing') }}</dd>
              </div>
              <!-- Scanner -->
              <div class="px-5 py-3.5">
                <dt class="flex items-center justify-between gap-3">
                  <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.health.scan') }}</span>
                  <span v-if="!chain || !chain.cursor" class="badge badge-gray">{{ t('cryptoDeposit.admin.health.scanIdle') }}</span>
                  <span v-else-if="chain.scan_stale" class="badge badge-danger" data-testid="crypto-admin-scan-stale">{{ t('cryptoDeposit.admin.health.scanStale') }}</span>
                  <span v-else class="badge badge-success">{{ t('cryptoDeposit.admin.health.scanOk') }}</span>
                </dt>
                <dd v-if="chain && chain.cursor" class="mt-1.5 text-sm text-gray-900 dark:text-white">
                  {{ t('cryptoDeposit.admin.health.scanAt', { cursor: chain.cursor.toLocaleString('en-US'), lag: chain.lag.toLocaleString('en-US') }) }}
                </dd>
                <dd v-if="chain && chain.cursor" class="mt-0.5 text-xs text-gray-400 dark:text-gray-500">
                  {{ t('cryptoDeposit.admin.health.scannedAt', { time: formatOrderDateTime(chain.scanned_at) }) }}
                  <template v-if="status.stats.confirming_count > 0">
                    · {{ t('cryptoDeposit.admin.health.confirming', { count: status.stats.confirming_count }) }}
                  </template>
                  <template v-if="chain.rescan_remaining > 0">
                    · {{ t('cryptoDeposit.admin.health.rescanning', { count: chain.rescan_remaining.toLocaleString('en-US') }) }}
                  </template>
                </dd>
              </div>
            </div>
          </dl>
        </div>

        <!-- Tabs -->
        <div class="flex space-x-1 rounded-xl bg-gray-100 p-1 dark:bg-dark-800">
          <button
            v-for="tab in tabs"
            :key="tab.key"
            class="flex-1 rounded-lg px-4 py-2 text-sm font-medium transition-all"
            :class="activeTab === tab.key ? 'bg-white text-gray-900 shadow dark:bg-dark-700 dark:text-white' : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-300'"
            :data-testid="`crypto-admin-tab-${tab.key}`"
            @click="activeTab = tab.key"
          >{{ tab.label }}</button>
        </div>

        <!-- Deposits -->
        <template v-if="activeTab === 'deposits'">
          <div class="card p-4">
            <div class="flex flex-wrap items-center gap-3">
              <div class="flex-1 sm:max-w-72">
                <input v-model.trim="depositSearch" type="text" class="input" :placeholder="t('cryptoDeposit.admin.deposits.search')" @input="debounceDeposits" />
              </div>
              <Select v-model="depositStatus" :options="depositStatusOptions" class="w-40" @change="reloadDeposits" />
              <div class="flex flex-1 flex-wrap items-center justify-end gap-2">
                <button class="btn btn-secondary gap-1.5" @click="openLookup">
                  <Icon name="search" size="sm" />
                  {{ t('cryptoDeposit.admin.deposits.lookup') }}
                </button>
                <button class="btn btn-secondary" :disabled="depositsLoading" :title="t('common.refresh')" @click="loadDeposits">
                  <Icon name="refresh" size="md" :class="depositsLoading ? 'animate-spin' : ''" />
                </button>
              </div>
            </div>
          </div>
          <DataTable :columns="depositColumns" :data="deposits" :loading="depositsLoading">
            <template #cell-detected_at="{ value }">
              <span class="whitespace-nowrap text-xs text-gray-500 dark:text-gray-400">{{ formatOrderDateTime(value) }}</span>
            </template>
            <template #cell-user_email="{ value, row }">
              <div class="text-sm">
                <span class="text-gray-900 dark:text-white">{{ value || '#' + row.user_id }}</span>
                <span v-if="value" class="ml-1 text-xs text-gray-400">#{{ row.user_id }}</span>
              </div>
            </template>
            <template #cell-amount="{ value, row }">
              <span class="whitespace-nowrap text-sm font-medium text-gray-900 dark:text-white">{{ formatToken(value) }} <span class="text-xs font-normal text-gray-400">{{ row.token }}</span></span>
            </template>
            <template #cell-status="{ row }">
              <div class="flex flex-col items-start gap-0.5">
                <span :class="['badge', depositBadge(row.status)]">{{ t('cryptoDeposit.status.' + row.status) }}</span>
                <span v-if="row.status === 'confirming'" class="text-xs text-gray-400">{{ Math.min(row.confirmations, row.required_confirmations) }}/{{ row.required_confirmations }}</span>
                <!-- The note explains why a deposit is still waiting or was dropped; other states speak for themselves. -->
                <span v-if="row.note && (row.status === 'confirming' || row.status === 'dropped')" class="max-w-[14rem] truncate text-xs text-red-500 dark:text-red-400" :title="row.note">{{ row.note }}</span>
              </div>
            </template>
            <template #cell-credit_amount="{ value, row }">
              <div v-if="value" class="text-sm">
                <span class="font-medium text-green-600 dark:text-green-400">+${{ formatCredit(value) }}</span>
                <span v-if="row.credit_rate" class="ml-1 text-xs text-gray-400">×{{ trimDecimals(row.credit_rate, 4) }}</span>
              </div>
              <span v-else class="text-sm text-gray-300 dark:text-dark-500">—</span>
            </template>
            <template #cell-swept="{ value, row }">
              <span v-if="row.status !== 'credited' && row.status !== 'below_min'" class="text-sm text-gray-300 dark:text-dark-500">—</span>
              <span v-else :class="['badge', value ? 'badge-success' : 'badge-warning']">
                {{ value ? t('cryptoDeposit.admin.deposits.swept') : t('cryptoDeposit.admin.deposits.unswept') }}
              </span>
            </template>
            <template #cell-tx_hash="{ value, row }">
              <a :href="row.explorer_url" target="_blank" rel="noopener noreferrer" class="inline-flex items-center gap-1 whitespace-nowrap font-mono text-xs text-primary-600 hover:underline dark:text-primary-400" :title="value">
                {{ shortHash(value) }}
                <Icon name="externalLink" size="xs" />
              </a>
            </template>
          </DataTable>
          <Pagination v-if="depositPage.total > 0" :page="depositPage.page" :total="depositPage.total" :page-size="depositPage.page_size" @update:page="onDepositPage" @update:pageSize="onDepositPageSize" />
        </template>

        <!-- Forwarding -->
        <template v-else-if="activeTab === 'sweeps'">
          <div class="card p-4">
            <div class="flex flex-wrap items-center gap-3">
              <p class="min-w-0 flex-1 text-sm leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.sweeps.desc') }}</p>
              <button class="btn btn-primary gap-1.5" :disabled="sweeping || !canSweep" :title="canSweep ? '' : t('cryptoDeposit.admin.sweeps.unavailable')" data-testid="crypto-admin-sweep-now" @click="sweepNow">
                <Icon name="arrowUp" size="sm" />
                {{ t('cryptoDeposit.admin.sweeps.now') }}
              </button>
              <button class="btn btn-secondary" :disabled="sweepsLoading" :title="t('common.refresh')" @click="loadSweeps">
                <Icon name="refresh" size="md" :class="sweepsLoading ? 'animate-spin' : ''" />
              </button>
            </div>
          </div>
          <DataTable :columns="sweepColumns" :data="sweeps" :loading="sweepsLoading">
            <template #cell-created_at="{ value }">
              <span class="whitespace-nowrap text-xs text-gray-500 dark:text-gray-400">{{ formatOrderDateTime(value) }}</span>
            </template>
            <template #cell-address="{ value, row }">
              <span class="whitespace-nowrap font-mono text-xs text-gray-700 dark:text-gray-300" :title="value">{{ shortHash(value, 8, 6) }}</span>
              <span class="ml-1 text-xs text-gray-400">#{{ row.index }}</span>
            </template>
            <template #cell-amount="{ value, row }">
              <span class="whitespace-nowrap text-sm font-medium text-gray-900 dark:text-white">{{ formatToken(value) }} <span class="text-xs font-normal text-gray-400">{{ row.token }}</span></span>
            </template>
            <template #cell-status="{ value, row }">
              <div class="flex flex-col items-start gap-0.5">
                <span :class="['badge', sweepBadge(value)]">{{ t('cryptoDeposit.admin.sweeps.status.' + value) }}</span>
                <span v-if="row.note" class="max-w-[16rem] truncate text-xs text-red-500 dark:text-red-400" :title="row.note">{{ row.note }}</span>
              </div>
            </template>
            <template #cell-fee="{ value, row }">
              <span v-if="value" class="whitespace-nowrap text-xs text-gray-600 dark:text-gray-300">{{ trimDecimals(value, 7) }} {{ row.fee_symbol }}</span>
              <span v-else class="text-sm text-gray-300 dark:text-dark-500">—</span>
            </template>
            <template #cell-tx_hash="{ value, row }">
              <a v-if="value" :href="row.explorer_url" target="_blank" rel="noopener noreferrer" class="inline-flex items-center gap-1 whitespace-nowrap font-mono text-xs text-primary-600 hover:underline dark:text-primary-400" :title="value">
                {{ shortHash(value) }}
                <Icon name="externalLink" size="xs" />
              </a>
              <span v-else class="text-sm text-gray-300 dark:text-dark-500">—</span>
            </template>
          </DataTable>
          <Pagination v-if="sweepPage.total > 0" :page="sweepPage.page" :total="sweepPage.total" :page-size="sweepPage.page_size" @update:page="onSweepPage" @update:pageSize="onSweepPageSize" />
        </template>

        <!-- Addresses -->
        <template v-else-if="activeTab === 'addresses'">
          <div class="card p-4">
            <div class="flex flex-wrap items-center gap-3">
              <div class="flex-1 sm:max-w-72">
                <input v-model.trim="addressSearch" type="text" class="input" :placeholder="t('cryptoDeposit.admin.addresses.search')" @input="debounceAddresses" />
              </div>
              <p class="text-xs text-gray-400 dark:text-gray-500">{{ t('cryptoDeposit.admin.addresses.total', { count: status.stats.address_count }) }}</p>
              <div class="flex flex-1 justify-end">
                <button class="btn btn-secondary" :disabled="addressesLoading" :title="t('common.refresh')" @click="loadAddresses">
                  <Icon name="refresh" size="md" :class="addressesLoading ? 'animate-spin' : ''" />
                </button>
              </div>
            </div>
          </div>
          <DataTable :columns="addressColumns" :data="addresses" :loading="addressesLoading">
            <template #cell-user_email="{ value, row }">
              <div class="text-sm">
                <span class="text-gray-900 dark:text-white">{{ value || '#' + row.user_id }}</span>
                <span v-if="value" class="ml-1 text-xs text-gray-400">#{{ row.user_id }}</span>
              </div>
            </template>
            <template #cell-address="{ value, row }">
              <div class="flex items-center gap-2">
                <AddressLine :address="value" :explorer="chain?.explorer_address" />
                <span v-if="!row.current" class="badge badge-gray" :title="t('cryptoDeposit.admin.addresses.oldHint')">{{ t('cryptoDeposit.admin.addresses.old') }}</span>
              </div>
            </template>
            <template #cell-deposit_count="{ value }">
              <span class="text-sm text-gray-700 dark:text-gray-300">{{ value }}</span>
            </template>
            <template #cell-total_credited="{ value }">
              <span class="whitespace-nowrap text-sm font-medium text-gray-900 dark:text-white">{{ formatToken(value, 2) }}</span>
            </template>
            <template #cell-unswept="{ value }">
              <span :class="['whitespace-nowrap text-sm', Number(value) > 0 ? 'font-medium text-amber-600 dark:text-amber-400' : 'text-gray-400']">{{ formatToken(value, 2) }}</span>
            </template>
            <template #cell-created_at="{ value }">
              <span class="whitespace-nowrap text-xs text-gray-500 dark:text-gray-400">{{ formatOrderDateTime(value) }}</span>
            </template>
          </DataTable>
          <Pagination v-if="addressPage.total > 0" :page="addressPage.page" :total="addressPage.total" :page-size="addressPage.page_size" @update:page="onAddressPage" @update:pageSize="onAddressPageSize" />
        </template>

        <!-- Settings -->
        <div v-else class="card p-6">
          <CryptoDepositSettings :rescan-remaining="chain?.rescan_remaining ?? 0" @changed="loadStatus" />
        </div>
      </template>
    </div>

    <!-- Record a transaction by hash -->
    <BaseDialog :show="lookupOpen" :title="t('cryptoDeposit.admin.deposits.lookup')" @close="lookupOpen = false">
      <div class="space-y-3">
        <p class="text-sm leading-relaxed text-gray-500 dark:text-gray-400">{{ t('cryptoDeposit.admin.deposits.lookupDesc') }}</p>
        <form class="flex gap-2" @submit.prevent="submitLookup">
          <input v-model.trim="lookupHash" type="text" class="input flex-1 font-mono text-sm" :placeholder="t('cryptoDeposit.lookup.placeholder')" autocomplete="off" spellcheck="false" />
          <button type="submit" class="btn btn-primary shrink-0 px-5" :disabled="!lookupHash || lookingUp">
            <span v-if="lookingUp" class="h-4 w-4 animate-spin rounded-full border-2 border-white border-t-transparent"></span>
            <span v-else>{{ t('cryptoDeposit.lookup.button') }}</span>
          </button>
        </form>
        <p v-if="lookupMessage" :class="['rounded-lg px-3 py-2 text-sm', lookupOk ? 'bg-green-50 text-green-700 dark:bg-green-500/10 dark:text-green-300' : 'bg-gray-50 text-gray-700 dark:bg-dark-800 dark:text-gray-300']">
          {{ lookupMessage }}
        </p>
      </div>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, defineComponent, h, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { useClipboard } from '@/composables/useClipboard'
import { adminCryptoDepositAPI } from '@/api/admin/cryptoDeposit'
import type {
  CryptoAdminDeposit,
  CryptoAdminStatus,
  CryptoDepositAddress,
  CryptoSweep,
  CryptoSweepStatus,
} from '@/api/admin/cryptoDeposit'
import type { CryptoDepositStatus } from '@/api/cryptoDeposit'
import type { Column } from '@/components/common/types'
import { extractApiErrorMessage, extractI18nErrorMessage } from '@/utils/apiError'
import { formatOrderDateTime } from '@/components/payment/orderUtils'
import { formatCredit, formatToken, shortHash, trimDecimals } from '@/components/payment/cryptoDeposit'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DataTable from '@/components/common/DataTable.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Pagination from '@/components/common/Pagination.vue'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'
import CryptoDepositSettings from '@/components/admin/payment/CryptoDepositSettings.vue'

type TabKey = 'deposits' | 'sweeps' | 'addresses' | 'settings'

const { t } = useI18n()
const appStore = useAppStore()
const { copyToClipboard } = useClipboard()

/** An address: shortened, copyable, linked to the block explorer. */
const AddressLine = defineComponent({
  props: {
    address: { type: String, required: true },
    explorer: { type: String, default: '' },
  },
  setup(props) {
    return () =>
      h('span', { class: 'inline-flex items-center gap-1.5' }, [
        h('span', { class: 'font-mono text-xs text-gray-900 dark:text-gray-100', title: props.address }, shortHash(props.address, 10, 8)),
        h('button', {
          type: 'button',
          class: 'rounded p-0.5 text-gray-400 hover:text-primary-600 dark:hover:text-primary-400',
          title: t('common.copy'),
          onClick: () => { void copyToClipboard(props.address) },
        }, [h(Icon, { name: 'copy', size: 'xs' })]),
        props.explorer
          ? h('a', {
              href: props.explorer + props.address,
              target: '_blank',
              rel: 'noopener noreferrer',
              class: 'rounded p-0.5 text-gray-400 hover:text-primary-600 dark:hover:text-primary-400',
              title: t('cryptoDeposit.address.viewOnExplorer'),
            }, [h(Icon, { name: 'externalLink', size: 'xs' })])
          : null,
      ])
  },
})

// ---- status ----

const status = ref<CryptoAdminStatus | null>(null)
const statusLoading = ref(false)
const chain = computed(() => status.value?.chains?.[0] ?? null)
const canSweep = computed(() => !!status.value?.operator && !!chain.value?.hub.sweepable)
const hubCheckedAt = computed(() => {
  const at = chain.value?.hub.checked_at
  // The zero time means the contract has not been checked yet.
  return at && !at.startsWith('0001-') ? formatOrderDateTime(at) : ''
})
const hubProblems = computed(() =>
  (chain.value?.hub.problems || []).map((problem) => {
    const [code, detail] = problem.split(':')
    const key = 'cryptoDeposit.admin.problems.' + code
    const text = t(key, { detail: detail || '' })
    return text === key ? problem : text
  }),
)

async function loadStatus() {
  statusLoading.value = true
  try {
    const res = await adminCryptoDepositAPI.getStatus()
    status.value = res.data
  } catch (err: unknown) {
    appStore.showError(extractI18nErrorMessage(err, t, 'cryptoDeposit.errors', t('common.error')))
  } finally {
    statusLoading.value = false
  }
}

// ---- tabs ----

const activeTab = ref<TabKey>('deposits')
const tabs = computed<{ key: TabKey; label: string }[]>(() => [
  { key: 'deposits', label: t('cryptoDeposit.admin.tabs.deposits') },
  { key: 'sweeps', label: t('cryptoDeposit.admin.tabs.sweeps') },
  { key: 'addresses', label: t('cryptoDeposit.admin.tabs.addresses') },
  { key: 'settings', label: t('cryptoDeposit.admin.tabs.settings') },
])

function reportError(err: unknown) {
  appStore.showError(extractApiErrorMessage(err, t('common.error')))
}

function debounce(fn: () => void): () => void {
  let timer: ReturnType<typeof setTimeout> | null = null
  return () => {
    if (timer) clearTimeout(timer)
    timer = setTimeout(fn, 300)
  }
}

// ---- deposits ----

const deposits = ref<CryptoAdminDeposit[]>([])
const depositsLoading = ref(false)
const depositSearch = ref('')
const depositStatus = ref('')
const depositPage = reactive({ page: 1, page_size: 20, total: 0 })

const depositStatusOptions = computed(() => [
  { value: '', label: t('cryptoDeposit.admin.deposits.allStatuses') },
  { value: 'confirming', label: t('cryptoDeposit.status.confirming') },
  { value: 'credited', label: t('cryptoDeposit.status.credited') },
  { value: 'below_min', label: t('cryptoDeposit.status.below_min') },
  { value: 'dropped', label: t('cryptoDeposit.status.dropped') },
])

const depositColumns = computed<Column[]>(() => [
  { key: 'detected_at', label: t('cryptoDeposit.admin.deposits.time') },
  { key: 'user_email', label: t('cryptoDeposit.admin.deposits.user') },
  { key: 'amount', label: t('cryptoDeposit.admin.deposits.amount') },
  { key: 'status', label: t('cryptoDeposit.admin.deposits.status') },
  { key: 'credit_amount', label: t('cryptoDeposit.admin.deposits.credit') },
  { key: 'swept', label: t('cryptoDeposit.admin.deposits.forwarded') },
  { key: 'tx_hash', label: t('cryptoDeposit.admin.deposits.tx') },
])

function depositBadge(value: CryptoDepositStatus): string {
  if (value === 'credited') return 'badge-success'
  if (value === 'confirming') return 'badge-warning'
  if (value === 'dropped') return 'badge-danger'
  return 'badge-gray'
}

async function loadDeposits() {
  depositsLoading.value = true
  try {
    const res = await adminCryptoDepositAPI.getDeposits({
      page: depositPage.page,
      page_size: depositPage.page_size,
      status: depositStatus.value || undefined,
      search: depositSearch.value || undefined,
    })
    deposits.value = res.data.items || []
    depositPage.total = res.data.total || 0
  } catch (err: unknown) {
    reportError(err)
  } finally {
    depositsLoading.value = false
  }
}

function reloadDeposits() { depositPage.page = 1; void loadDeposits() }
const debounceDeposits = debounce(reloadDeposits)
function onDepositPage(page: number) { depositPage.page = page; void loadDeposits() }
function onDepositPageSize(size: number) { depositPage.page_size = size; reloadDeposits() }

// ---- forwarding ----

const sweeps = ref<CryptoSweep[]>([])
const sweepsLoading = ref(false)
const sweeping = ref(false)
const sweepPage = reactive({ page: 1, page_size: 20, total: 0 })

const sweepColumns = computed<Column[]>(() => [
  { key: 'created_at', label: t('cryptoDeposit.admin.deposits.time') },
  { key: 'address', label: t('cryptoDeposit.admin.sweeps.address') },
  { key: 'amount', label: t('cryptoDeposit.admin.deposits.amount') },
  { key: 'status', label: t('cryptoDeposit.admin.deposits.status') },
  { key: 'fee', label: t('cryptoDeposit.admin.sweeps.fee') },
  { key: 'tx_hash', label: t('cryptoDeposit.admin.deposits.tx') },
])

function sweepBadge(value: CryptoSweepStatus): string {
  if (value === 'confirmed') return 'badge-success'
  if (value === 'sent') return 'badge-warning'
  return 'badge-danger'
}

async function loadSweeps() {
  sweepsLoading.value = true
  try {
    const res = await adminCryptoDepositAPI.getSweeps({ page: sweepPage.page, page_size: sweepPage.page_size })
    sweeps.value = res.data.items || []
    sweepPage.total = res.data.total || 0
  } catch (err: unknown) {
    reportError(err)
  } finally {
    sweepsLoading.value = false
  }
}

function onSweepPage(page: number) { sweepPage.page = page; void loadSweeps() }
function onSweepPageSize(size: number) { sweepPage.page_size = size; sweepPage.page = 1; void loadSweeps() }

async function sweepNow() {
  if (sweeping.value) return
  sweeping.value = true
  try {
    await adminCryptoDepositAPI.sweepNow()
    appStore.showSuccess(t('cryptoDeposit.admin.sweeps.requested'))
  } catch (err: unknown) {
    reportError(err)
  } finally {
    sweeping.value = false
  }
}

// ---- addresses ----

const addresses = ref<CryptoDepositAddress[]>([])
const addressesLoading = ref(false)
const addressSearch = ref('')
const addressPage = reactive({ page: 1, page_size: 20, total: 0 })

const addressColumns = computed<Column[]>(() => [
  { key: 'user_email', label: t('cryptoDeposit.admin.deposits.user') },
  { key: 'address', label: t('cryptoDeposit.admin.addresses.address') },
  { key: 'deposit_count', label: t('cryptoDeposit.admin.addresses.count') },
  { key: 'total_credited', label: t('cryptoDeposit.admin.addresses.credited') },
  { key: 'unswept', label: t('cryptoDeposit.admin.addresses.unswept') },
  { key: 'created_at', label: t('cryptoDeposit.admin.addresses.createdAt') },
])

async function loadAddresses() {
  addressesLoading.value = true
  try {
    const res = await adminCryptoDepositAPI.getAddresses({
      page: addressPage.page,
      page_size: addressPage.page_size,
      search: addressSearch.value || undefined,
    })
    addresses.value = res.data.items || []
    addressPage.total = res.data.total || 0
  } catch (err: unknown) {
    reportError(err)
  } finally {
    addressesLoading.value = false
  }
}

function reloadAddresses() { addressPage.page = 1; void loadAddresses() }
const debounceAddresses = debounce(reloadAddresses)
function onAddressPage(page: number) { addressPage.page = page; void loadAddresses() }
function onAddressPageSize(size: number) { addressPage.page_size = size; reloadAddresses() }

// ---- record a transaction by hash ----

const lookupOpen = ref(false)
const lookupHash = ref('')
const lookingUp = ref(false)
const lookupMessage = ref('')
const lookupOk = ref(false)

function openLookup() {
  lookupHash.value = ''
  lookupMessage.value = ''
  lookupOpen.value = true
}

async function submitLookup() {
  if (!lookupHash.value || lookingUp.value) return
  lookingUp.value = true
  lookupMessage.value = ''
  try {
    const res = await adminCryptoDepositAPI.lookup(lookupHash.value)
    lookupOk.value = res.data.status === 'found'
    lookupMessage.value = lookupOk.value
      ? t('cryptoDeposit.admin.deposits.lookupFound', { count: res.data.deposits?.length || 0 })
      : t('cryptoDeposit.admin.deposits.lookupResult.' + res.data.status)
    if (lookupOk.value) {
      void loadDeposits()
      void loadStatus()
    }
  } catch (err: unknown) {
    lookupOk.value = false
    lookupMessage.value = extractI18nErrorMessage(err, t, 'cryptoDeposit.errors', t('common.error'))
  } finally {
    lookingUp.value = false
  }
}

// ---- lifecycle ----

function loadTab(tab: TabKey) {
  if (tab === 'deposits') void loadDeposits()
  else if (tab === 'sweeps') void loadSweeps()
  else if (tab === 'addresses') void loadAddresses()
}

watch(activeTab, loadTab)

/** Status moves with every block; keep it current while the page is open. */
let statusTimer: ReturnType<typeof setInterval> | null = null

onMounted(async () => {
  await loadStatus()
  loadTab(activeTab.value)
  statusTimer = setInterval(() => {
    if (typeof document === 'undefined' || !document.hidden) void loadStatus()
  }, 20000)
})

onBeforeUnmount(() => {
  if (statusTimer) clearInterval(statusTimer)
})
</script>
