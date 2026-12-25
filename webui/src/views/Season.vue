<script setup>
import { ref, onMounted, computed, watch, nextTick, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, imgUrl, artIf, fmtSize } from '../api.js'
import { scrollToEpisode } from '../episodeFocus.js'
import AppIcon from '../components/AppIcon.vue'
import BiliBadge from '../components/BiliBadge.vue'
import SmartImage from '../components/SmartImage.vue'
import EmptyState from '../components/EmptyState.vue'
import PlaybackActions from '../components/PlaybackActions.vue'
import { toast } from '../toast.js'

const route = useRoute()
const router = useRouter()
const data = ref(null)
const show = ref(null)
const siblings = ref([])
const error = ref('')
// 收藏归到整部剧: the season page's button and the series page write one row.
const favorite = ref(false)
const favoriteId = ref(0)
const favBusy = ref(false)
const picked = ref({})
const hovered = ref(0)
// Episode a search hit asked us to point at (`?ep=<id>`); it pulses three times.
const flagged = ref(0)
const page = ref(null)
let flagTimer = null
let flagController = null
let disposed = false

const season = computed(() => data.value?.item)
const episodes = computed(() => data.value?.episodes || [])
const seasonBgmID = computed(() => {
  const s = season.value
  if (!s) return 0
  if (s.bgm_id) return s.bgm_id
  // Season 1 inherits the show's Bangumi subject when it has no own id.
  if (Number(s.season || 1) <= 1 && show.value?.bgm_id) return show.value.bgm_id
  return 0
})
const heroStill = computed(() => {
  const ep = episodes.value.find((e) => e.still_path || e.backdrop_path)
  if (!ep) return ''
  return ep.still_path ? imgUrl(ep.id, 'still') : artIf(ep, 'backdrop')
})

function versionsOf(ep) { return ep.versions || [] }
function fileOf(ep) {
  const vs = versionsOf(ep)
  return picked.value[ep.id] || (vs.length ? vs[0].id : 0) || ep.file_id || 0
}
function versionOf(ep) {
  const vs = versionsOf(ep)
  return vs.find((x) => x.id === picked.value[ep.id]) || vs[0] || null
}
function sizeOf(ep) {
  const v = versionOf(ep)
  return v?.size ? fmtSize(v.size) : ''
}
/**
 * Where this episode would resume from, or 0 when it should start over. A
 * finished episode is deliberately treated as never watched: `played` is the
 * explicit watched flag, and "继续播放 已播放 xx:xx" is the wrong call to action.
 */
function resumeAt(ep) {
  const p = versionOf(ep)?.progress
  if (!p || p.played) return 0
  return Math.max(0, Number(p.position) || 0)
}
function playEp(ep, fromStart = false) {
  const id = fileOf(ep)
  if (!id) {
    error.value = `「${ep.name || '第 ' + ep.episode + ' 集'}」没有关联的视频文件——请重新扫描媒体库。`
    return
  }
  const at = fromStart ? 0 : resumeAt(ep)
  router.push({ path: `/play/${id}`, query: fromStart || at > 0 ? { at: String(at) } : {} })
}
function epNo(ep) { return ep.episode ? String(ep.episode) : '' }

async function toggleFavorite() {
  if (!favoriteId.value || favBusy.value) return
  const next = !favorite.value
  favBusy.value = true
  try {
    const r = await api.put(`/api/favorites/${favoriteId.value}`, { favorite: next })
    favorite.value = !!r.favorite
    toast.ok(favorite.value ? '已加入我的收藏' : '已取消收藏')
  } catch (e) {
    toast.err(e.message)
  } finally {
    favBusy.value = false
  }
}

