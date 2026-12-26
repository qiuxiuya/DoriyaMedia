<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api } from '../api.js'
import AppIcon from '../components/AppIcon.vue'
import BangumiCard from '../components/BangumiCard.vue'
import BangumiSettingsDialog from '../components/BangumiSettingsDialog.vue'
import EmptyState from '../components/EmptyState.vue'
import SkeletonGrid from '../components/SkeletonGrid.vue'
import { toast } from '../toast.js'

const PAGE_SIZE = 50

const filters = [
  { value: 3, label: '在看' },
  { value: 1, label: '想看' },
  { value: 2, label: '看过' },
  { value: 4, label: '搁置' },
  { value: 5, label: '抛弃' },
]

const activeFilter = ref(3)
const account = ref(null)
const items = ref([])
const total = ref(0)
const offset = ref(0)
const hasMore = ref(false)
const connected = ref(false)
const initialized = ref(false)
const loading = ref(true)
const loadingMore = ref(false)
const pulling = ref(false)
const error = ref('')
const settingsOpen = ref(false)
const stale = ref(false)
let recoveryTimer
let requestSeq = 0

const filterLabel = computed(() => filters.find((f) => f.value === activeFilter.value)?.label || '在看')
const shownCount = computed(() => items.value.length)

async function load({ append = false, refresh = false } = {}) {
  if (append && (loadingMore.value || !hasMore.value)) return

  const seq = append ? requestSeq : ++requestSeq
  if (append) {
    loadingMore.value = true
  } else {
    loading.value = true
    error.value = ''
  }

  try {
    const q = new URLSearchParams({
      type: String(activeFilter.value),
      offset: String(append ? offset.value : 0),
      limit: String(PAGE_SIZE),
    })
    if (refresh) q.set('refresh', '1')
    const data = await api.get(`/api/bangumi/collections?${q}`)
    if (seq !== requestSeq) return

    const safe = data?.account || data || {}
    account.value = {
      username: safe.username || '',
      nickname: safe.nickname || safe.username || '',
      avatar_url: safe.avatar_url || '',
    }
    connected.value = data?.connected ?? !!safe.username
    stale.value = !!data?.stale || (append && stale.value)

    const incoming = Array.isArray(data?.items) ? data.items : []
    if (append) {
      const seen = new Set(items.value.map((it) => Number(it.subject_id)))
      items.value.push(...incoming.filter((it) => !seen.has(Number(it.subject_id))))
    } else {
      items.value = incoming
    }

    offset.value = incoming.length > 0
      ? Number(data?.offset || 0) + incoming.length
      : Number(data?.offset || 0)
    total.value = Number(data?.total) || 0
    hasMore.value = !!data?.has_more
    error.value = ''
  } catch (e) {
    if (seq === requestSeq) error.value = e.message
  } finally {
    if (seq === requestSeq) {
      initialized.value = true
      loading.value = false
      loadingMore.value = false
    }
  }
}

async function pull() {
  if (loading.value || loadingMore.value || pulling.value) return
  pulling.value = true
  try {
    await load({ refresh: true })
    if (!error.value) toast.ok('已从 Bangumi 拉取最新收藏')
  } finally {
    pulling.value = false
  }
}

function chooseFilter(value) {
  if (activeFilter.value !== value) activeFilter.value = value
}

// Poll only the local status while waiting. The server owns all API probes.
watch(() => stale.value || !!error.value, (waiting) => {
  clearInterval(recoveryTimer)
  if (!waiting) return
  recoveryTimer = setInterval(async () => {
    if (document.hidden || loading.value || loadingMore.value || settingsOpen.value) return
    const seq = requestSeq
    try {
      const status = await api.get('/api/bangumi/account')
      if (seq === requestSeq && status.api_state !== 'offline' && (stale.value || error.value)) await load()
    } catch { /* The next poll can retry the local status. */ }
  }, 30000)
})
onBeforeUnmount(() => { clearInterval(recoveryTimer); requestSeq++ })
watch(activeFilter, () => load())
watch(settingsOpen, (open, wasOpen) => {
  if (wasOpen && !open) load()
})
onMounted(load)
</script>

