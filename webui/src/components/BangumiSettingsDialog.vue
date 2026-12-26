<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { api, fmtRelative } from '../api.js'
import AppIcon from './AppIcon.vue'
import { toast } from '../toast.js'

const props = defineProps({
  open: { type: Boolean, default: false },
})
const emit = defineEmits(['update:open'])

const bgm = ref(null)
const bgmLoading = ref(false)
const bgmBusy = ref(false)
const bgmToken = ref('')
const bgmShowToken = ref(false)
const bgmError = ref('')
const bgmNotice = ref('')

const autoPrefs = ref({
  anime_auto_complete: false,
  movie_auto_complete: true,
  favorite_mark_watching: true,
  editable: false,
})
const autoLoading = ref(false)
const autoBusy = ref(false)
const autoError = ref('')

let bgmPoll = null
let bgmFetching = false
let bgmLoadSeq = 0

const bgmLastSync = computed(() => bgm.value?.last_sync_at ? `上次同步 ${fmtRelative(bgm.value.last_sync_at)}` : '尚未同步')
const bgmAvatarSrc = computed(() => {
  const raw = bgm.value?.avatar_url || ''
  if (!raw) return ''
  return raw.startsWith('/') ? raw : `/api/bangumi/cover?url=${encodeURIComponent(raw)}`
})
const shownError = computed(() => bgmError.value || autoError.value)

function close() { emit('update:open', false) }

watch(() => props.open, (v) => {
  if (!v) {
    bgmLoadSeq++
    bgmFetching = false
    bgmLoading.value = false
    autoLoading.value = false
    stopBgmPolling()
    return
  }
  bgmToken.value = ''
  bgmShowToken.value = false
  bgmError.value = bgmNotice.value = ''
  autoError.value = ''
  bgm.value = null
  autoPrefs.value = {
    anime_auto_complete: false,
    movie_auto_complete: true,
    favorite_mark_watching: true,
    editable: false,
  }
  bgmLoading.value = true
  autoLoading.value = true
  loadBangumi()
  loadAutoComplete()
})

onBeforeUnmount(stopBgmPolling)

function stopBgmPolling() {
  if (bgmPoll) {
    clearInterval(bgmPoll)
    bgmPoll = null
  }
}

function syncBgmPolling() {
  const active = props.open && (bgm.value?.next_probe_at || (bgm.value?.connected && bgm.value.sync_enabled && bgm.value.pending > 0))
  if (active && !bgmPoll) {
    bgmPoll = setInterval(() => loadBangumi({ silent: true }), 4000)
  } else if (!active) {
    stopBgmPolling()
  }
}

async function loadBangumi({ silent = false } = {}) {
  if (bgmFetching) return
  bgmFetching = true
  const seq = ++bgmLoadSeq
  if (!silent) bgmLoading.value = true
  try {
    const data = await api.get('/api/bangumi/account')
    if (seq !== bgmLoadSeq || !props.open) return
    bgm.value = data
    bgmError.value = ''
    syncBgmPolling()
  } catch (e) {
    if (seq !== bgmLoadSeq || !props.open) return
    bgmError.value = e.message
  } finally {
    if (seq === bgmLoadSeq) {
      bgmFetching = false
      if (!silent) bgmLoading.value = false
    }
  }
}

async function loadAutoComplete() {
  if (!props.open) return
  autoLoading.value = true
  autoError.value = ''
  try {
    autoPrefs.value = await api.get('/api/bangumi/auto-complete')
  } catch (e) {
    autoError.value = e.message
  } finally {
    autoLoading.value = false
  }
}

async function saveAutoComplete(key, event) {
  const wanted = !!event.target.checked
  if (!autoPrefs.value.editable) {
    event.target.checked = !wanted
    return
  }
  autoBusy.value = true
  bgmError.value = ''
  autoError.value = ''
  bgmNotice.value = ''
  try {
    autoPrefs.value = await api.put('/api/bangumi/auto-complete', { [key]: wanted })
    const labels = {
      anime_auto_complete: '番剧自动归档为「看过」',
      movie_auto_complete: '剧场版自动归档为「看过」',
      favorite_mark_watching: '收藏同步到「在看」',
    }
    bgmNotice.value = `${labels[key] || '同步设置'}已${wanted ? '开启' : '关闭'}`
  } catch (e) {
    event.target.checked = !wanted
    autoError.value = e.message
  } finally {
    autoBusy.value = false
  }
}

