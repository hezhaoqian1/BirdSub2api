<template>
  <BaseDialog :show="show" :title="t('admin.users.requestCapture.title')" width="extra-wide" @close="$emit('close')">
    <!-- 详情 -->
    <div v-if="user && detail" class="space-y-5" data-testid="request-capture-detail">
      <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
        <button type="button" class="btn btn-secondary px-3 py-1.5 text-sm" data-testid="request-capture-back" @click="detail = null">
          <Icon name="arrowLeft" size="sm" class="mr-1" />
          {{ t('admin.users.requestCapture.back') }}
        </button>
        <span class="font-mono text-sm text-gray-900 dark:text-white">{{ detail.method }} {{ detail.path }}</span>
        <span :class="['badge', statusBadge(detail.status_code)]">{{ detail.status_code }}</span>
        <span class="text-sm text-gray-500 dark:text-dark-400">
          {{ formatDateTime(detail.created_at) }} · {{ formatDuration(detail.duration_ms) }} · {{ formatBytes(detail.body_bytes, 1) }}
          <template v-if="detail.account_id"> · {{ t('admin.users.requestCapture.account') }}: {{ detail.account_name || `#${detail.account_id}` }}</template>
        </span>
      </div>

      <section v-if="snapshot?.fields?.length">
        <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.users.requestCapture.fields') }}</h4>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('admin.users.requestCapture.fieldsHint') }}</p>
        <div class="mt-2 overflow-x-auto rounded-xl border border-gray-200 dark:border-dark-600">
          <table class="w-full text-left text-sm">
            <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-700 dark:text-dark-400">
              <tr>
                <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.fieldName') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.fieldType') }}</th>
                <th class="px-3 py-2 text-right font-medium">{{ t('admin.users.requestCapture.fieldSize') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.fieldValue') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
              <tr v-for="field in snapshot.fields" :key="field.name" class="align-top" data-testid="request-capture-field">
                <td class="whitespace-nowrap px-3 py-2 font-mono text-gray-900 dark:text-white">{{ field.name }}</td>
                <td class="whitespace-nowrap px-3 py-2 text-gray-500 dark:text-dark-400">{{ field.type }}</td>
                <td class="whitespace-nowrap px-3 py-2 text-right tabular-nums text-gray-500 dark:text-dark-400">{{ formatBytes(field.bytes, 1) }}</td>
                <td class="px-3 py-2 font-mono text-xs text-gray-700 dark:text-gray-300">
                  <span v-if="field.value !== undefined" class="break-all">{{ JSON.stringify(field.value) }}</span>
                  <template v-else-if="field.items?.length">
                    <div v-for="(item, index) in field.items" :key="index">
                      {{ index + 1 }}. {{ [item.role, item.type].filter(Boolean).join(' / ') || '-' }} · {{ formatBytes(item.bytes, 1) }}
                    </div>
                    <div v-if="(field.count || 0) > field.items.length">… {{ t('admin.users.requestCapture.itemCount', { n: field.count }) }}</div>
                  </template>
                  <span v-else-if="field.count">{{ t('admin.users.requestCapture.itemCount', { n: field.count }) }}</span>
                  <span v-else>…</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section>
        <div class="flex items-center justify-between gap-2">
          <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.users.requestCapture.body') }}</h4>
          <button v-if="bodyText" type="button" class="btn btn-secondary px-3 py-1 text-sm" data-testid="request-capture-copy" @click="copyBody">
            <Icon name="copy" size="sm" class="mr-1" />
            {{ t('admin.users.requestCapture.copyBody') }}
          </button>
        </div>
        <p v-if="snapshot?.summary.format === 'binary'" class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.users.requestCapture.binary') }}</p>
        <p v-else-if="!bodyText" class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.users.requestCapture.noBody') }}</p>
        <template v-else>
          <p v-if="snapshot?.truncated" class="mt-1 text-xs text-amber-700 dark:text-amber-300">
            {{ t('admin.users.requestCapture.truncated', { omitted: formatBytes(snapshot.omitted_bytes || 0, 1) }) }}
          </p>
          <pre class="mt-2 max-h-[420px] overflow-auto whitespace-pre-wrap break-all rounded-xl border border-gray-200 bg-gray-50 p-3 text-xs text-gray-800 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-100"><code>{{ prettyBody }}</code></pre>
        </template>
      </section>

      <section v-if="headers.length">
        <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.users.requestCapture.headers') }}</h4>
        <dl class="mt-2 rounded-xl border border-gray-200 px-3 py-2 font-mono text-xs dark:border-dark-600">
          <div v-for="header in headers" :key="header.name" class="flex gap-3 py-0.5">
            <dt class="w-56 flex-shrink-0 break-all text-gray-500 dark:text-dark-400">{{ header.name }}</dt>
            <dd class="min-w-0 flex-1 break-all text-gray-800 dark:text-gray-200">{{ header.value }}</dd>
          </div>
        </dl>
      </section>
    </div>

    <!-- 开关 + 列表 -->
    <div v-else-if="user" class="space-y-4">
      <div class="rounded-xl bg-gray-50 p-4 dark:bg-dark-700">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div class="min-w-0">
            <p class="truncate font-medium text-gray-900 dark:text-white">{{ user.email }}</p>
            <p class="mt-0.5 flex items-center gap-1.5 text-sm" data-testid="request-capture-status">
              <span :class="['h-2 w-2 rounded-full', status?.enabled ? 'bg-emerald-500' : 'bg-gray-300 dark:bg-dark-500']"></span>
              <span :class="status?.enabled ? 'text-emerald-700 dark:text-emerald-400' : 'text-gray-500 dark:text-dark-400'">
                {{ status?.enabled ? t('admin.users.requestCapture.statusOn', { time: formatDateTime(status.expires_at) }) : t('admin.users.requestCapture.statusOff') }}
              </span>
            </p>
          </div>
          <div class="flex items-center gap-2">
            <Select v-model="days" :options="dayOptions" class="w-40" />
            <button type="button" class="btn btn-primary" :disabled="saving" data-testid="request-capture-start" @click="setDays(Number(days))">
              {{ status?.enabled ? t('admin.users.requestCapture.extend') : t('admin.users.requestCapture.start') }}
            </button>
            <button v-if="status?.enabled" type="button" class="btn btn-secondary" :disabled="saving" data-testid="request-capture-stop" @click="setDays(0)">
              {{ t('admin.users.requestCapture.stop') }}
            </button>
          </div>
        </div>
        <p class="mt-3 border-t border-gray-200/60 pt-3 text-xs text-gray-500 dark:border-dark-600/60 dark:text-dark-400">
          {{ t('admin.users.requestCapture.intro') }}
          <template v-if="status">{{ t('admin.users.requestCapture.limits', { days: status.retention_days, max: status.max_records }) }}</template>
        </p>
      </div>

      <p v-if="error" class="text-sm text-red-600 dark:text-red-400" data-testid="request-capture-error">{{ error }}</p>

      <div v-if="!loading && items.length === 0" class="py-8 text-center">
        <p class="text-sm text-gray-700 dark:text-gray-300">{{ t('admin.users.requestCapture.empty') }}</p>
        <p v-if="!status?.enabled" class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ t('admin.users.requestCapture.emptyHint') }}</p>
      </div>
      <div v-else :class="['max-h-[28rem] overflow-auto rounded-xl border border-gray-200 dark:border-dark-600', loading && 'opacity-60']">
        <table class="w-full text-left text-sm">
          <thead class="sticky top-0 bg-gray-50 text-xs text-gray-500 dark:bg-dark-700 dark:text-dark-400">
            <tr>
              <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.col.time') }}</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.col.path') }}</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.col.model') }}</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.col.group') }}</th>
              <th class="px-3 py-2 font-medium">{{ t('admin.users.requestCapture.col.status') }}</th>
              <th class="px-3 py-2 text-right font-medium">{{ t('admin.users.requestCapture.col.duration') }}</th>
              <th class="px-3 py-2 text-right font-medium">{{ t('admin.users.requestCapture.col.size') }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr
              v-for="item in items"
              :key="item.id"
              class="cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-700"
              data-testid="request-capture-row"
              @click="openDetail(item.id)"
            >
              <td class="whitespace-nowrap px-3 py-2 text-gray-500 dark:text-dark-400">{{ formatDateTime(item.created_at) }}</td>
              <td class="px-3 py-2 font-mono text-xs text-gray-900 dark:text-white">{{ item.path }}</td>
              <td class="whitespace-nowrap px-3 py-2 text-gray-900 dark:text-white">{{ item.model || '-' }}</td>
              <td class="whitespace-nowrap px-3 py-2">
                <div class="text-gray-900 dark:text-white">{{ item.group_name || '-' }}</div>
                <div class="text-xs text-gray-500 dark:text-dark-400">{{ item.api_key_name || `#${item.api_key_id}` }}</div>
              </td>
              <td class="px-3 py-2"><span :class="['badge', statusBadge(item.status_code)]">{{ item.status_code }}</span></td>
              <td class="whitespace-nowrap px-3 py-2 text-right tabular-nums text-gray-500 dark:text-dark-400">{{ formatDuration(item.duration_ms) }}</td>
              <td class="whitespace-nowrap px-3 py-2 text-right tabular-nums text-gray-500 dark:text-dark-400">{{ formatBytes(item.body_bytes, 1) }}</td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="flex items-center justify-between gap-3">
        <div class="flex gap-2">
          <button type="button" class="btn btn-secondary px-3 py-1 text-sm" :disabled="loading" data-testid="request-capture-refresh" @click="load(page)">
            {{ t('admin.users.requestCapture.refresh') }}
          </button>
          <button v-if="total > 0" type="button" class="btn btn-secondary px-3 py-1 text-sm text-red-600 dark:text-red-400" data-testid="request-capture-clear" @click="confirmClear = true">
            {{ t('admin.users.requestCapture.clear') }}
          </button>
        </div>
        <div v-if="totalPages > 1" class="flex items-center gap-2">
          <button type="button" class="btn btn-secondary px-3 py-1 text-sm" :disabled="page <= 1 || loading" @click="load(page - 1)">{{ t('pagination.previous') }}</button>
          <span class="text-sm text-gray-500 dark:text-dark-400">{{ page }} / {{ totalPages }}</span>
          <button type="button" class="btn btn-secondary px-3 py-1 text-sm" :disabled="page >= totalPages || loading" @click="load(page + 1)">{{ t('pagination.next') }}</button>
        </div>
      </div>
    </div>
  </BaseDialog>
  <ConfirmDialog
    :show="confirmClear"
    :title="t('admin.users.requestCapture.clear')"
    :message="t('admin.users.requestCapture.clearConfirm')"
    :danger="true"
    @confirm="clearAll"
    @cancel="confirmClear = false"
  />
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { useClipboard } from '@/composables/useClipboard'
import { adminAPI } from '@/api/admin'
import type { RequestCapture, RequestCaptureStatus } from '@/api/admin/users'
import { extractI18nErrorMessage } from '@/utils/apiError'
import { formatBytes, formatDateTime } from '@/utils/format'
import type { AdminUser } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Select from '@/components/common/Select.vue'
import Icon from '@/components/icons/Icon.vue'

interface CaptureField {
  name: string
  type: string
  bytes: number
  value?: unknown
  count?: number
  items?: Array<{ role?: string; type?: string; bytes: number }>
}

interface CaptureSnapshot {
  fields?: CaptureField[]
  summary: { format: string }
  truncated: boolean
  body?: string
  head?: string
  tail?: string
  omitted_bytes?: number
}

const PAGE_SIZE = 20

const props = defineProps<{ show: boolean; user: AdminUser | null }>()
defineEmits<{ close: [] }>()
const { t } = useI18n()
const appStore = useAppStore()
const { copyToClipboard } = useClipboard()

const status = ref<RequestCaptureStatus | null>(null)
const items = ref<RequestCapture[]>([])
const total = ref(0)
const page = ref(1)
const days = ref(7)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const detail = ref<RequestCapture | null>(null)
const confirmClear = ref(false)
// 弹窗关闭或换用户后，丢弃仍在路上的旧响应。
let version = 0

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))
const dayOptions = computed(() => [1, 3, 7, 30].map(n => ({ value: n, label: t('admin.users.requestCapture.days', { n }) })))

