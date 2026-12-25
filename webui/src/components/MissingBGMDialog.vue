<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { api } from '../api.js'
import AppIcon from './AppIcon.vue'

const props = defineProps({
  library: { type: Object, required: true },
})
const emit = defineEmits(['close'])

const dialog = ref(null)
const loading = ref(true)
const error = ref('')
const tab = ref('missing')
const items = ref([])
const keyword = ref('')
const autoBusy = ref(false)
const autoJob = ref(null)
const autoResult = ref(null)
const manual = ref({})
const saving = ref({})
let jobPoll = null
let loadSeq = 0
let previousFocus

const autoRunning = computed(() => !!autoJob.value?.running)
const autoButtonBusy = computed(() => autoBusy.value || autoRunning.value)
const progressPercent = computed(() => {
  const j = autoJob.value
  if (!j) return 0
  if (j.finished) return 100
  if (!j.total) return 0
  return Math.max(0, Math.min(100, Math.round(((j.done || 0) / j.total) * 100)))
})
const progressText = computed(() => {
  const j = autoJob.value
  if (!j || (!j.running && !j.finished)) return ''
  if (j.error) return '重新补全失败'
  if (j.running) return j.total ? `重新补全中 ${j.done || 0} / ${j.total}` : '重新补全中…'
  const failed = j.failed ? `，${j.failed} 条未匹配` : ''
  return `重新补全完成 ${j.filled || 0} / ${j.total || 0}${failed}`
})

const filtered = computed(() => {
  const k = keyword.value.trim().toLowerCase()
  if (!k) return items.value
  return items.value.filter((it) => {
    const hay = [it.name, it.original_title, it.show_name, String(it.year || ''), String(it.bgm_id || '')].join(' ').toLowerCase()
    return hay.includes(k)
  })
})

const emptyMessage = computed(() => {
  if (items.value.length) return '没有符合筛选条件的条目'
  return tab.value === 'filled' ? '这个媒体库还没有已补全 BGM ID 的条目。' : '这个媒体库没有缺少 BGM ID 的条目。'
})

function typeLabel(it) {
  if (it.type === 'movie') return '电影'
  if (it.type === 'show') return '剧集'
  if (it.type === 'season') return `第 ${it.season} 季`
  return it.type
}

function displayName(it) {
  if (it.type === 'season') return it.show_name || it.name || '(未知剧集)'
  return it.name || '(未命名)'
}

function subLine(it) {
  if (it.type === 'season') {
    const parts = []
    if (it.show_year) parts.push(String(it.show_year))
    if (it.original_title) parts.push(it.original_title)
    parts.push(it.name)
    return parts.join(' · ')
  }
  return [it.year || '', it.original_title || ''].filter(Boolean).join(' · ')
}

function saveDisabled(it) {
  if (saving.value[it.id]) return true
  const raw = String(manual.value[it.id] || '').trim()
  if (!raw) return true
  return it.bgm_id > 0 && Number(raw) === it.bgm_id
}

function saveLabel(it) {
  if (saving.value[it.id]) return '保存中…'
  return it.bgm_id > 0 ? '修改' : '补全'
}

