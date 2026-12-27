<script setup lang="ts">
import {computed, ref, onUnmounted} from 'vue'
import type {SessionManifest,MarkerRecord} from '../types/protocol'

const props=defineProps<{session:SessionManifest,markers:MarkerRecord[]}>()
const pos=ref(0), playing=ref(false), focus=ref(''), sound=ref('')
const elements=new Map<string,HTMLVideoElement>()
const errors=ref<Record<string,string>>({})
const durations=ref<Record<string,number>>({})
let anchor=0, raf=0
const rows=computed(()=>props.session.tracks.map(track=>{
  const sync=props.session.clockSync?.find(c=>c.deviceId===track.deviceId)
  const base=Date.parse(props.session.startedAtUtc||props.session.createdAtUtc)
  const parts=track.segments.filter(s=>s.verified&&!s.conflictError).map(s=>{
    const offset=sync?.initialOffsetMs??0
    const start=Math.max(0,Date.parse(s.startedAtUtc||track.timing.engineConfirmedAtUtc||props.session.createdAtUtc)-offset-base)
    const duration=durations.value[s.segmentId]||s.durationMs
    const url='/api/v1/sessions/'+encodeURIComponent(props.session.sessionId)+'/tracks/'+encodeURIComponent(track.trackId)+'/media/'+encodeURIComponent(s.segmentId)
    return {start,end:start+duration,url,id:s.segmentId}
  })
  return {track,parts}
}))
const length=computed(()=>Math.max(1,...rows.value.flatMap(r=>r.parts.map(p=>p.end))))
function stamp(ms:number){
 const s=Math.floor(ms/1000)
 return [Math.floor(s/3600),Math.floor(s/60)%60,s%60].map(n=>String(n).padStart(2,'0')).join(':')
}
function align(force=false){
 for(const {track,parts} of rows.value){
   const id=track.trackId
   const el=elements.get(id)
   if(!el)continue
   const part=parts.find(p=>pos.value>=p.start&&pos.value<p.end)
   if(!part){el.pause();continue}
   if(el.dataset.part!==part.id){
     delete errors.value[id]
     el.dataset.part=part.id
     el.src=part.url
     el.load()
   }
   const seconds=(pos.value-part.start)/1000
   if(el.readyState>0&&(force||Math.abs(el.currentTime-seconds)>0.16)){el.currentTime=seconds}
   if(!playing.value){el.pause();continue}
   if(el.paused&&!el.ended&&!errors.value[id]){
      el.play().catch(e=>{if(e.name!=='AbortError')errors.value[id]='无法播放，请检查文件格式和归档位置'})
   }
 }
}
function metadata(el:HTMLVideoElement){
 if(el.dataset.part&&Number.isFinite(el.duration))durations.value[el.dataset.part]=el.duration*1000
 align(true)
}
function seek(t:number){
 pos.value=Math.min(length.value,Math.max(0,t))
 anchor=performance.now()-pos.value
 align(true)
}
function tick(){
 if(!playing.value)return
 pos.value=Math.min(length.value,performance.now()-anchor)
 if(pos.value>=length.value){pause();return}
 align()
 raf=requestAnimationFrame(tick)
}
function pause(){playing.value=false;cancelAnimationFrame(raf);elements.forEach(el=>el.pause())}
function toggle(){
 if(playing.value){pause();return}
 if(pos.value>=length.value)pos.value=0
 anchor=performance.now()-pos.value
 playing.value=true
 tick()
}
onUnmounted(pause)
</script>
<template>
 <section class="rounded-2xl bg-slate-950 p-4 text-slate-100">
  <div class="flex items-center justify-between mb-3"><h3 class="text-sm font-bold">同步回放</h3><span class="text-xs text-slate-400">按采集时间和时钟偏差估算对齐</span></div>
  <div class="grid gap-2" :class="!focus&&rows.length>1?'sm:grid-cols-2':''">
   <article v-for="{track,parts} in rows" :key="track.trackId" v-show="!focus||focus===track.trackId">
    <div class="relative aspect-video bg-black rounded-lg overflow-hidden">
     <video :ref="v=>{if(v)elements.set(track.trackId,v as HTMLVideoElement);else elements.delete(track.trackId)}"
       class="w-full h-full" playsinline preload="metadata" :muted="sound!==track.trackId"
       @loadedmetadata="metadata($event.target as HTMLVideoElement)"
       @error="errors[track.trackId]='格式不支持或归档不可用'" />
     <div v-if="errors[track.trackId]||!parts.some(p=>pos>=p.start&&pos<p.end)"
       class="absolute inset-0 grid place-items-center text-xs text-slate-400 bg-black">{{ errors[track.trackId] || '此时段无画面' }}</div>
    </div>
    <div class="flex gap-3 py-2 text-xs"><strong class="mr-auto truncate">{{ track.deviceName }} · {{ track.sourceName }}</strong>
     <button @click="sound=sound===track.trackId?'':track.trackId">{{ sound===track.trackId?'静音':'听这路' }}</button>
     <button @click="focus=focus?'':track.trackId">{{ focus?'全部':'放大' }}</button></div>
   </article>
  </div>
  <div class="flex flex-wrap items-center gap-3 pt-2">
   <button class="bg-sky-400 text-slate-950 rounded-lg text-sm font-semibold px-4 py-2" @click="toggle">{{ playing?'暂停':'播放' }}</button>
   <input aria-label="同步时间轴" class="min-w-20 flex-1 accent-sky-400" type="range" min="0" :max="length" step="10" :value="pos" @input="seek(Number(($event.target as HTMLInputElement).value))">
   <span class="font-mono text-xs">{{ stamp(pos) }} / {{ stamp(length) }}</span>
  </div>
  <div class="flex flex-wrap gap-2 mt-2"><button v-for="m in markers" :key="m.markerId" @click="seek(m.relativeMs)"
    class="rounded-lg bg-slate-800 text-sky-300 text-xs px-2 py-1">{{ stamp(m.relativeMs) }} · {{ m.label }}</button></div>
 </section>
</template>
