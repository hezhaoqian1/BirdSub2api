<template>
  <!-- 切换分组面板：左侧选厂商，右侧沿用原有的分组列表样式。 -->
  <div class="w-[33rem] max-w-full" @keydown.esc.stop="emit('close')">
    <!-- 搜索覆盖所有厂商，因此横跨左右两栏 -->
    <label class="flex items-center gap-2 border-b border-gray-100 px-4 py-2.5 dark:border-dark-700">
      <Icon name="search" size="sm" class="shrink-0 text-gray-400" aria-hidden="true" />
      <input
        v-model="searchQuery"
        type="text"
        class="w-full bg-transparent text-sm text-gray-900 placeholder:text-gray-400 focus:outline-none dark:text-gray-100 dark:placeholder:text-dark-400"
        :placeholder="t('keys.searchAllGroups')"
        :aria-label="t('keys.searchAllGroups')"
      />
    </label>

    <!-- 高度固定：切换厂商时面板不跳动，向上弹出时按钮也不会从光标下移走 -->
    <div class="flex h-[min(22rem,55vh)]">
      <div
        v-if="vendors.length > 0"
        role="tablist"
        aria-orientation="vertical"
        :aria-label="t('keys.providerLabel')"
        class="flex w-[4.75rem] shrink-0 flex-col gap-0.5 overflow-y-auto border-r border-gray-100 p-1.5 sm:w-36 dark:border-dark-700"
      >
        <button
          v-for="vendor in vendors"
          :key="vendor.platform"
          type="button"
          role="tab"
          :data-vendor="vendor.platform"
          :aria-selected="activeVendor === vendor.platform"
          class="flex shrink-0 flex-col items-center gap-1 rounded-lg px-1 py-1.5 text-[11px] leading-4 transition-colors sm:flex-row sm:gap-2 sm:px-2.5 sm:py-2.5 sm:text-sm sm:leading-5"
          :class="activeVendor === vendor.platform
            ? [platformBadgeLightClass(vendor.platform), 'font-semibold']
            : 'text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700'"
          @click="selectVendor(vendor.platform)"
        >
          <PlatformIcon
            :platform="vendor.platform"
            size="sm"
            class="shrink-0"
            :class="activeVendor !== vendor.platform && platformIconClass(vendor.platform)"
            aria-hidden="true"
          />
          <span class="max-w-full truncate">{{ vendor.label }}</span>
        </button>
      </div>

      <div ref="listRef" class="relative min-w-0 flex-1 overflow-y-auto p-1.5">
        <button
          v-if="allowNone && !isSearching"
          type="button"
          data-group="none"
          :class="[ROW_CLASS, currentGroupId ? ROW_IDLE_CLASS : ROW_CURRENT_CLASS]"
          @click="emit('select', null)"
        >
          <span class="italic text-gray-500">{{ t('admin.users.none') }}</span>
          <Icon v-if="!currentGroupId" name="check" size="sm" :stroke-width="2" class="text-primary-600 dark:text-primary-400" aria-hidden="true" />
        </button>
        <button
          v-for="group in visibleGroups"
          :key="group.id"
          type="button"
          :data-group="group.id"
          :aria-current="group.id === currentGroupId || undefined"
          :class="[ROW_CLASS, group.id === currentGroupId ? ROW_CURRENT_CLASS : ROW_IDLE_CLASS]"
          @click="emit('select', group.id)"
        >
          <GroupOptionItem
            :name="group.name"
            :platform="group.platform"
            :subscription-type="group.subscription_type"
            :rate-multiplier="group.rate_multiplier"
            :user-rate-multiplier="userRates?.[group.id]"
            :peak-rate-enabled="group.peak_rate_enabled"
            :peak-start="group.peak_start"
            :peak-end="group.peak_end"
            :peak-rate-multiplier="group.peak_rate_multiplier"
            :description="group.description?.trim()"
            :selected="group.id === currentGroupId"
          />
        </button>
        <div v-if="visibleGroups.length === 0" class="py-4 text-center text-sm text-gray-400 dark:text-gray-500">
          {{ groups.length === 0 ? t('common.noGroupsAvailable') : t('keys.noGroupFound') }}
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import GroupOptionItem from '@/components/common/GroupOptionItem.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import type { Group, GroupPlatform } from '@/types'
import { platformBadgeLightClass, platformIconClass, platformLabel } from '@/utils/platformColors'

const ROW_CLASS = 'flex w-full items-center justify-between rounded-lg px-3 py-2.5 text-sm transition-colors border-b border-gray-100 last:border-0 dark:border-dark-700'
const ROW_CURRENT_CLASS = 'bg-primary-50 dark:bg-primary-900/20'
const ROW_IDLE_CLASS = 'hover:bg-gray-100 dark:hover:bg-dark-700'

const props = defineProps<{
  groups: Group[]
  currentGroupId?: number | null
  /** 单独传入：当前分组可能已停用或不再可选，此时 groups 里找不到它 */
  currentPlatform?: GroupPlatform | null
  userRates?: Record<number, number>
  allowNone?: boolean
}>()

const emit = defineEmits<{
  select: [groupId: number | null]
  close: []
}>()

const { t } = useI18n()
const listRef = ref<HTMLElement | null>(null)
const searchQuery = ref('')
const pickedVendor = ref<GroupPlatform | null>(null)

const isSearching = computed(() => searchQuery.value.trim() !== '')

// 只列出有分组可选的厂商；先后沿用分组本身的排序，后台拖拽调整后这里随之变化。
const vendors = computed(() => {
  const byPlatform = new Map<GroupPlatform, Group[]>()
  for (const group of props.groups) {
    const siblings = byPlatform.get(group.platform)
    if (siblings) siblings.push(group)
    else byPlatform.set(group.platform, [group])
  }
  return [...byPlatform].map(([platform, groups]) => ({ platform, label: platformLabel(platform), groups }))
})

// 默认停在当前分组所属的厂商；用户点过之后以用户选择为准。
const browsingVendor = computed(() => {
  const preferred = pickedVendor.value ?? props.currentPlatform
  return vendors.value.find((vendor) => vendor.platform === preferred) ?? vendors.value[0]
})
// 搜索跨所有厂商，此时不高亮任何一家。
const activeVendor = computed(() => isSearching.value ? null : browsingVendor.value?.platform)

const visibleGroups = computed(() => {
  const query = searchQuery.value.trim().toLowerCase()
  if (!query) return browsingVendor.value?.groups ?? []
  return vendors.value.flatMap((vendor) => vendor.groups).filter((group) =>
    group.name.toLowerCase().includes(query) ||
    group.description?.toLowerCase().includes(query)
  )
})

function selectVendor(platform: GroupPlatform) {
  pickedVendor.value = platform
  searchQuery.value = ''
}

async function revealCurrentGroup() {
  await nextTick()
  const list = listRef.value
  if (!list) return
  const current = isSearching.value ? null : list.querySelector<HTMLElement>('[aria-current]')
  list.scrollTop = current ? Math.max(0, current.offsetTop - (list.clientHeight - current.offsetHeight) / 2) : 0
}

onMounted(revealCurrentGroup)
watch([activeVendor, searchQuery], revealCurrentGroup)
</script>