async function connectBangumi() {
  bgmError.value = bgmNotice.value = ''
  if (!bgmToken.value.trim()) return
  bgmBusy.value = true
  try {
    bgm.value = await api.put('/api/bangumi/account', { token: bgmToken.value.trim() })
    bgmToken.value = ''
    bgmShowToken.value = false
    bgmNotice.value = `已连接 Bangumi 账户 @${bgm.value.username}`
    syncBgmPolling()
    toast.ok(bgmNotice.value)
  } catch (e) {
    bgmError.value = e.message
  } finally {
    bgmBusy.value = false
  }
}

async function toggleBangumiSync(event) {
  const wanted = !!event.target.checked
  bgmError.value = bgmNotice.value = ''
  bgmBusy.value = true
  try {
    bgm.value = await api.put('/api/bangumi/account/settings', { sync_enabled: wanted })
    syncBgmPolling()
    bgmNotice.value = wanted ? '已开启播放进度同步' : '已暂停播放进度同步'
  } catch (e) {
    event.target.checked = !wanted
    bgmError.value = e.message
  } finally {
    bgmBusy.value = false
  }
}

async function probeBangumi() {
  bgmError.value = bgmNotice.value = ''
  bgmBusy.value = true
  try {
    const { checked, status } = await api.post('/api/bangumi/account/probe')
    if (!props.open) return
    bgm.value = status
    syncBgmPolling()
    if (status.api_state === 'online') toast.ok('Bangumi 已恢复')
    else if (!checked) bgmNotice.value = '正在探测或冷却中，将按计划自动探测。'
  } catch (e) {
    bgmError.value = e.message
  } finally {
    bgmBusy.value = false
  }
}

async function backfillBangumi() {
  bgmError.value = bgmNotice.value = ''
  bgmBusy.value = true
  try {
    const res = await api.post('/api/bangumi/account/sync')
    bgm.value = res.status
    syncBgmPolling()
    bgmNotice.value = res.queued > 0
      ? `已把 ${res.queued} 条看完记录放进同步队列`
      : '没有需要补同步的看完记录'
    toast.ok(bgmNotice.value)
  } catch (e) {
    bgmError.value = e.message
  } finally {
    bgmBusy.value = false
  }
}

async function disconnectBangumi() {
  if (!window.confirm('断开后，本账号将停止同步 Bangumi，服务器也会删除保存的令牌。继续吗？')) return
  bgmError.value = bgmNotice.value = ''
  bgmBusy.value = true
  try {
    await api.del('/api/bangumi/account')
    bgm.value = { connected: false, sync_enabled: false, pending: 0, failed: 0, synced: 0 }
    syncBgmPolling()
    bgmShowToken.value = false
    bgmNotice.value = '已断开 Bangumi 账户'
    toast.ok(bgmNotice.value)
  } catch (e) {
    bgmError.value = e.message
  } finally {
    bgmBusy.value = false
  }
}
</script>