async function load() {
  const seq = ++loadSeq
  loading.value = true
  error.value = ''
  try {
    const query = tab.value === 'filled' ? '?status=filled' : ''
    const data = await api.get(`/api/libraries/${props.library.id}/bgm-missing${query}`)
    if (seq !== loadSeq) return
    const list = data?.items || []
    items.value = list
    const next = {}
    for (const it of list) {
      next[it.id] = it.bgm_id > 0 ? String(it.bgm_id) : ''
    }
    manual.value = next
  } catch (e) {
    if (seq === loadSeq) error.value = e.message
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function switchTab(next) {
  if (tab.value === next) return
  tab.value = next
  keyword.value = ''
  autoResult.value = null
  error.value = ''
  load()
}

function stopJobPoll() {
  if (jobPoll) {
    clearInterval(jobPoll)
    jobPoll = null
  }
}

function startJobPoll() {
  if (jobPoll) return
  jobPoll = setInterval(pollJob, 800)
}

async function pollJob() {
  try {
    const j = await api.get(`/api/libraries/${props.library.id}/bgm-auto-fill`)
    const wasRunning = !!autoJob.value?.running
    applyJob(j, { afterRun: wasRunning })
  } catch (e) {
    stopJobPoll()
    error.value = e.message
  }
}

async function completeJob(j) {
  await load()
  if (j.error) {
    error.value = j.error
  } else {
    autoResult.value = { total: j.total, filled: j.filled, failed: j.failed }
  }
}

function applyJob(j, { afterRun = false } = {}) {
  autoJob.value = j
  if (j?.running) {
    startJobPoll()
    return
  }
  stopJobPoll()
  if (afterRun && j?.finished) completeJob(j)
}

async function syncJob() {
  try {
    const j = await api.get(`/api/libraries/${props.library.id}/bgm-auto-fill`)
    if (j?.running) applyJob(j)
    else if (j?.finished) autoJob.value = j
  } catch {}
}

async function autoFill() {
  if (autoBusy.value || autoRunning.value || loading.value || !items.value.length) return
  const query = tab.value === 'filled' ? '?status=filled' : ''
  autoBusy.value = true
  error.value = ''
  autoResult.value = null
  try {
    const j = await api.post(`/api/libraries/${props.library.id}/bgm-auto-fill${query}`)
    applyJob(j, { afterRun: true })
  } catch (e) {
    error.value = e.message
  } finally {
    autoBusy.value = false
  }
}

async function saveManual(it) {
  const raw = String(manual.value[it.id] || '').trim()
  const id = Number(raw)
  if (!Number.isInteger(id) || id <= 0) {
    error.value = '请输入有效的 Bangumi 条目 ID'
    return
  }
  saving.value = { ...saving.value, [it.id]: true }
  error.value = ''
  try {
    await api.post(`/api/items/${it.id}/bgm-id`, { bgm_id: id })
    await load()
  } catch (e) {
    error.value = e.message
  } finally {
    saving.value = { ...saving.value, [it.id]: false }
  }
}

function close() { emit('close') }

function keydown(event) {
  if (event.key === 'Escape') { event.preventDefault(); close() }
  if (event.key !== 'Tab') return
  const controls = [...(dialog.value?.querySelectorAll('button:not(:disabled), input:not(:disabled)') || [])]
  if (!controls.length) return
  const first = controls[0], last = controls.at(-1)
  if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}

onMounted(async () => {
  previousFocus = document.activeElement
  await load()
  await syncJob()
  await nextTick()
  dialog.value?.querySelector('input')?.focus()
})
onBeforeUnmount(() => {
  stopJobPoll()
  previousFocus?.focus()
})
</script>

<template>
  <div class="modal-mask" @click.self="close" @keydown="keydown">
    <section ref="dialog" class="modal bgm-missing" role="dialog" aria-modal="true" aria-labelledby="bgm-missing-title">
      <div class="modal-head">
        <div>
          <div id="bgm-missing-title" class="card-title">
            <AppIcon name="list" :size="16" />
            「{{ library.name }}」BGM ID
          </div>
          <p class="tiny">
            默认显示缺少 BGM ID 的条目,可切换到已补全条目;支持按 TMDB 播出时间重新补全,也可以手动填写或修改 bgm.tv 条目 ID。
          </p>
        </div>
        <button class="icon-btn close" aria-label="关闭" @click="close"><AppIcon name="close" :size="16" /></button>
      </div>

      <div class="segmented bgm-tabs" role="tablist" aria-label="BGM ID 状态">
        <button
          role="tab" :aria-selected="tab === 'missing'" :class="{ on: tab === 'missing' }"
          @click="switchTab('missing')"
        >缺少 BGM ID</button>
        <button
          role="tab" :aria-selected="tab === 'filled'" :class="{ on: tab === 'filled' }"
          @click="switchTab('filled')"
        >已补全 BGM ID</button>
      </div>

      <div class="top-bar">
        <div class="search-box">
          <AppIcon name="search" :size="14" />
          <input v-model="keyword" class="input" placeholder="按名称或 BGM ID 筛选…" />
          <button v-if="keyword" class="clear" aria-label="清空" @click="keyword = ''"><AppIcon name="close" :size="12" /></button>
        </div>
        <button class="btn primary" :disabled="autoButtonBusy || loading || !items.length" @click="autoFill">
          <AppIcon name="sparkles" :size="14" />
          {{ autoButtonBusy ? '重新补全中…' : '重新补全' }}
        </button>
      </div>

      <div v-if="autoResult" class="flash ok" role="status">
        <AppIcon name="check" :size="14" />
        <span>重新补全完成:成功 {{ autoResult.filled }} / {{ autoResult.total }} 条<span v-if="autoResult.failed">,{{ autoResult.failed }} 条未匹配</span></span>
      </div>
      <div v-if="error" class="flash err"><AppIcon name="alert" :size="14" /> {{ error }}</div>

      <div v-if="loading" class="tiny pad">正在读取…</div>

      <template v-else-if="filtered.length">
        <div class="count-line tiny">
          <span>显示 {{ filtered.length }} / {{ items.length }} 条</span>
          <button class="link" @click="load">刷新</button>
          <span v-if="progressText" class="fill-progress" :class="{ running: autoRunning }">
            <span>{{ progressText }}</span>
            <span class="fill-bar" aria-hidden="true"><i :style="{ width: progressPercent + '%' }"></i></span>
          </span>
        </div>
        <ul class="missing-list">
          <li v-for="it in filtered" :key="it.id" class="missing">
            <div class="body">
              <div class="name">
                {{ displayName(it) }}
                <span class="badge">{{ typeLabel(it) }}</span>
              </div>
              <div v-if="subLine(it)" class="tiny dim">{{ subLine(it) }}</div>
            </div>
            <div class="manual">
              <input
                v-model="manual[it.id]"
                class="input bgm-id-input"
                inputmode="numeric"
                placeholder="BGM ID"
                :disabled="saving[it.id]"
                @keyup.enter="saveManual(it)"
              />
              <button class="btn sm primary" :disabled="saveDisabled(it)" @click="saveManual(it)">
                <AppIcon name="check" :size="13" /> {{ saveLabel(it) }}
              </button>
            </div>
          </li>
        </ul>
      </template>

      <div v-else class="empty">
        <AppIcon name="check" :size="22" />
        <p>{{ emptyMessage }}</p>
      </div>

      <div class="btn-row actions">
        <button class="btn primary" @click="close">关闭</button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.bgm-missing { width: min(760px, calc(100vw - 32px)); max-height: calc(100dvh - 48px); display: flex; flex-direction: column; }
.modal-head { align-items: flex-start; }
.modal-head .close { margin-left: auto; }
.icon-btn { display: grid; place-items: center; width: 30px; height: 30px; border-radius: 50%; color: var(--text-4); }
.icon-btn:hover { background: rgba(255, 255, 255, 0.08); color: var(--text-1); }
.card-title { display: flex; align-items: center; gap: 8px; }
.bgm-tabs { align-self: flex-start; margin-bottom: var(--sp-3); }

.top-bar { display: flex; align-items: center; gap: var(--sp-2); flex-wrap: wrap; margin-bottom: var(--sp-3); }
.search-box { flex: 1; min-width: 200px; }
.search-box .input { height: 34px; min-height: 34px; font-size: var(--fs-13); }
.search-box .clear { position: absolute; right: 8px; display: grid; place-items: center; width: 20px; height: 20px; border-radius: 50%; color: var(--text-4); }
.search-box .clear:hover { background: rgba(255, 255, 255, 0.1); color: var(--text-1); }

.count-line { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; margin-bottom: var(--sp-2); color: var(--text-4); }
.link { color: var(--brand); font-size: var(--fs-12); font-weight: 600; }
.link:hover { text-decoration: underline; }
.fill-progress { display: inline-flex; align-items: center; gap: 8px; color: var(--text-3); }
.fill-progress.running { color: var(--brand); }
.fill-bar {
  position: relative; display: inline-block; width: 120px; height: 5px;
  overflow: hidden; border-radius: 999px; background: var(--bg-3);
}
.fill-bar i {
  position: absolute; left: 0; top: 0; bottom: 0;
  border-radius: inherit; background: var(--brand);
  transition: width 0.2s ease;
}

.missing-list { list-style: none; margin: 0; padding: 0; overflow-y: auto; min-height: 0; max-height: 52dvh; display: flex; flex-direction: column; gap: 6px; }
.missing {
  display: flex; align-items: center; gap: 12px; flex-wrap: wrap;
  padding: 9px 11px; border-radius: var(--r-s);
  border: 1px solid var(--line-1); background: var(--bg-0);
}
.missing .body { min-width: 200px; flex: 1; }
.missing .name { font-size: var(--fs-13); display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
.missing .manual { display: flex; align-items: center; gap: 6px; flex: none; }
.bgm-id-input { width: 116px; height: 32px; min-height: 32px; font-size: var(--fs-13); }

.empty { display: flex; flex-direction: column; align-items: center; gap: 8px; padding: var(--sp-5) 0; color: var(--text-4); text-align: center; }
.empty svg { color: var(--ok); }

.actions { display: flex; justify-content: flex-end; gap: var(--sp-2); margin-top: var(--sp-4); }
.flash { margin-bottom: var(--sp-3); }
.pad { padding: var(--sp-4) 0; color: var(--text-4); }
</style>