<template>
  <div class="page bangumi-page">
    <p v-if="stale && !error" role="status" class="tiny mt-4">Bangumi 暂时不可用，正在显示上次的收藏缓存。恢复后将自动更新。</p>
    <div v-if="error && connected" class="flash err mt-4">
      <AppIcon name="alert" :size="16" />
      <span>{{ error }}</span>
      <button class="retry" @click="load()">重试</button>
    </div>

    <template v-if="loading && !initialized">
      <div class="loading-head">
        <div class="sk line" style="width:260px;height:24px"></div>
        <div class="sk line mt-3" style="width:170px;height:11px"></div>
        <p class="tiny mt-3">正在读取 Bangumi 收藏…</p>
      </div>
      <SkeletonGrid :count="14" />
    </template>

    <template v-else-if="!connected && error">
      <EmptyState
        class="mt-5"
        icon="alert"
        title="暂时无法读取 Bangumi 收藏"
        text="可能是 Bangumi 或网络暂时不可用,请稍后重试。"
      >
        <button class="btn" @click="settingsOpen = true">追番设置</button>
        <button class="btn" @click="load()">
          <AppIcon name="refresh" :size="15" /> 重新读取
        </button>
      </EmptyState>
    </template>

    <template v-else-if="!connected">
      <section class="connect-panel">
        <div class="connect-icon"><AppIcon name="bookmark" :size="28" /></div>
        <div class="connect-copy">
          <span class="eyebrow">Connect once</span>
          <h2>把 Bangumi 收藏搬到这里</h2>
          <p>每位用户可绑定自己的 Bangumi 账户,同步展示收藏、已看集数与可播放的番剧。</p>
          <div class="connect-actions">
            <button class="btn primary" @click="settingsOpen = true">
              <AppIcon name="link" :size="16" /> 连接 Bangumi
            </button>
            <a
              class="btn"
              href="https://next.bgm.tv/demo/access-token"
              target="_blank"
              rel="noopener noreferrer"
            >
              <AppIcon name="external" :size="15" /> 获取个人令牌
            </a>
          </div>
        </div>
        <div class="connect-steps">
          <div><b>01</b><span>绑定账户</span><small>令牌加密保存在服务器</small></div>
          <div><b>02</b><span>读取收藏</span><small>弹幕站和本地库分开标记</small></div>
          <div><b>03</b><span>继续观看</span><small>已收录内容直接进入详情</small></div>
        </div>
      </section>
    </template>

    <template v-else>
      <div class="collection-toolbar">
        <div class="filter-scroll no-scrollbar" role="tablist" aria-label="收藏状态">
          <button
            v-for="f in filters"
            :key="f.value"
            class="filter-chip"
            :class="{ on: activeFilter === f.value }"
            role="tab"
            :aria-selected="activeFilter === f.value"
            @click="chooseFilter(f.value)"
          >{{ f.label }}</button>
        </div>
        <div class="toolbar-actions">
          <a
            class="bangumi-link"
            :href="`https://bgm.tv/anime/list/${account?.username || ''}`"
            target="_blank"
            rel="noopener noreferrer"
          >
            在 Bangumi 打开 <AppIcon name="external" :size="12" />
          </a>
          <button
            class="btn sm pull-btn"
            title="从 Bangumi 拉取最新收藏（跳过缓存）"
            :disabled="loading || loadingMore || pulling"
            @click="pull"
          >
            <AppIcon name="refresh" :size="14" :class="{ spin: loading }" />
            {{ loading ? '拉取中…' : '拉取' }}
          </button>
          <button class="icon-btn round" title="刷新收藏" :disabled="loading" @click="load()">
            <AppIcon name="refresh" :size="17" :class="{ spin: loading }" />
          </button>
          <button class="icon-btn round" title="追番设置" @click="settingsOpen = true">
            <AppIcon name="settings" :size="17" />
          </button>
        </div>
      </div>

      <div class="result-head">
        <div>
          <span class="eyebrow">{{ filterLabel }}</span>
          <h2>{{ filterLabel }}的动画</h2>
        </div>
        <span class="result-count">
          <b>{{ shownCount }}</b> / {{ total }} 部
        </span>
      </div>

      <div v-if="items.length" v-reveal.stagger class="bgm-grid">
        <BangumiCard
          v-for="(item, i) in items"
          :key="item.subject_id"
          :item="item"
          :index="Math.min(i, 18)"
        />
      </div>

      <EmptyState
        v-else-if="!loading"
        icon="bookmark"
        :title="`没有${filterLabel}的动画`"
        text="换一个收藏状态看看，或者到 Bangumi 添加一些动画。"
      >
        <a
          class="btn"
          href="https://bgm.tv/anime"
          target="_blank"
          rel="noopener noreferrer"
        ><AppIcon name="external" :size="15" /> 浏览 Bangumi 动画</a>
      </EmptyState>

      <div v-if="hasMore" class="load-more">
        <button class="btn" :disabled="loadingMore" @click="load({ append: true })">
          <AppIcon name="refresh" :size="15" :class="{ spin: loadingMore }" />
          {{ loadingMore ? '正在读取…' : `继续加载（还有 ${Math.max(0, total - shownCount)} 部）` }}
        </button>
      </div>
    </template>

    <BangumiSettingsDialog v-model:open="settingsOpen" />
  </div>
</template>

<style scoped>
.bangumi-page { padding-top: clamp(20px, 3vw, 36px); }

.retry {
  margin-left: auto;
  color: var(--brand);
  font-size: var(--fs-12);
  font-weight: 650;
}
.loading-head { margin: var(--sp-6) 0 var(--sp-5); }