async function load() {
  error.value = ''
  try {
    data.value = await api.get(`/api/items/${route.params.id}`)
    favorite.value = !!data.value?.favorite
    favoriteId.value = data.value?.favorite_id || 0
    show.value = data.value.show || null
    const parentId = data.value.item?.parent_id
    if (!show.value && parentId) {
      try { show.value = (await api.get(`/api/items/${parentId}`)).item } catch {}
    }
    if (parentId) {
      try {
        const s = await api.get(`/api/items/${parentId}`)
        show.value = s.item || show.value
        siblings.value = s.seasons || []
      } catch {}
    }
    const sel = {}
    for (const ep of episodes.value) {
      const vs = ep.versions || []
      if (vs.length) sel[ep.id] = vs[0].id
      else if (ep.file_id) sel[ep.id] = ep.file_id
    }
    picked.value = sel
  } catch (e) {
    error.value = e.message
  }
  await flagEpisode()
}

/* A search result can name one episode of this season. Bring it into view and
   pulse it three times, so the eye lands on the right row of a 24-entry list. */
function cancelFlag() {
  flagController?.abort()
  clearTimeout(flagTimer)
  flagged.value = 0
}

async function flagEpisode() {
  if (disposed) return
  cancelFlag()
  const id = Number(route.query.ep || 0)
  if (!Number.isSafeInteger(id) || id <= 0) return
  const path = route.path
  const controller = new AbortController()
  flagController = controller
  // Flush removal of the previous hit class, so clicking the same result again
  // restarts all three pulses instead of continuing an old CSS animation.
  await nextTick()
  if (controller.signal.aborted) return
  const el = page.value?.querySelector(`.ep[data-ep="${id}"]`)
  if (!el) return // data may still be loading; load() retries the current query
  const arrived = await scrollToEpisode(el, { signal: controller.signal })
  if (controller.signal.aborted || route.path !== path || Number(route.query.ep) !== id) return
  // Consume the request even when the scroll was cut short: it belonged to this
  // visit, and a reload would only replay it. Preserve other query/hash values
  // and never erase a newer search result while an old scroll settles.
  const { ep, ...rest } = route.query
  void router.replace({ path, query: rest, hash: route.hash })
  // Pulse only once the row is really on screen — a ring that burns while the
  // page is still travelling (or never gets there) is worse than no ring.
  if (!arrived) return
  flagged.value = id
  flagTimer = setTimeout(() => { flagged.value = 0 }, 1500)
}
// Cross-season navigation remounts this page; same-season hits only change ep.
watch(() => route.query.ep, (v) => {
  if (v) flagEpisode()
  else flagController?.abort() // consuming ep must not clear the visible highlight
})
onBeforeUnmount(() => {
  disposed = true
  cancelFlag()
})
onMounted(load)
</script>

