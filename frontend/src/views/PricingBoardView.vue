<template>
  <!-- 后台内嵌形态：?embedded=1 且已登录，套完整后台布局 -->
  <AppLayout v-if="isEmbedded">
    <PricingBoardContent :response="data" :loading="loading" :error="loadFailed" embedded />
  </AppLayout>

  <!-- 独立形态：自带刊头与底部行动条 -->
  <PricingBoardContent v-else class="pb-page" :response="data" :loading="loading" :error="loadFailed">
    <template #mast>
      <header class="pb-mast">
        <router-link to="/home" class="pb-brand" :aria-label="siteName">
          <span class="pb-wingmark" aria-hidden="true"><i></i><i></i><i></i></span>
          <span>{{ siteName }}</span>
        </router-link>
        <div class="pb-issue" aria-hidden="true">
          {{ t('pricingBoard.mast.issueLine1') }}<br />{{ t('pricingBoard.mast.issueLine2') }}
        </div>
        <nav class="pb-mast-actions" :aria-label="t('pricingBoard.mast.navLabel')">
          <LocaleSwitcher />
          <button
            class="pb-icon-action"
            type="button"
            :title="isDark ? t('home.switchToLight') : t('home.switchToDark')"
            :aria-label="isDark ? t('home.switchToLight') : t('home.switchToDark')"
            @click="toggleTheme"
          >
            <Icon :name="isDark ? 'sun' : 'moon'" size="sm" />
          </button>
          <a v-if="docUrl" class="pb-mast-link" :href="docUrl" target="_blank" rel="noopener noreferrer">{{ t('home.docs') }}</a>
          <router-link class="pb-mast-link pb-login" :to="loginDestination">{{ loginLabel }}</router-link>
          <router-link class="pb-build" :to="primaryDestination">{{ primaryLabel }} <span aria-hidden="true">↗</span></router-link>
        </nav>
      </header>
    </template>

    <template #footer>
      <section class="pb-cta">
        <p>
          {{ t('pricingBoard.cta.title') }}
          <small>{{ t('pricingBoard.cta.note') }}</small>
        </p>
        <router-link :to="primaryDestination">{{ primaryLabel }} <span aria-hidden="true">↗</span></router-link>
      </section>
    </template>
  </PricingBoardContent>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import LocaleSwitcher from '@/components/common/LocaleSwitcher.vue'
import Icon from '@/components/icons/Icon.vue'
import PricingBoardContent from '@/components/pricingBoard/PricingBoardContent.vue'
import { getPricingBoard, type PricingBoardResponse } from '@/api/pricingBoard'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { resolveDisplaySiteName } from '@/utils/branding'
import { applySavedTheme } from '@/utils/theme'
import { sanitizeUrl } from '@/utils/url'

const route = useRoute()
const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()

// embedded=1 但未登录（如转发的链接）自动降级为独立形态。
const isEmbedded = computed(() => route.query.embedded === '1' && authStore.isAuthenticated)

const data = ref<PricingBoardResponse | null>(null)
const loading = ref(true)
const loadFailed = ref(false)

const siteName = computed(() =>
  resolveDisplaySiteName(appStore.cachedPublicSettings?.site_name || appStore.siteName)
)
const docUrl = computed(() => sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''))
const registrationEnabled = computed(() => appStore.cachedPublicSettings?.registration_enabled === true)
const dashboardPath = computed(() => (authStore.isAdmin ? '/admin/dashboard' : '/dashboard'))
const loginDestination = computed(() =>
  authStore.isAuthenticated ? dashboardPath.value : { path: '/login', query: { redirect: route.fullPath } }
)
const loginLabel = computed(() => (authStore.isAuthenticated ? t('home.dashboard') : t('home.login')))
const primaryDestination = computed(() => {
  if (authStore.isAuthenticated) return dashboardPath.value
  return registrationEnabled.value ? '/register' : '/login'
})
const primaryLabel = computed(() => {
  if (authStore.isAuthenticated) return t('home.goToDashboard')
  return registrationEnabled.value ? t('pricingBoard.cta.register') : t('pricingBoard.cta.login')
})

const isDark = ref(document.documentElement.classList.contains('dark'))

function toggleTheme() {
  isDark.value = !isDark.value
  document.documentElement.classList.toggle('dark', isDark.value)
  localStorage.setItem('theme', isDark.value ? 'dark' : 'light')
}