<template>
  <Transition name="modal">
    <div v-if="open" class="modal-mask" @click.self="close">
      <div class="modal bgm-set" role="dialog" aria-modal="true" aria-label="Bangumi 追番设置">
        <div class="modal-head">
          <div class="grow">
            <div class="card-title">
              <AppIcon name="tv" :size="17" />
              <span>Bangumi 追番同步</span>
              <a
                class="bgm-help"
                href="https://next.bgm.tv/demo/access-token"
                target="_blank"
                rel="noopener noreferrer"
              >获取个人令牌 <AppIcon name="external" :size="12" /></a>
            </div>
            <p class="tiny">每个账号连接自己的 Bangumi 令牌，只同步这个账号的收藏与进度。</p>
          </div>
          <button class="icon-btn" aria-label="关闭" @click="close"><AppIcon name="close" :size="18" /></button>
        </div>

        <Transition name="fade">
          <div v-if="shownError" class="flash err"><AppIcon name="alert" :size="16" /> {{ shownError }}</div>
        </Transition>
        <Transition name="fade">
          <div v-if="bgmNotice" class="flash ok"><AppIcon name="check" :size="16" /> {{ bgmNotice }}</div>
        </Transition>

        <section class="bgm">
          <div v-if="bgm?.next_probe_at" role="status" class="bgm-actions">
            <div class="grow">
              <b>{{ bgm.api_reason }}</b>
              <p v-if="bgm.api_state === 'offline' && bgm.sync_enabled" class="tiny">同步已暂缓，恢复后会自动补齐。</p>
              <p class="tiny">
                {{ bgm.api_probing ? '正在探测…' : `下次探测 ${new Date(bgm.next_probe_at).toLocaleTimeString()}` }}
                <span v-if="bgm.api_latency_ms"> · 最近耗时 {{ (bgm.api_latency_ms / 1000).toFixed(1) }} 秒</span>
              </p>
            </div>
            <button class="btn sm" :disabled="bgmBusy || bgm.api_probing" @click="probeBangumi">立即探测</button>
          </div>
          <div v-if="bgmLoading" class="bgm-loading">
            <span class="sk bgm-sk"></span>
            <span class="tiny">正在读取连接状态…</span>
          </div>

          <template v-else-if="bgm?.connected">
            <div class="bgm-account">
              <span class="bgm-avatar">
                <img
                  v-if="bgmAvatarSrc"
                  :src="bgmAvatarSrc"
                  :alt="bgm.nickname || bgm.username"
                  referrerpolicy="no-referrer"
                />
                <span v-else>{{ (bgm.nickname || bgm.username || 'B').slice(0, 1) }}</span>
              </span>
              <div class="grow">
                <div class="bgm-name">{{ bgm.nickname || bgm.username }}</div>
                <div class="tiny">@{{ bgm.username }} · {{ bgmLastSync }}</div>
              </div>
              <span class="badge ok"><AppIcon name="check" :size="11" /> 已连接</span>
            </div>

            <div class="bgm-stats">
              <span><b>{{ bgm.synced || 0 }}</b> 条已同步</span>
              <span><b>{{ bgm.pending || 0 }}</b> 条等待中</span>
              <span :class="{ err: bgm.failed > 0 }"><b>{{ bgm.failed || 0 }}</b> 条失败</span>
            </div>

            <label class="bgm-switch">
              <input
                type="checkbox"
                :checked="bgm.sync_enabled"
                :disabled="bgmBusy"
                @change="toggleBangumiSync"
              />
              <span>
                播放到 <b>90%</b> 时，自动把这一集标记为「看过」
                <small>
                  只处理已匹配 Bangumi 条目的番剧剧集；条目不在收藏中时会自动加入「在看」，电影不会同步。
                  多季番剧请在各季详情中用「按 ID 匹配」绑定对应条目，避免集数写到其他季度。
                </small>
              </span>
            </label>

            <div v-if="bgm.last_error" class="bgm-error">
              <AppIcon name="alert" :size="14" />
              <span>{{ bgm.last_error }}</span>
            </div>

            <div class="bgm-actions">
              <button class="btn sm" :disabled="bgmBusy || !bgm.sync_enabled" @click="backfillBangumi">
                <AppIcon name="history" :size="14" /> 同步已看
              </button>
              <button class="btn ghost sm" :disabled="bgmBusy" @click="bgmShowToken = !bgmShowToken">
                <AppIcon name="lock" :size="14" /> {{ bgmShowToken ? '取消更换' : '更换令牌' }}
              </button>
              <button class="btn ghost sm bgm-disconnect" :disabled="bgmBusy" @click="disconnectBangumi">
                <AppIcon name="trash" :size="14" /> 断开
              </button>
            </div>
          </template>

          <template v-else>
            <p class="bgm-intro">连接后可在「追番」页查看你的 Bangumi 收藏，并同步本地播放进度。</p>
          </template>

          <div v-if="!bgmLoading && (!bgm?.connected || bgmShowToken)" class="bgm-connect">
            <div class="inline">
              <input
                v-model="bgmToken"
                type="password"
                autocomplete="off"
                spellcheck="false"
                :placeholder="bgm?.connected ? '输入新的个人访问令牌' : '粘贴 Bangumi 个人访问令牌'"
                :disabled="bgmBusy"
                @keyup.enter="connectBangumi"
              />
              <button class="btn sm primary" :disabled="bgmBusy || !bgmToken.trim()" @click="connectBangumi">
                <AppIcon :name="bgmBusy ? 'refresh' : 'link'" :size="14" :class="{ spin: bgmBusy }" />
                {{ bgmBusy ? '验证中…' : (bgm?.connected ? '更换' : '连接') }}
              </button>
            </div>
            <span class="hint">在 Bangumi「个人令牌」页生成后粘贴，令牌会加密保存且不会回显。</span>
          </div>
        </section>

        <section class="bgm-auto">
          <div class="label-row"><AppIcon name="check" :size="15" /> 自动归档为「看过」</div>
          <div v-if="autoLoading" class="tiny dim">正在读取自动归档设置…</div>
          <template v-else>
            <label class="bgm-switch">
              <input
                type="checkbox"
                :checked="autoPrefs.anime_auto_complete"
                :disabled="!autoPrefs.editable || autoBusy"
                @change="saveAutoComplete('anime_auto_complete', $event)"
              />
              <span>
                番剧全部正片看完后，自动把条目收藏改为「看过」
                <small>关闭时只更新单集进度，不修改条目的收藏状态。</small>
              </span>
            </label>
            <label class="bgm-switch">
              <input
                type="checkbox"
                :checked="autoPrefs.movie_auto_complete"
                :disabled="!autoPrefs.editable || autoBusy"
                @change="saveAutoComplete('movie_auto_complete', $event)"
              />
              <span>
                剧场版看完后，自动把条目收藏改为「看过」
                <small>关闭时只把条目移到「在看」，不会自动标记看过。</small>
              </span>
            </label>
            <p v-if="!autoPrefs.editable" class="tiny dim">自动归档是服务器全局设置，仅管理员可修改。</p>
          </template>
        </section>

        <section v-if="!autoLoading" class="bgm-auto">
          <div class="label-row"><AppIcon name="heart" :size="15" /> 收藏同步到 Bangumi</div>
          <label class="bgm-switch">
            <input
              type="checkbox"
              :checked="autoPrefs.favorite_mark_watching"
              :disabled="!autoPrefs.editable || autoBusy"
              @change="saveAutoComplete('favorite_mark_watching', $event)"
            />
            <span>
              本地收藏/取消收藏时同步 Bangumi 收藏状态
              <small>收藏时加入「在看」，未看完时取消收藏会移到「抛弃」；已看完的条目会归到「看过」。Emby 收藏操作同样生效。</small>
            </span>
          </label>
          <p v-if="!autoPrefs.editable" class="tiny dim">收藏同步是服务器全局设置，仅管理员可修改。</p>
        </section>

        <div class="btn-row actions">
          <button class="btn" :disabled="bgmBusy" @click="loadBangumi(); loadAutoComplete()">
            <AppIcon name="refresh" :size="14" /> 刷新
          </button>
          <button class="btn primary" @click="close">关闭</button>
        </div>
      </div>
    </div>
  </Transition>