<template>
  <div ref="page" class="season-page">
    <!-- ================= banner ================= -->
    <header class="banner">
      <div class="banner-art">
        <SmartImage v-if="heroStill" :src="heroStill" :alt="season?.name" :seed="season?.name" eager />
        <div v-else class="fallback-art" />
      </div>
      <div class="banner-scrim"></div>

      <div class="banner-inner page">
        <router-link v-if="show" :to="`/item/${show.id}`" class="poster-link">
          <div class="poster"><SmartImage :src="artIf(show, 'poster')" :alt="show.name" :seed="show.name" /></div>
        </router-link>
        <div class="copy">
          <div class="crumb">
            <router-link to="/" class="tiny">首页</router-link>
            <AppIcon name="chevronRight" :size="12" />
            <router-link v-if="show" :to="`/item/${show.id}`" class="tiny">{{ show.name }}</router-link>
          </div>
          <h1 class="display-1 title">{{ season?.name || '季' }}</h1>
          <div class="meta">
            <span v-if="show" class="badge hd">{{ show.name }}</span>
            <span class="badge plain">{{ episodes.length }} 集</span>
            <span v-if="show?.year" class="badge plain">{{ show.year }}</span>
            <span v-if="show?.rating" class="badge rating"><AppIcon name="star" :size="11" filled />{{ Number(show.rating).toFixed(1) }}</span>
            <a
              v-if="seasonBgmID"
              class="badge plain bgm-id-badge"
              :href="`https://bgm.tv/subject/${seasonBgmID}`"
              target="_blank" rel="noopener noreferrer"
              :title="season?.bgm_id ? '在 Bangumi 打开该条目' : '继承自剧集的 Bangumi 条目'"
            >
              <AppIcon name="link" :size="11" /> Bangumi #{{ seasonBgmID }}
            </a>
            <span v-else class="badge plain bgm-id-missing">BGM ID 未匹配</span>
          </div>
          <p v-if="show?.overview" class="ov clamp-3">{{ show.overview }}</p>
          <div v-if="favoriteId" class="season-actions">
            <button
              class="btn sm fav" :class="{ on: favorite }" :disabled="favBusy"
              :aria-pressed="favorite" @click="toggleFavorite"
            >
              <AppIcon name="heart" :size="15" :outline="!favorite" />
              {{ favorite ? '已收藏' : '收藏' }}
            </button>
          </div>
        </div>
      </div>
    </header>

    <div class="page body">
      <div v-if="error" class="flash err"><AppIcon name="alert" :size="16" /> {{ error }}</div>

      <!-- season switcher -->
      <div v-if="siblings.length > 1" class="season-switch">
        <span class="label">切换季</span>
        <div class="chips">
          <router-link
            v-for="s in siblings" :key="s.id" :to="`/season/${s.id}`"
            class="chip" :class="{ on: String(s.id) === String(route.params.id) }"
          >
            {{ s.name }}
          </router-link>
        </div>
      </div>

      <div class="section-head">
        <h2 class="section-title">剧集列表</h2>
        <span class="tiny">共 {{ episodes.length }} 集 · 点击任意一集开始播放</span>
      </div>

      <div v-if="episodes.length" class="eps stagger">
        <article
          v-for="(ep, i) in episodes" :key="ep.id"
          class="ep" :class="{ hot: hovered === ep.id, hit: flagged === ep.id }"
          :data-ep="ep.id"
          :style="{ '--i': Math.min(i, 11) }"
          @mouseenter="hovered = ep.id" @mouseleave="hovered = 0"
        >
          <div class="ep-no">{{ epNo(ep) }}</div>

          <button class="ep-still" :aria-label="`${resumeAt(ep) > 0 ? '继续播放' : '播放'} ${ep.name}`" @click="playEp(ep)">
            <SmartImage v-if="ep.still_path" :src="imgUrl(ep.id, 'still')" :alt="ep.name" :seed="ep.name" />
            <div v-else class="ph">
              <AppIcon name="film" :size="20" :stroke="1.5" />
              <span>{{ epNo(ep) ? `第 ${epNo(ep)} 集` : '剧集' }}</span>
            </div>
            <BiliBadge v-if="ep.source_type === 'bilibili'" />
            <span class="play-chip"><AppIcon name="play" :size="20" filled /></span>
          </button>

          <div class="ep-main">
            <div class="ep-head">
              <h3 class="ep-name">{{ ep.name || `第 ${ep.episode} 集` }}</h3>
              <span v-if="sizeOf(ep)" class="badge plain num">{{ sizeOf(ep) }}</span>
            </div>
            <div class="ep-sub tiny">
              <span v-if="ep.air_date"><AppIcon name="calendar" :size="12" /> {{ ep.air_date }}</span>
              <span v-if="versionsOf(ep).length > 1"><AppIcon name="layers" :size="12" /> {{ versionsOf(ep).length }} 个版本</span>
            </div>
            <p v-if="ep.overview" class="ep-ov clamp-2">{{ ep.overview }}</p>
          </div>

          <div class="ep-right">
            <div v-if="versionsOf(ep).length > 1" class="ver-picker">
              <button
                v-for="v in versionsOf(ep)" :key="v.id"
                class="chip sm" :class="{ on: picked[ep.id] === v.id }"
                @click="picked[ep.id] = v.id"
              >
                {{ v.label || '默认' }}
              </button>
            </div>
            <PlaybackActions
              :file-id="fileOf(ep)" :progress="versionOf(ep)?.progress" size="sm"
              @play="playEp(ep, $event)"
            />
          </div>
        </article>
      </div>

      <EmptyState v-else-if="season" icon="tv" title="这一季还没有识别到剧集" text="请检查目录结构是否为 第 1 季 / S01 之类,然后重新扫描。" />
    </div>
  </div>
</template>