onMounted(async () => {
  isDark.value = applySavedTheme()
  // 独立形态的刊头需要站点名/文档地址；有 __APP_CONFIG__ 注入时同步命中缓存。
  void appStore.fetchPublicSettings()
  try {
    data.value = await getPricingBoard()
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
})
</script>

<style scoped>
.pb-page {
  min-height: 100vh;
}

.pb-mast {
  position: relative;
  z-index: 25;
  display: flex;
  min-height: 68px;
  align-items: center;
  padding: 12px var(--pb-gutter);
  border-bottom: 1px solid var(--pb-ink);
  gap: 22px;
}

.pb-brand {
  display: inline-flex;
  align-items: center;
  font-family: var(--bird-font-display);
  font-size: 27px;
  font-weight: 600;
  gap: 11px;
  letter-spacing: -0.02em;
}

.pb-wingmark {
  display: grid;
  width: 27px;
  gap: 4px;
}

.pb-wingmark i {
  display: block;
  height: 3px;
  background: var(--pb-blue);
}

.pb-wingmark i:nth-child(1) {
  width: 27px;
}

.pb-wingmark i:nth-child(2) {
  width: 20px;
  background: var(--pb-red);
}

.pb-wingmark i:nth-child(3) {
  width: 13px;
  background: var(--pb-yellow);
}

.pb-issue {
  color: var(--pb-muted);
  font-family: var(--bird-font-mono);
  font-size: 10.5px;
  font-weight: 600;
  letter-spacing: 0.12em;
  line-height: 1.45;
  text-transform: uppercase;
}

.pb-mast-actions {
  display: flex;
  align-items: center;
  margin-left: auto;
  font-size: 14px;
  gap: 18px;
}

.pb-mast-link {
  transition: color 0.16s ease;
  white-space: nowrap;
}

.pb-mast-link:hover {
  color: var(--pb-red-ink);
}

.pb-login {
  color: var(--pb-red-ink);
  font-weight: 700;
}

.pb-icon-action {
  display: inline-grid;
  width: 34px;
  height: 34px;
  border: 1px solid var(--pb-line);
  background: transparent;
  color: inherit;
  cursor: pointer;
  place-items: center;
  transition: border-color 0.16s ease;
}

.pb-icon-action:hover {
  border-color: var(--pb-ink);
}

.pb-build {
  padding: 9px 15px;
  border: 1px solid var(--pb-ink);
  background: var(--pb-ink);
  color: var(--pb-paper);
  font-weight: 650;
  transition:
    transform 0.16s ease,
    background 0.16s ease,
    border-color 0.16s ease,
    color 0.16s ease;
  white-space: nowrap;
}

.pb-build:hover {
  border-color: var(--pb-blue);
  background: var(--pb-blue);
  color: #fff;
  transform: translateY(-2px);
}

.pb-cta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  padding: 34px var(--pb-gutter);
  border-top: 1px solid var(--pb-ink);
  background: var(--pb-band);
  color: var(--pb-band-ink);
  gap: 20px;
}

.pb-cta p {
  margin: 0;
  font-size: clamp(22px, 2.6vw, 32px);
  font-weight: 640;
  letter-spacing: -0.015em;
}

.pb-cta p small {
  display: block;
  margin-top: 6px;
  color: var(--pb-yellow);
  font-family: var(--bird-font-mono);
  font-size: 12px;
  font-weight: 500;
  letter-spacing: 0.06em;
  line-height: 1.5;
}

.pb-cta a {
  padding: 14px 22px;
  border: 1px solid var(--pb-red);
  background: var(--pb-red);
  box-shadow: 5px 5px 0 var(--pb-yellow);
  color: #fff;
  font-size: 16px;
  font-weight: 700;
  transition: transform 0.16s ease;
  white-space: nowrap;
}

.pb-cta a:hover {
  transform: translateY(-3px);
}

@media (max-width: 1040px) {
  .pb-issue {
    display: none;
  }
}

@media (max-width: 700px) {
  .pb-mast {
    gap: 12px;
  }

  .pb-mast-actions {
    gap: 12px;
  }

  .pb-mast-actions .pb-mast-link:not(.pb-login),
  .pb-mast-actions .pb-build {
    display: none;
  }

  .pb-brand {
    font-size: 23px;
  }
}

@media (prefers-reduced-motion: reduce) {
  .pb-build,
  .pb-cta a {
    transition: none;
  }
}
</style>
