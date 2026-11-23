<template>
  <span class="pb-flaps" role="img" :aria-label="value">
    <span
      v-for="(cell, index) in cells"
      :key="index"
      class="pb-flap"
      :class="{ narrow: cell.narrow, tick: cell.tick }"
      aria-hidden="true"
      @animationend="cell.tick = false"
    >{{ cell.char }}</span>
  </span>
</template>

<script setup lang="ts">
import { onBeforeUnmount, reactive, watch } from 'vue'

/**
 * 机场翻牌式数字：值变化时每一位先滚过几个数字再停到目标值。
 * quick 为 true（如拖动滑块时）只做一次翻动，不滚动。
 */
const props = defineProps<{ value: string; quick?: boolean }>()

interface Cell {
  char: string
  narrow: boolean
  tick: boolean
}

const cells = reactive<Cell[]>([])
const timers = new Map<number, ReturnType<typeof setInterval>>()
const reducedMotion =
  typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches === true

function stop(index: number) {
  const timer = timers.get(index)
  if (timer !== undefined) {
    clearInterval(timer)
    timers.delete(index)
  }
}

function settle(index: number, target: string) {
  const cell = cells[index]
  if (!cell) return
  cell.char = target
  cell.tick = !reducedMotion
}

function render(value: string) {
  const chars = [...value]
  for (let i = chars.length; i < cells.length; i += 1) stop(i)
  cells.length = chars.length
  chars.forEach((target, index) => {
    const narrow = target === '.' || target === ','
    const existing = cells[index]
    if (!existing) {
      cells[index] = { char: target, narrow, tick: false }
    } else {
      existing.narrow = narrow
      if (existing.char === target && !timers.has(index)) return
    }
    stop(index)
    if (reducedMotion || props.quick || !/\d/.test(target)) {
      settle(index, target)
      return
    }
    const steps = 5 + index * 3
    let step = 0
    timers.set(
      index,
      setInterval(() => {
        step += 1
        if (step >= steps) {
          stop(index)
          settle(index, target)
          return
        }
        const cell = cells[index]
        if (!cell) return
        cell.char = String((Number(target) + steps - step) % 10)
        cell.tick = true
      }, 58)
    )
  })
}

watch(() => props.value, render, { immediate: true })

onBeforeUnmount(() => {
  for (const index of [...timers.keys()]) stop(index)
})
</script>

<style scoped>
.pb-flaps {
  display: inline-flex;
  gap: 4px;
  perspective: 400px;
}

.pb-flap {
  position: relative;
  display: grid;
  width: 0.72em;
  height: 1.18em;
  place-items: center;
  border-radius: 4px;
  background: #171714;
  color: #f6f2e8;
  font-family: var(--bird-font-headline);
  font-size: clamp(46px, 5.4vw, 76px);
  font-variant-numeric: tabular-nums;
  font-weight: 400;
  line-height: 1;
  transform-origin: 50% 50%;
}

.pb-flap.narrow {
  width: 0.34em;
}

.pb-flap::after {
  position: absolute;
  top: 50%;
  right: 0;
  left: 0;
  height: 2px;
  margin-top: -1px;
  background: rgba(230, 200, 75, 0.55);
  content: '';
}

.pb-flap.tick {
  animation: pb-flap 0.11s ease-out;
}

@keyframes pb-flap {
  from {
    filter: brightness(1.7);
    transform: rotateX(-82deg);
  }
  to {
    filter: none;
    transform: rotateX(0);
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-flap.tick {
    animation: none;
  }
}
</style>
