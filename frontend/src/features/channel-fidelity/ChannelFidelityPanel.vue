<template>
  <div class="space-y-5">
    <div v-if="error" role="alert" class="rounded-xl bg-red-50 p-4 text-sm text-red-600 dark:bg-red-500/10 dark:text-red-300">{{ error }}</div>
    <div v-if="notice" role="status" class="rounded-xl bg-emerald-50 p-4 text-sm text-emerald-700 dark:bg-emerald-500/10 dark:text-emerald-300">{{ notice }}</div>

    <div class="grid grid-cols-2 gap-4 xl:grid-cols-4">
      <div
        v-for="metric in summary"
        :key="metric.label"
        class="rounded-2xl border border-gray-200/80 bg-white p-5 dark:border-dark-700 dark:bg-dark-800"
      >
        <p class="text-xs text-gray-500">{{ metric.label }}</p>
        <div class="mt-3 flex items-end justify-between">
          <strong class="font-mono text-3xl font-semibold" :class="metric.color">{{ metric.value }}</strong>
          <span class="text-[11px] text-gray-400">{{ metric.hint }}</span>
        </div>
      </div>
    </div>

    <section class="rounded-2xl border border-gray-200/80 bg-white p-5 dark:border-dark-700 dark:bg-dark-800">
      <div class="flex flex-wrap items-start justify-between gap-4">
        <div class="max-w-2xl">
          <h2 class="text-sm font-semibold text-gray-900 dark:text-white">保真体检</h2>
          <p class="mt-1 text-xs leading-5 text-gray-500">
            定时用每个账号自己的 key 直接发小请求，检查上游有没有偷偷改我们的请求。不通过时隔一段时间复测，复测仍不通过才推送企业微信。
          </p>
          <p class="mt-1 text-xs leading-5 text-gray-500">
            DeepSeek：system 里放暗号、关闭思考、要求 JSON 输出、做一道加法，查丢提示词、关不掉思考、注入隐藏提示词。
          </p>
          <p class="mt-1 text-xs leading-5 text-gray-500">
            Gemini VT（账号名带 VT / Vertex）：发纯文本、函数调用、gs:// 样例视频和上一轮的签名，确认每个请求都由 Vertex 回答，
            没有混用或兜底到 AI Studio（AI Studio 读不了 gs://、会忽略视频，签名和返回字段也不同）。
          </p>
          <p class="mt-2 text-xs text-gray-500">
            企业微信推送：
            <span :class="status?.notify_enabled ? 'text-emerald-600' : 'text-amber-600'">{{ status?.notify_enabled ? '已开启' : '已关闭' }}</span>
            <span class="text-gray-400">（在「系统设置 → 安全 → 告警」里切换）</span>
            · 最近一轮：{{ status?.last_sweep_at ? formatTime(status.last_sweep_at) : '还没有' }}
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-3">
          <button class="btn btn-secondary text-xs" :disabled="busy" data-test="fidelity-refresh" @click="refresh()">刷新</button>
          <button class="btn btn-primary text-xs" :disabled="busy || running" data-test="fidelity-run-all" @click="runAllNow">
            {{ running ? '体检中…' : '立即全部体检' }}
          </button>
        </div>
      </div>

      <form v-if="form" class="mt-5 grid grid-cols-1 gap-4 border-t border-gray-100 pt-5 dark:border-dark-700 sm:grid-cols-2 xl:grid-cols-5" @submit.prevent="saveConfig">
        <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 xl:col-span-5">
          <input v-model="form.enabled" type="checkbox" data-test="fidelity-enabled" />
          定时体检（关闭后仍可手动体检）
        </label>
        <label class="fidelity-label">
          间隔（分钟）
          <input v-model.number="form.interval_minutes" class="input mt-2" type="number" min="5" max="1440" required data-test="fidelity-interval" />
        </label>
        <label class="fidelity-label">
          复测等待（秒，0 = 不复测）
          <input v-model.number="form.recheck_seconds" class="input mt-2" type="number" min="0" max="600" required />
        </label>
        <label class="fidelity-label">
          prompt_tokens 允许偏差
          <input v-model.number="form.prompt_token_tolerance" class="input mt-2" type="number" min="0" max="1000" required />
        </label>
        <label class="fidelity-label sm:col-span-2">
          DeepSeek 体检模型（逗号分隔，按账号映射换算成上游模型）
          <input v-model="modelsText" class="input mt-2" required data-test="fidelity-models" />
        </label>
        <label class="fidelity-label sm:col-span-2">
          Gemini VT 体检模型（逗号分隔，留空 = 不体检 Gemini）
          <input v-model="geminiModelsText" class="input mt-2" data-test="fidelity-gemini-models" />
        </label>
        <label class="fidelity-label sm:col-span-2">
          额外按 Vertex 体检的 Gemini 账号 ID（名字里没有 VT / Vertex 时填）
          <input v-model="geminiAccountIdsText" class="input mt-2" placeholder="例如 174, 180" data-test="fidelity-gemini-accounts" />
        </label>
        <label class="fidelity-label">
          Vertex 签名开头
          <input v-model="form.gemini_signature_prefix" class="input mt-2" maxlength="16" data-test="fidelity-gemini-prefix" />
        </label>
        <div class="grid grid-cols-1 gap-4 rounded-xl bg-gray-50 p-4 dark:bg-dark-900 sm:grid-cols-2 xl:col-span-5 xl:grid-cols-5">
          <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 xl:col-span-2">
            <input v-model="form.gemini_passive_enabled" type="checkbox" data-test="fidelity-passive-enabled" />
            Gemini VT 被动检测（看真实客户流量的回复指纹，不额外发请求）
          </label>
          <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 xl:col-span-3">
            <input v-model="form.gemini_auto_pause" type="checkbox" data-test="fidelity-auto-pause" />
            确认混用后自动暂停该账号调度（主动体检复测确认、被动检测超阈值都适用）
          </label>
          <label class="fidelity-label">
            被动检测窗口（分钟）
            <input v-model.number="form.gemini_passive_window_minutes" class="input mt-2" type="number" min="5" max="120" required />
          </label>
          <label class="fidelity-label">
            至少多少条回复才判断
            <input v-model.number="form.gemini_passive_min_responses" class="input mt-2" type="number" min="5" required />
          </label>
          <label class="fidelity-label">
            非 Vertex 占比阈值（%，且至少 3 条）
            <input v-model.number="form.gemini_passive_threshold_percent" class="input mt-2" type="number" min="1" max="100" required data-test="fidelity-passive-threshold" />
          </label>
        </div>
        <div class="grid grid-cols-1 gap-4 rounded-xl bg-gray-50 p-4 dark:bg-dark-900 sm:grid-cols-2 xl:col-span-5 xl:grid-cols-5">
          <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 sm:col-span-2 xl:col-span-3">
            <input v-model="form.thinking_off_enabled" type="checkbox" data-test="fidelity-thinking-off-enabled" />
            DeepSeek 关思考真实流量告警（客户要求关思考、上游照样思考时推送，不额外发请求，不暂停账号）
          </label>
          <label class="fidelity-label">
            统计窗口（分钟）
            <input v-model.number="form.thinking_off_window_minutes" class="input mt-2" type="number" min="5" max="120" required />
          </label>
          <label class="fidelity-label">
            照样思考占比阈值（%，且至少 3 条）
            <input v-model.number="form.thinking_off_threshold_percent" class="input mt-2" type="number" min="1" max="100" required data-test="fidelity-thinking-off-threshold" />
          </label>
        </div>
        <div class="flex justify-end xl:col-span-5">
          <button class="btn btn-primary text-xs" :disabled="busy" data-test="fidelity-save">保存设置</button>
        </div>
      </form>
    </section>

    <section class="overflow-hidden rounded-2xl border border-gray-200/80 bg-white dark:border-dark-700 dark:bg-dark-800" data-test="fidelity-thinking-off">
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-gray-100 px-5 py-4 dark:border-dark-700">
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">DeepSeek 关思考 · 客户真实请求</h2>
        <span class="text-xs text-gray-400">近 24 小时客户要求关思考的请求，上游有没有照样思考（只统计 Chat Completions 接口）</span>
      </div>
      <div class="overflow-x-auto">
        <table class="w-full whitespace-nowrap text-left text-xs">
          <thead class="bg-gray-50 text-gray-500 dark:bg-dark-900/50">
            <tr>
              <th class="px-4 py-3 font-medium">账号</th>
              <th class="px-4 py-3 font-medium">上游模型</th>
              <th class="px-4 py-3 font-medium">客户</th>
              <th class="px-4 py-3 text-right font-medium">要求关思考</th>
              <th class="px-4 py-3 text-right font-medium">照样思考</th>
              <th class="px-4 py-3 text-right font-medium">占比</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="item in thinkingOff" :key="`${item.account_id}-${item.model}-${item.user_id}`" :data-test="`fidelity-thinking-off-${item.account_id}-${item.user_id}`">
              <td class="px-4 py-3 font-medium text-gray-900 dark:text-white">
                {{ item.account_name || '已删除账号' }} <span class="text-gray-400">#{{ item.account_id }}</span>
                <span v-if="item.alerting" class="ml-1 rounded bg-red-50 px-1.5 py-0.5 text-[10px] text-red-600 dark:bg-red-500/10">告警中</span>
              </td>
              <td class="px-4 py-3 text-gray-700 dark:text-gray-300">{{ item.model }}</td>
              <td class="px-4 py-3 text-gray-700 dark:text-gray-300">{{ item.user_email || '–' }} <span class="text-gray-400">#{{ item.user_id }}</span></td>
              <td class="px-4 py-3 text-right font-mono text-gray-700 dark:text-gray-300">{{ item.responses }}</td>
              <td class="px-4 py-3 text-right font-mono" :class="item.leaked > 0 ? 'font-semibold text-red-500' : 'text-emerald-600'">{{ item.leaked }}</td>
              <td class="px-4 py-3 text-right font-mono" :class="item.leaked > 0 ? 'text-red-500' : 'text-gray-500'">{{ leakPercent(item) }}</td>
            </tr>
            <tr v-if="!thinkingOff.length">
              <td colspan="6" class="px-5 py-8 text-center text-gray-400">{{ busy && !status ? '加载中…' : '近 24 小时没有客户要求关思考的请求' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section
      v-for="section in sections"
      :key="section.kind"
      class="overflow-hidden rounded-2xl border border-gray-200/80 bg-white dark:border-dark-700 dark:bg-dark-800"
      :data-test="`fidelity-section-${section.kind}`"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-gray-100 px-5 py-4 dark:border-dark-700">
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ section.title }} · 各账号最新结果</h2>
        <span class="text-xs text-gray-400">✓ 通过 · ✗ 不通过 · – 无法判断 · 小圆点为近 24 小时每次体检</span>
      </div>
      <div class="overflow-x-auto">
        <table class="w-full whitespace-nowrap text-left text-xs">
          <thead class="bg-gray-50 text-gray-500 dark:bg-dark-900/50">
            <tr>
              <th class="px-4 py-3 font-medium">账号</th>
              <th class="px-4 py-3 font-medium">模型</th>
              <th v-for="col in section.columns" :key="col.key" class="px-3 py-3 text-center font-medium" :title="col.hint">{{ col.label }}</th>
              <th v-if="section.kind === 'gemini_vt'" class="px-3 py-3 font-medium" title="被动检测：最近窗口内真实客户流量的回复指纹">真实流量</th>
              <th class="px-3 py-3 font-medium">prompt / 基线</th>
              <th class="px-4 py-3 font-medium">最近体检</th>
              <th class="px-4 py-3 font-medium">近 24 小时</th>
              <th class="px-4 py-3 font-medium">操作</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="row in section.rows" :key="rowKey(row)" :class="row.schedulable ? '' : 'opacity-60'" :data-test="`fidelity-row-${rowKey(row)}`">
              <td class="px-4 py-3">
                <div class="font-medium text-gray-900 dark:text-white">{{ row.account_name }} <span class="text-gray-400">#{{ row.account_id }}</span></div>
                <div class="mt-1 flex gap-1">
                  <span v-if="!row.schedulable" class="rounded bg-gray-100 px-1.5 py-0.5 text-[10px] text-gray-500 dark:bg-dark-700">已停用 · 不告警</span>
                  <span v-if="row.alerting" class="rounded bg-red-50 px-1.5 py-0.5 text-[10px] text-red-600 dark:bg-red-500/10">告警中</span>
                  <span v-if="row.passive_triggered" class="rounded bg-red-50 px-1.5 py-0.5 text-[10px] text-red-600 dark:bg-red-500/10">真实流量混用</span>
                </div>
              </td>
              <td class="px-4 py-3 text-gray-700 dark:text-gray-300">
                {{ row.model }}
                <div v-if="row.upstream_model !== row.model" class="text-[10px] text-gray-400">上游 {{ row.upstream_model }}</div>
              </td>
              <template v-if="row.latest && row.latest.status !== 'error'">
                <td v-for="col in section.columns" :key="col.key" class="px-3 py-3 text-center text-sm font-semibold" :class="checkClass(row.latest[col.key])">
                  {{ checkMark(row.latest[col.key]) }}
                </td>
              </template>
              <td v-else :colspan="section.columns.length" class="px-3 py-3 text-center text-gray-400">
                {{ row.latest ? '请求出错' : '还没有体检' }}
              </td>
              <td v-if="section.kind === 'gemini_vt'" class="px-3 py-3" :data-test="`fidelity-passive-${rowKey(row)}`">
                <template v-if="row.passive && row.passive.responses > 0">
                  <span class="font-mono" :class="row.passive.non_vertex > 0 ? 'font-semibold text-red-500' : 'text-emerald-600'" :title="passiveTitle(row)">
                    {{ row.passive.responses }} 条 · 非 Vertex {{ row.passive.non_vertex }}
                  </span>
                  <div class="text-[10px] text-gray-400">最近 {{ row.passive.window_minutes }} 分钟</div>
                </template>
                <span v-else class="text-gray-400">{{ form?.gemini_passive_enabled === false ? '已关闭' : '没有流量' }}</span>
              </td>
              <td class="px-3 py-3 font-mono" :class="row.latest?.prompt_check === 'fail' ? 'text-red-500' : 'text-gray-500'">
                {{ row.latest?.prompt_tokens ?? '–' }} / {{ row.baseline_prompt_tokens ?? '待记录' }}
              </td>
              <td class="px-4 py-3">
                <template v-if="row.latest">
                  <span :class="statusClass(row.latest.status)">{{ statusLabel(row.latest.status) }}</span>
                  <div class="text-[10px] text-gray-400">{{ formatTime(row.latest.checked_at) }}<template v-if="row.latest.latency_ms != null"> · {{ (row.latest.latency_ms / 1000).toFixed(1) }}s</template></div>
                  <div v-if="row.latest.message" class="max-w-xs truncate text-[10px] text-gray-500" :title="row.latest.message">{{ row.latest.message }}</div>
                </template>
                <span v-else class="text-gray-400">–</span>
              </td>
              <td class="px-4 py-3">
                <div class="flex max-w-[16rem] flex-wrap gap-0.5">
                  <span
                    v-for="(point, i) in row.history"
                    :key="i"
                    class="inline-block rounded-full"
                    :class="[dotClass(point.status), point.is_recheck ? 'h-1.5 w-1.5' : 'h-2 w-2']"
                    :title="`${formatTime(point.checked_at)} ${point.is_recheck ? '复测' : '体检'}：${statusLabel(point.status)}${point.message ? '，' + point.message : ''}`"
                  />
                  <span v-if="!row.history.length" class="text-gray-400">–</span>
                </div>
              </td>
              <td class="px-4 py-3">
                <div class="flex gap-2">
                  <button class="text-blue-600 hover:underline disabled:opacity-40" :disabled="!!checking" :data-test="`fidelity-check-${rowKey(row)}`" @click="checkOne(row)">
                    {{ checking === rowKey(row) ? '体检中…' : '体检' }}
                  </button>
                  <button class="text-blue-600 hover:underline disabled:opacity-40" :disabled="!row.latest" @click="detail = row">详情</button>
                  <button class="text-gray-500 hover:underline disabled:opacity-40" :disabled="row.baseline_prompt_tokens == null || busy" @click="resetRowBaseline(row)">重置基线</button>
                </div>
              </td>
            </tr>
            <tr v-if="!section.rows.length">
              <td colspan="10" class="px-5 py-10 text-center text-gray-400">
                {{ status && !status.available ? '体检服务不可用（上游余额查询未初始化）' : busy ? '加载中…' : section.empty }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <BaseDialog :show="!!detail" :title="detail ? `${detail.account_name} #${detail.account_id} · ${detail.model}` : ''" width="wide" @close="detail = null">
      <div v-if="detail && detail.latest" class="space-y-4 text-xs text-gray-600 dark:text-gray-300">
        <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
          <div v-for="item in detailItems(detail.latest)" :key="item.label" class="rounded-xl bg-gray-50 p-3 dark:bg-dark-900">
            <div class="text-gray-400">{{ item.label }}</div>
            <div class="mt-1 font-mono text-sm" :class="item.class">{{ item.value }}</div>
          </div>
        </div>
        <p v-if="detail.latest.message" class="rounded-xl bg-amber-50 p-3 text-amber-800 dark:bg-amber-500/10 dark:text-amber-300">{{ detail.latest.message }}</p>
        <div>
          <div class="mb-1 text-gray-400">{{ detail.kind === 'gemini_vt' ? '上游返回（视频问题的回答）' : '上游返回（正文与思考节选）' }}</div>
          <pre class="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-xl bg-gray-900 p-3 font-mono text-[11px] text-gray-100">{{ detail.latest.response_excerpt || '（空）' }}</pre>
        </div>
        <p class="text-gray-400">
          <template v-if="detail.kind === 'gemini_vt'">
            请求：纯文本（3 次）、强制函数调用、gs://cloud-samples-data 样例视频（前 10 秒）、带上一轮签名的第二轮函数调用，每个返回都要带 createTime 与 responseId。
          </template>
          <template v-else>
            请求：system 暗号 + thinking.type=disabled + reasoning_effort=none + response_format=json_object + 一道三位数加法，max_tokens 300。
          </template>
          上游模型 {{ detail.upstream_model }}，检测于 {{ formatTime(detail.latest.checked_at) }}{{ detail.latest.is_recheck ? '（复测）' : '' }}。
        </p>
      </div>
    </BaseDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { extractApiErrorMessage } from '@/utils/apiError'
import {
  getStatus,
  resetBaseline,
  runAll,
  runOne,
  updateConfig,
  type ChannelFidelityCheck,
  type ChannelFidelityConfig,
  type ChannelFidelityRow,
  type ChannelFidelityStatusView,
  type FidelityCheckState,
  type FidelityProbeKind,
  type FidelityStatus,
  type ThinkingOffUsage,
} from '@/api/admin/channelFidelity'

type CheckKey =
  | 'system_check' | 'thinking_check' | 'json_check' | 'answer_check'
  | 'signature_check' | 'media_check' | 'canary_check' | 'meta_check'
interface CheckColumn { key: CheckKey, label: string, hint: string }

const columnsByKind: Record<FidelityProbeKind, CheckColumn[]> = {
  deepseek: [
    { key: 'system_check', label: 'system', hint: 'system 里的暗号出现在回答里' },
    { key: 'thinking_check', label: '关思考', hint: '关闭思考后不返回思考内容、不计思考 token' },
    { key: 'json_check', label: 'JSON', hint: 'JSON 模式生效' },
    { key: 'answer_check', label: '算术', hint: '加法题答对' },
  ],
  gemini_vt: [
    { key: 'signature_check', label: '签名', hint: '函数调用的 thoughtSignature 是 Vertex 格式（AY 开头）' },
    { key: 'media_check', label: 'gs:// 视频', hint: '读到了 gs:// 样例视频（计了 VIDEO token 且答对内容）' },
    { key: 'canary_check', label: '旧签名', hint: '上一轮的 Vertex 签名仍被接受（AI Studio 会拒绝）' },
    { key: 'meta_check', label: '元数据', hint: '每个返回都带 createTime 与 responseId' },
  ],
}

const status = ref<ChannelFidelityStatusView | null>(null)
const form = ref<ChannelFidelityConfig | null>(null)
const modelsText = ref('')
const busy = ref(false)
const runningLocal = ref(false)
const checking = ref('')
const error = ref('')
const notice = ref('')
const detail = ref<ChannelFidelityRow | null>(null)

const geminiModelsText = ref('')
const geminiAccountIdsText = ref('')

const rows = computed(() => status.value?.rows ?? [])
const thinkingOff = computed(() => status.value?.thinking_off ?? [])
function rowKind(row: ChannelFidelityRow): FidelityProbeKind {
  return row.kind === 'gemini_vt' ? 'gemini_vt' : 'deepseek'
}
const sections = computed(() => {
  const list = [
    { kind: 'deepseek' as const, title: 'DeepSeek', empty: '没有可体检的 DeepSeek API Key 账号' },
    { kind: 'gemini_vt' as const, title: 'Gemini VT', empty: '没有名字带 VT / Vertex 的 Gemini API Key 账号' },
  ].map(s => ({ ...s, columns: columnsByKind[s.kind], rows: rows.value.filter(r => rowKind(r) === s.kind) }))
  // Gemini 体检关闭且没有结果时不显示这张表。
  return list.filter(s => s.kind === 'deepseek' || s.rows.length > 0 || (form.value?.gemini_models.length ?? 0) > 0)
})
const running = computed(() => runningLocal.value || !!status.value?.running)
const summary = computed(() => {
  const list = rows.value
  const failing = list.filter(r => r.alerting || r.latest?.status === 'fail').length
  return [
    { label: '体检目标', value: list.length, hint: '账号 × 上游模型', color: 'text-gray-900 dark:text-white' },
    { label: '全部通过', value: list.filter(r => r.latest?.status === 'pass').length, hint: '最近一次', color: 'text-emerald-600' },
    { label: '不通过', value: failing, hint: '含告警中', color: 'text-red-500' },
    { label: '请求出错', value: list.filter(r => r.latest?.status === 'error').length, hint: '不算保真问题', color: 'text-amber-600' },
  ]
})

function leakPercent(item: ThinkingOffUsage) {
  return item.responses > 0 ? `${((item.leaked * 100) / item.responses).toFixed(1)}%` : '–'
}
function rowKey(row: ChannelFidelityRow) {
  return `${row.account_id}-${row.upstream_model}`
}
function checkMark(state: FidelityCheckState) {
  return state === 'pass' ? '✓' : state === 'fail' ? '✗' : '–'
}
function checkClass(state: FidelityCheckState) {
  return state === 'pass' ? 'text-emerald-600' : state === 'fail' ? 'text-red-500' : 'text-gray-400'
}
function statusLabel(s: FidelityStatus) {
  return s === 'pass' ? '全部通过' : s === 'fail' ? '不通过' : '请求出错'
}
function statusClass(s: FidelityStatus) {
  return s === 'pass' ? 'text-emerald-600' : s === 'fail' ? 'font-medium text-red-500' : 'text-amber-600'
}
function dotClass(s: FidelityStatus) {
  return s === 'pass' ? 'bg-emerald-500' : s === 'fail' ? 'bg-red-500' : 'bg-amber-400'
}
function passiveTitle(row: ChannelFidelityRow) {
  const p = row.passive
  if (!p) return ''
  return `缺 responseId ${p.no_response_id} 条 · 签名不是 AY ${p.other_signature} 条 · 媒体被丢 ${p.media_dropped}/${p.media_requests} 条`
}
function formatTime(value: string) {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return value
  return d.toLocaleString('zh-CN', { hour12: false, month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' })
}
function detailItems(c: ChannelFidelityCheck) {
  const mark = (s: FidelityCheckState) => ({ value: s === 'pass' ? '通过' : s === 'fail' ? '不通过' : '无法判断', class: checkClass(s) })
  if (c.probe_kind === 'gemini_vt') {
    return [
      { label: '结论', value: statusLabel(c.status), class: statusClass(c.status) },
      { label: '签名格式', ...mark(c.signature_check) },
      { label: '签名开头', value: c.signature_prefix || '–', class: checkClass(c.signature_check) },
      { label: 'gs:// 视频', ...mark(c.media_check) },
      { label: '上一轮签名', ...mark(c.canary_check) },
      { label: 'createTime / responseId', ...mark(c.meta_check) },
      { label: 'prompt / 基线', value: `${c.prompt_tokens ?? '–'} / ${c.baseline_prompt_tokens ?? '待记录'}`, class: checkClass(c.prompt_check) },
      { label: 'HTTP / 耗时', value: `${c.http_status ?? '–'} / ${c.latency_ms != null ? (c.latency_ms / 1000).toFixed(1) + 's' : '–'}`, class: '' },
    ]
  }
  return [
    { label: '结论', value: statusLabel(c.status), class: statusClass(c.status) },
    { label: 'system 暗号', ...mark(c.system_check) },
    { label: '关闭思考', ...mark(c.thinking_check) },
    { label: 'JSON 模式', ...mark(c.json_check) },
    { label: '算术题', ...mark(c.answer_check) },
    { label: 'prompt / 基线', value: `${c.prompt_tokens ?? '–'} / ${c.baseline_prompt_tokens ?? '待记录'}`, class: checkClass(c.prompt_check) },
    { label: '思考字数 / token', value: `${c.reasoning_chars} / ${c.reasoning_tokens ?? '–'}`, class: c.thinking_check === 'fail' ? 'text-red-500' : '' },
    { label: 'HTTP / 耗时', value: `${c.http_status ?? '–'} / ${c.latency_ms != null ? (c.latency_ms / 1000).toFixed(1) + 's' : '–'}`, class: '' },
  ]
}
function report(cause: unknown) {
  error.value = extractApiErrorMessage(cause, '操作失败，请稍后重试')
}

async function refresh(updateForm = true) {
  busy.value = true
  try {
    const data = await getStatus()
    status.value = data
    if (updateForm || !form.value) applyForm(data.config)
    if (detail.value) detail.value = data.rows.find(r => rowKey(r) === rowKey(detail.value!)) ?? null
    error.value = ''
  } catch (cause) {
    report(cause)
  } finally {
    busy.value = false
  }
}

function splitList(text: string) {
  return text.split(/[,，\s]+/).map(m => m.trim()).filter(Boolean)
}
function applyForm(cfg: ChannelFidelityConfig) {
  const geminiModels = cfg.gemini_models ?? []
  const geminiIds = cfg.gemini_account_ids ?? []
  form.value = {
    ...cfg,
    models: [...cfg.models],
    gemini_models: [...geminiModels],
    gemini_account_ids: [...geminiIds],
    gemini_signature_prefix: cfg.gemini_signature_prefix || 'AY',
    gemini_passive_enabled: cfg.gemini_passive_enabled ?? true,
    gemini_passive_window_minutes: cfg.gemini_passive_window_minutes || 10,
    gemini_passive_min_responses: cfg.gemini_passive_min_responses || 20,
    gemini_passive_threshold_percent: cfg.gemini_passive_threshold_percent || 5,
    gemini_auto_pause: cfg.gemini_auto_pause ?? true,
    thinking_off_enabled: cfg.thinking_off_enabled ?? true,
    thinking_off_window_minutes: cfg.thinking_off_window_minutes || 10,
    thinking_off_threshold_percent: cfg.thinking_off_threshold_percent || 5,
  }
  modelsText.value = cfg.models.join(', ')
  geminiModelsText.value = geminiModels.join(', ')
  geminiAccountIdsText.value = geminiIds.join(', ')
}

async function saveConfig() {
  if (!form.value) return
  notice.value = ''
  const ids = splitList(geminiAccountIdsText.value).map(Number)
  if (ids.some(id => !Number.isInteger(id) || id <= 0)) {
    error.value = '账号 ID 只能填正整数，用逗号分隔'
    return
  }
  busy.value = true
  try {
    const saved = await updateConfig({
      ...form.value,
      models: splitList(modelsText.value),
      gemini_models: splitList(geminiModelsText.value),
      gemini_account_ids: ids,
    })
    applyForm(saved)
    notice.value = '体检设置已保存'
    error.value = ''
  } catch (cause) {
    report(cause)
  } finally {
    busy.value = false
  }
  await refresh(false)
}

let pollUntil = 0
async function runAllNow() {
  notice.value = ''
  try {
    const res = await runAll()
    notice.value = res.started ? '已开始体检，结果会陆续刷新（不通过的目标会在复测后更新）' : '已有一轮体检在进行中'
    runningLocal.value = true
    pollUntil = Date.now() + 3 * 60 * 1000
    error.value = ''
  } catch (cause) {
    report(cause)
  }
}

async function checkOne(row: ChannelFidelityRow) {
  checking.value = rowKey(row)
  notice.value = ''
  try {
    const res = await runOne(row.account_id, row.model)
    notice.value = `${row.account_name} · ${row.model}：${statusLabel(res.status)}${res.message ? '（' + res.message + '）' : ''}`
    error.value = ''
  } catch (cause) {
    report(cause)
  } finally {
    checking.value = ''
  }
  await refresh(false)
}

async function resetRowBaseline(row: ChannelFidelityRow) {
  const what = rowKind(row) === 'gemini_vt' ? 'prompt_tokens 基线和金丝雀签名' : 'prompt_tokens 基线'
  if (!window.confirm(`重置 ${row.account_name} · ${row.upstream_model} 的 ${what}？下次全部通过时会重新记录。`)) return
  try {
    await resetBaseline(row.account_id, row.upstream_model)
    notice.value = '基线已重置'
    error.value = ''
  } catch (cause) {
    report(cause)
  }
  await refresh(false)
}

let timer: ReturnType<typeof setInterval> | undefined
let nextRefresh = 0
onMounted(async () => {
  await refresh()
  nextRefresh = Date.now() + 30000
  timer = setInterval(() => {
    if (document.hidden || busy.value || checking.value) return
    const now = Date.now()
    const polling = now < pollUntil
    if (!polling) runningLocal.value = false
    // 手动全部体检后 3 分钟内每 5 秒刷新一次，平时 30 秒一次。
    if (now >= nextRefresh || (polling && now >= nextRefresh - 25000)) {
      nextRefresh = now + 30000
      void refresh(false)
    }
  }, 1000)
})
onBeforeUnmount(() => clearInterval(timer))
</script>

<style scoped>
.fidelity-label {
  @apply text-xs font-medium text-gray-600 dark:text-gray-300;
}
</style>