.connect-panel {
  position: relative;
  display: grid;
  grid-template-columns: auto minmax(0, 1fr);
  gap: 22px;
  margin-top: var(--sp-5);
  padding: clamp(24px, 4vw, 40px);
  overflow: hidden;
  border: 1px solid var(--line-1);
  border-radius: var(--r-l);
  background:
    radial-gradient(80% 160% at 100% 0%, rgba(240, 169, 46, 0.08), transparent 60%),
    var(--bg-1);
}
.connect-icon {
  display: grid;
  place-items: center;
  width: 58px;
  height: 58px;
  border-radius: 17px;
  color: #f3b1c1;
  border: 1px solid rgba(240, 145, 168, 0.25);
  background: rgba(240, 145, 168, 0.08);
}
.connect-copy { max-width: 780px; }
.connect-copy h2 { margin-top: 5px; font-size: clamp(24px, 3vw, 36px); letter-spacing: -0.035em; }
.connect-copy p { max-width: 68ch; margin: 12px 0 0; color: var(--text-3); line-height: 1.72; }
.connect-actions { display: flex; flex-wrap: wrap; gap: 10px; margin-top: 20px; }
.connect-steps {
  grid-column: 1 / -1;
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 1px;
  margin-top: 6px;
  overflow: hidden;
  border: 1px solid var(--line-1);
  border-radius: var(--r-m);
  background: var(--line-1);
}
.connect-steps div {
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 2px 10px;
  padding: 14px 16px;
  background: rgba(255, 255, 255, 0.022);
}
.connect-steps b { grid-row: 1 / span 2; color: var(--brand); font-family: var(--font-mono); font-size: 11px; }
.connect-steps span { font-size: var(--fs-12); font-weight: 650; }
.connect-steps small { color: var(--text-4); font-size: 10.5px; }

.collection-toolbar {
  position: sticky;
  top: calc(var(--header-h) + 10px);
  z-index: 650;
  display: flex;
  align-items: center;
  gap: var(--sp-3);
  margin: var(--sp-5) 0 var(--sp-6);
  padding: 9px;
  border: 1px solid var(--line-1);
  border-radius: var(--r-pill);
  background: rgba(10, 12, 16, 0.84);
  box-shadow: 0 10px 34px rgba(0, 0, 0, 0.25);
  backdrop-filter: blur(20px) saturate(1.3);
  -webkit-backdrop-filter: blur(20px) saturate(1.3);
}
.filter-scroll { display: flex; align-items: center; gap: 3px; overflow-x: auto; flex: 1; }
.filter-chip {
  height: 34px;
  padding: 0 16px;
  border-radius: var(--r-pill);
  color: var(--text-3);
  font-size: var(--fs-12);
  font-weight: 650;
  white-space: nowrap;
  transition: color var(--t-fast), background var(--t-fast), box-shadow var(--t-fast);
}
.filter-chip:hover { color: var(--text-1); background: rgba(255, 255, 255, 0.05); }
.filter-chip.on {
  color: var(--brand-ink);
  background: var(--brand);
  box-shadow: 0 5px 16px rgba(240, 169, 46, 0.2);
}
.toolbar-actions { display: flex; align-items: center; gap: 2px; flex: none; }
.pull-btn {
  height: 34px;
  margin-right: 4px;
  padding: 0 11px;
  gap: 5px;
  font-size: var(--fs-12);
  white-space: nowrap;
}
.bangumi-link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  margin-right: 4px;
  color: var(--text-4);
  font-size: 10.5px;
  font-weight: 600;
}
.bangumi-link:hover { color: var(--text-2); }

.result-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 20px;
  margin-bottom: var(--sp-4);
}
.result-head h2 { margin-top: 5px; font-size: clamp(22px, 2.7vw, 32px); letter-spacing: -0.035em; }
.result-count { color: var(--text-4); font-size: var(--fs-12); font-variant-numeric: tabular-nums; }
.result-count b { color: var(--text-2); font-size: var(--fs-16); }
.bgm-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 164px), 1fr));
  gap: 30px 18px;
}
.load-more { display: flex; justify-content: center; margin-top: var(--sp-7); }
.spin { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }

@media (max-width: 900px) {
  .bangumi-link { display: none; }
}
@media (max-width: 720px) {
  .bangumi-page { padding-top: 14px; }
  .connect-panel { grid-template-columns: 1fr; padding: 22px; }
  .connect-icon { width: 48px; height: 48px; border-radius: 14px; }
  .connect-steps { grid-template-columns: 1fr; }
  .connect-steps div { padding: 11px 13px; }
  .collection-toolbar {
    top: calc(var(--header-h) + 6px);
    margin: var(--sp-4) 0 var(--sp-5);
    border-radius: var(--r-m);
    padding: 7px;
  }
  .filter-chip { height: 32px; padding: 0 13px; }
  .pull-btn { height: 32px; padding: 0 9px; }
  .toolbar-actions .icon-btn { width: 32px; height: 32px; }
  .result-head { margin-top: var(--sp-2); }
  .bgm-grid { gap: 24px 12px; }
}
@media (max-width: 430px) {
  .connect-actions .btn { flex: 1 1 auto; justify-content: center; }
  .bgm-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .result-count { font-size: 10.5px; }
}
</style>