function parseJSON<T>(raw: string | undefined, fallback: T): T {
  if (!raw) return fallback
  try {
    return (JSON.parse(raw) as T) ?? fallback
  } catch {
    return fallback
  }
}

const snapshot = computed(() => parseJSON<CaptureSnapshot | null>(detail.value?.snapshot, null))
const headers = computed(() => parseJSON<Array<{ name: string; value: string }>>(detail.value?.headers, []))
// 完整请求体原样复制，可直接重放；被截断时拼接首尾并标注省略。
const bodyText = computed(() => {
  const s = snapshot.value
  if (!s) return ''
  if (s.body) return s.body
  if (!s.head && !s.tail) return ''
  const marker = t('admin.users.requestCapture.omittedMarker', { omitted: formatBytes(s.omitted_bytes || 0, 1) })
  return `${s.head || ''}\n\n${marker}\n\n${s.tail || ''}`
})
const prettyBody = computed(() => {
  const parsed = snapshot.value?.body ? parseJSON<unknown>(snapshot.value.body, null) : null
  return parsed === null ? bodyText.value : JSON.stringify(parsed, null, 2)
})

const statusBadge = (code: number) => (code >= 500 ? 'badge-danger' : code >= 400 ? 'badge-warning' : 'badge-success')
const formatDuration = (ms: number) => (ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(1)} s`)

watch(
  () => [props.show, props.user?.id] as const,
  ([show]) => {
    version++
    status.value = null
    items.value = []
    total.value = 0
    detail.value = null
    confirmClear.value = false
    error.value = ''
    loading.value = false
    saving.value = false
    if (show && props.user) load(1)
  },
  { immediate: true }
)
onUnmounted(() => { version++ })

async function load(target: number) {
  if (!props.user) return
  const id = props.user.id
  const current = version
  loading.value = true
  error.value = ''
  try {
    const [nextStatus, list] = await Promise.all([
      adminAPI.users.getRequestCaptureStatus(id),
      adminAPI.users.listRequestCaptures(id, target, PAGE_SIZE)
    ])
    if (current !== version) return
    status.value = nextStatus
    items.value = list.items || []
    total.value = list.total || 0
    page.value = target
  } catch (err) {
    if (current === version) error.value = extractI18nErrorMessage(err, t, 'admin.users.requestCapture.errors', t('admin.users.requestCapture.loadFailed'))
  } finally {
    if (current === version) loading.value = false
  }
}

async function setDays(value: number) {
  if (!props.user) return
  const current = version
  saving.value = true
  error.value = ''
  try {
    const next = await adminAPI.users.updateRequestCapture(props.user.id, value)
    if (current === version) status.value = next
  } catch (err) {
    if (current === version) error.value = extractI18nErrorMessage(err, t, 'admin.users.requestCapture.errors', t('admin.users.requestCapture.saveFailed'))
  } finally {
    if (current === version) saving.value = false
  }
}

async function openDetail(captureId: number) {
  if (!props.user) return
  const current = version
  error.value = ''
  try {
    const record = await adminAPI.users.getRequestCapture(props.user.id, captureId)
    if (current === version) detail.value = record
  } catch (err) {
    if (current === version) error.value = extractI18nErrorMessage(err, t, 'admin.users.requestCapture.errors', t('admin.users.requestCapture.loadFailed'))
  }
}

async function clearAll() {
  confirmClear.value = false
  if (!props.user) return
  const current = version
  try {
    const { deleted } = await adminAPI.users.clearRequestCaptures(props.user.id)
    if (current !== version) return
    appStore.showSuccess(t('admin.users.requestCapture.cleared', { n: deleted }))
    await load(1)
  } catch (err) {
    if (current === version) error.value = extractI18nErrorMessage(err, t, 'admin.users.requestCapture.errors', t('admin.users.requestCapture.saveFailed'))
  }
}

const copyBody = () => copyToClipboard(bodyText.value, t('admin.users.requestCapture.copied'))
</script>