</template>

<style scoped>
.bgm-set { max-width: 540px; width: 100%; }
.grow { flex: 1; min-width: 0; }
.modal-head { align-items: flex-start; }
.icon-btn { color: var(--text-4); }
.icon-btn:hover { color: var(--text-1); background: rgba(255, 255, 255, 0.07); }
.card-title { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.bgm-help {
  margin-left: auto;
  display: inline-flex;
  align-items: center;
  gap: 3px;
  color: var(--brand);
  font-size: var(--fs-11);
  font-weight: 500;
  text-decoration: none;
}
.bgm-help:hover { text-decoration: underline; text-underline-offset: 3px; }
.bgm-loading { display: flex; align-items: center; gap: 10px; }
.bgm-sk { width: 34px; height: 34px; border-radius: 50%; flex: none; }
.bgm-account { display: flex; align-items: center; gap: 10px; }
.bgm-avatar {
  width: 38px; height: 38px; flex: none; overflow: hidden;
  border-radius: 50%; display: grid; place-items: center;
  background: linear-gradient(145deg, #31343a, #181a1e);
  border: 1px solid var(--line-2);
  color: var(--text-2); font-weight: 700;
}
.bgm-avatar img { width: 100%; height: 100%; object-fit: cover; }
.bgm-name { font-weight: 650; color: var(--text-1); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.bgm-stats {
  display: grid; gap: 8px;
  grid-template-columns: repeat(3, 1fr);
  margin: var(--sp-3) 0;
}
.bgm-stats span {
  display: flex; flex-direction: column; gap: 2px;
  padding: 8px 10px; border-radius: var(--r-m);
  background: rgba(255, 255, 255, 0.035);
  border: 1px solid var(--line-1);
  color: var(--text-4); font-size: var(--fs-11);
}
.bgm-stats b { color: var(--text-1); font-size: var(--fs-15); font-variant-numeric: tabular-nums; }
.bgm-stats span.err b { color: #ff9a9a; }
.bgm-switch {
  display: flex; align-items: flex-start; gap: 9px;
  padding: 10px 11px; border-radius: var(--r-m);
  background: rgba(255, 255, 255, 0.025);
  color: var(--text-2); font-size: var(--fs-12); line-height: 1.45;
  cursor: pointer;
}
.bgm-auto .bgm-switch + .bgm-switch { margin-top: 8px; }
.bgm-switch input { margin-top: 3px; accent-color: var(--brand); }
.bgm-switch input:disabled { cursor: not-allowed; }
.bgm-switch small { display: block; margin-top: 2px; color: var(--text-4); font-size: var(--fs-11); }
.bgm-error {
  display: flex; gap: 7px; align-items: flex-start;
  margin-top: 9px; padding: 8px 10px; border-radius: var(--r-m);
  color: #ffb4b4; background: rgba(255, 107, 107, 0.08);
  border: 1px solid rgba(255, 107, 107, 0.22);
  font-size: var(--fs-11); line-height: 1.45;
}
.bgm-error svg { flex: none; margin-top: 1px; }
.bgm-actions { display: flex; flex-wrap: wrap; gap: 7px; margin-top: var(--sp-3); }
.bgm-disconnect { color: #e9a2a2; }
.bgm-intro { margin: 0 0 var(--sp-3); color: var(--text-4); font-size: var(--fs-11); line-height: 1.65; }
.bgm-intro b { color: var(--text-2); }
.bgm-connect { margin-top: var(--sp-3); }
.bgm-connect .hint { display: block; margin-top: 7px; }
.bgm-auto { border-top: 1px solid var(--line-1); margin-top: var(--sp-4); padding-top: var(--sp-4); }
.label-row {
  display: flex; align-items: center; gap: 7px;
  font-size: var(--fs-12); font-weight: 600; color: var(--text-3);
  margin-bottom: var(--sp-3);
}
.actions { display: flex; justify-content: flex-end; gap: var(--sp-2); margin-top: var(--sp-4); }
.inline { display: flex; gap: 8px; align-items: center; }
.inline input { flex: 1; }
.flash { margin-bottom: var(--sp-3); }
.spin { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }

@media (max-width: 520px) {
  .bgm-stats { grid-template-columns: 1fr 1fr 1fr; gap: 5px; }
  .bgm-stats span { padding: 7px; }
  .bgm-actions .btn { flex: 1 1 auto; justify-content: center; }
  .bgm-help { font-size: 0; gap: 0; }
  .bgm-help svg { width: 15px; height: 15px; }
}
</style>
