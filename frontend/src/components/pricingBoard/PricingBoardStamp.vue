<template>
  <div class="pb-stamp" :class="{ plain }" role="img" :aria-label="label">
    <small>{{ eyebrow }}</small>
    <b>{{ value }}</b>
    <i v-if="unit">{{ unit }}</i>
    <em>{{ note }}</em>
  </div>
</template>

<script setup lang="ts">
/**
 * 价签印章：红色油墨章盖出「相当于官方 X 折」。plain 为蓝色的非折扣章（按张计费等）。
 * 「盖下去」的动画由外层卡片进入视口时加的 .in 类触发（见 PricingBoardFare）。
 */
defineProps<{
  eyebrow: string
  value: string
  unit?: string
  note: string
  label: string
  plain?: boolean
}>()
</script>

<style scoped>
.pb-stamp {
  --pb-stamp-ink: var(--pb-red-ink);
  position: relative;
  display: inline-grid;
  align-items: baseline;
  justify-content: start;
  padding: 9px 15px 0;
  border: 2.5px solid var(--pb-stamp-ink);
  background: color-mix(in srgb, var(--pb-stamp-ink) 7%, transparent);
  color: var(--pb-stamp-ink);
  column-gap: 4px;
  filter: url(#pb-rough);
  font-family: var(--bird-font-headline);
  grid-template-columns: auto auto;
  transform: rotate(-4deg);
  transform-origin: 30% 60%;
}

.pb-stamp.plain {
  --pb-stamp-ink: var(--pb-blue-ink);
}

.pb-stamp::before {
  position: absolute;
  border: 1px solid var(--pb-stamp-ink);
  content: '';
  inset: 3px;
  pointer-events: none;
}

.pb-stamp small {
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 650;
  grid-column: 1 / -1;
  letter-spacing: 0.2em;
  line-height: 1;
  text-transform: uppercase;
}

.pb-stamp b {
  font-size: 48px;
  font-variant-numeric: tabular-nums;
  font-weight: 400;
  line-height: 1.02;
}

.pb-stamp.plain b {
  font-size: 32px;
}

.pb-stamp i {
  font-size: 25px;
  font-style: normal;
}

.pb-stamp em {
  margin: 6px -15px 0;
  padding: 5px 15px;
  background: var(--pb-stamp-ink);
  color: var(--pb-card);
  font-family: var(--bird-font-mono);
  font-size: 11.5px;
  font-style: normal;
  font-weight: 700;
  grid-column: 1 / -1;
  letter-spacing: 0.1em;
  line-height: 1.2;
  text-align: center;
  white-space: nowrap;
}

@media (max-width: 700px) {
  .pb-stamp b {
    font-size: 38px;
  }

  .pb-stamp.plain b {
    font-size: 28px;
  }

  .pb-stamp i {
    font-size: 20px;
  }
}
</style>
