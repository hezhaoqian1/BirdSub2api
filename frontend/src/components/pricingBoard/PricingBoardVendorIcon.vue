<template>
  <span v-if="sample" class="pb-vicon" :class="{ mono }" aria-hidden="true">
    <ModelIcon :model="sample" :size="size" />
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import ModelIcon from '@/components/common/ModelIcon.vue'
import type { BoardVendorId } from '@/utils/pricingBoard'

const props = withDefaults(
  defineProps<{
    vendor: BoardVendorId
    /** 图标边长，可用 em 跟随所在文字的字号。 */
    size?: string
  }>(),
  { size: '1em' }
)

/** ModelIcon 按模型名识别厂商，这里给每个家族一个代表名；other 没有图标。 */
const SAMPLE: Partial<Record<BoardVendorId, string>> = {
  claude: 'claude',
  gpt: 'gpt',
  gemini: 'gemini',
  grok: 'grok',
  deepseek: 'deepseek',
  kimi: 'kimi',
  glm: 'glm',
  qwen: 'qwen'
}

/** 官方标志本身是黑色的家族：改为跟随文字颜色，深色模式下才看得见。 */
const MONO: ReadonlySet<BoardVendorId> = new Set<BoardVendorId>(['gpt', 'grok', 'kimi'])

const sample = computed(() => SAMPLE[props.vendor] ?? '')
const mono = computed(() => MONO.has(props.vendor))
</script>

<style scoped>
.pb-vicon {
  display: inline-flex;
  flex: none;
  line-height: 0;
}

.pb-vicon.mono :deep(path) {
  fill: currentColor;
}
</style>