<style scoped>
.banner { position: relative; min-height: min(52vh, 460px); display: flex; align-items: flex-end; overflow: hidden; }
.banner-art { position: absolute; inset: 0; }
.banner-art :deep(.smart-img) { width: 100%; height: 100%; }
.banner-art :deep(img) { filter: brightness(0.62) saturate(1.05); }
.fallback-art {
  width: 100%; height: 100%;
  background:
    radial-gradient(60% 80% at 25% 10%, rgba(240, 169, 46, 0.14), transparent 62%),
    var(--bg-1);
}
.banner-scrim {
  position: absolute; inset: 0;
  background:
    linear-gradient(to top, var(--bg-0) 2%, rgba(7, 8, 11, 0.72) 36%, rgba(7, 8, 11, 0.3) 76%, rgba(7, 8, 11, 0.55) 100%),
    linear-gradient(100deg, rgba(5, 6, 9, 0.86), transparent 66%);
}
.banner-inner {
  position: relative;
  width: 100%;
  display: flex;
  gap: clamp(18px, 2.6vw, 32px);
  align-items: flex-end;
  padding-top: calc(var(--header-h) + 50px);
  padding-bottom: clamp(20px, 3vw, 36px);
}
.poster-link { flex: none; }
.poster {
  width: clamp(104px, 11vw, 156px);
  aspect-ratio: 2/3;
  border-radius: var(--r-m);
  overflow: hidden;
  border: 1px solid var(--line-2);
  box-shadow: var(--sh-3);
  background: var(--bg-2);
}
.copy { flex: 1; min-width: 0; max-width: 100%; overflow-wrap: anywhere; }
.copy .meta .badge { max-width: 100%; height: auto; min-height: 22px; white-space: normal; }
.crumb { display: flex; align-items: center; gap: 6px; color: var(--text-4); margin-bottom: 10px; }
.crumb a:hover { color: var(--text-1); }
.title { margin-bottom: 10px; text-shadow: 0 6px 30px rgba(0, 0, 0, 0.6); }
.meta { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-bottom: 12px; }
.bgm-id-badge { text-decoration: none; }
.bgm-id-badge:hover { color: var(--brand); border-color: var(--brand); }
.bgm-id-missing { color: var(--text-4); }
.ov { color: var(--text-2); font-size: var(--fs-14); line-height: 1.66; max-width: 72ch; margin: 0; }
.season-actions { display: flex; gap: 10px; margin-top: 14px; }
.btn.fav { --btn-bg: rgba(255, 255, 255, 0.1); --btn-line: rgba(255, 255, 255, 0.22); backdrop-filter: blur(14px); -webkit-backdrop-filter: blur(14px); }
.btn.fav:hover { --btn-bg: rgba(255, 255, 255, 0.18); }
.btn.fav.on { color: var(--brand); --btn-line: rgba(240, 169, 46, 0.5); background: rgba(240, 169, 46, 0.14); }
.btn.fav.on:hover { background: rgba(240, 169, 46, 0.22); }

.body { padding-top: clamp(18px, 2.6vw, 32px); }
.season-switch { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; margin-bottom: var(--sp-5); }
.season-switch .label { font-size: var(--fs-12); font-weight: 600; color: var(--text-4); }
.chips { display: flex; gap: 8px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.chips .chip, .ver-picker .chip {
  min-width: 0; max-width: 100%; height: auto; min-height: 34px;
  white-space: normal; overflow-wrap: anywhere;
}

.eps { display: flex; flex-direction: column; gap: var(--sp-3); }
.ep {
  position: relative;
  display: flex;
  align-items: center;
  gap: var(--sp-4);
  padding: var(--sp-4);
  border-radius: var(--r-m);
  border: 1px solid var(--line-1);
  background: var(--bg-1);
  transition: border-color var(--t-fast), background var(--t-fast), transform var(--t-fast);
}
/* The row a search hit pointed at: three quick pulses. They live on a pseudo
   element so the row keeps its own entrance animation. */
.ep.hit::after {
  content: '';
  position: absolute;
  inset: -1px;
  border-radius: inherit;
  pointer-events: none;
  border: 2px solid var(--brand);
  background: rgba(240, 169, 46, 0.1);
  box-shadow: 0 0 0 4px rgba(240, 169, 46, 0.16), 0 10px 40px rgba(240, 169, 46, 0.28);
  /* forwards: the ring ends invisible instead of snapping back to solid */
  animation: epHit 460ms var(--ease-out) 3 forwards;
}
@keyframes epHit {
  0%, 100% { opacity: 0; }
  42% { opacity: 1; }
}
/* no motion: a steady ring is the cue instead of a blink */
@media (prefers-reduced-motion: reduce) {
  .ep.hit::after { animation: none; opacity: 1; }
}
.ep:hover { border-color: var(--line-3); background: var(--bg-2); transform: translateX(3px); }
.ep-no {
  flex: none;
  width: 34px;
  text-align: center;
  font-family: var(--font-display);
  font-size: var(--fs-24);
  font-weight: 800;
  color: var(--text-4);
  letter-spacing: -0.03em;
}
.ep:hover .ep-no { color: var(--brand); }
.ep-still {
  position: relative;
  flex: none;
  width: clamp(150px, 15vw, 196px);
  aspect-ratio: 16/9;
  border-radius: var(--r-s);
  overflow: hidden;
  background: var(--bg-3);
  display: block;
}
.ep-still :deep(img) { transition: transform var(--t-slow); }
.ep:hover .ep-still :deep(img) { transform: scale(1.06); }
.ep-still .ph {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 100%;
  color: var(--text-4);
  font-size: var(--fs-12);
  font-weight: 650;
  background: linear-gradient(150deg, var(--bg-2), var(--bg-1));
}
.play-chip {
  position: absolute; inset: 0;
  display: grid; place-items: center;
  background: rgba(4, 5, 8, 0.42);
  color: #fff;
  opacity: 0;
  transition: opacity var(--t-mid);
}
.ep:hover .play-chip { opacity: 1; }
.ep-main { flex: 1; min-width: 0; }
.ep-head { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.ep-name { min-width: 0; overflow-wrap: anywhere; font-size: var(--fs-15); font-weight: 650; }
.ep-sub { display: flex; align-items: center; flex-wrap: wrap; gap: 14px; margin-top: 5px; }
.ep-sub svg { display: inline-block; vertical-align: -2px; }
.ep-ov { color: var(--text-3); font-size: var(--fs-13); line-height: 1.6; margin: 8px 0 0; max-width: 82ch; }
.ep-right { display: flex; flex-direction: column; align-items: flex-end; gap: 10px; flex: none; }
.ver-picker { display: flex; gap: 6px; flex-wrap: wrap; justify-content: flex-end; max-width: 280px; }

@media (max-width: 980px) {
  .ep { flex-wrap: wrap; }
  .ep-right { width: 100%; flex-direction: row; justify-content: space-between; align-items: center; }
}
@media (max-width: 720px) {
  .banner { min-height: 40vh; }
  .banner-inner {
    display: grid;
    grid-template-columns: clamp(80px, 25vw, 104px) minmax(0, 1fr);
    align-items: start;
    gap: 16px;
    padding-top: calc(var(--header-h) + 32px + env(safe-area-inset-top, 0px));
  }
  .copy { display: contents; }
  .copy > * { grid-column: 1 / -1; min-width: 0; overflow-wrap: anywhere; }
  .crumb { grid-row: 1; flex-wrap: wrap; }
  .poster-link { grid-column: 1; grid-row: 2; }
  .poster { width: 100%; }
  .copy > .title { grid-column: 2; grid-row: 2; font-size: clamp(22px, 6vw, 30px); }
  .ep { padding: var(--sp-3); gap: var(--sp-3); }
  .ep-main { flex-basis: 100%; }
  .ep-right { flex-wrap: wrap; gap: var(--sp-3); }
  .ep-no { width: 22px; font-size: var(--fs-18); }
  .ep-still { width: 118px; }
  .ep-ov { display: none; }
  .ver-picker { min-width: 0; max-width: 100%; }
  .section-head { flex-wrap: wrap; }
}
</style>
