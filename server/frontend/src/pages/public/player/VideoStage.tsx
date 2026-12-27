import { useEffect, useRef, useState } from 'react'
import { Fader } from '@/ui/console'
import { Icon } from '@/ui/icons'
import { cn } from '@/lib/cn'
import type { usePlayback } from './usePlayback'
import './icons'

type Playback = ReturnType<typeof usePlayback>

export function VideoStage({ playback: p, mount, name, embedded = false }: {
  playback: Playback; mount: string; name: string; embedded?: boolean
}) {
  const stage = useRef<HTMLDivElement>(null)
  const [full, setFull] = useState(false)
  const [awake, setAwake] = useState(true)
  const [pip, setPip] = useState(false)
  const [notice, setNotice] = useState('')
  const idle = useRef<number | undefined>(undefined)
  const busy = ['connecting', 'buffering', 'reconnecting'].includes(p.phase)
  const playing = p.phase === 'playing'
  const video = () => p.elRef.current as HTMLVideoElement | null

  const replay = p.transport === 'HLS' && (playing || p.phase === 'paused' || p.phase === 'buffering')
  const [drag, setDrag] = useState<number | null>(null)
  const [range, setRange] = useState<ReturnType<Playback['timeline']>>(null)
  useEffect(() => {
    const el = p.elRef.current
    if (!el || !replay) { setRange(null); setDrag(null); return }
    const update = () => setRange(p.timeline())
    update()
    const events = ['timeupdate', 'progress', 'seeking', 'seeked']
    events.forEach(event => el.addEventListener(event, update))
    const timer = p.phase === 'paused' ? window.setInterval(update, 500) : undefined
    return () => {
      clearInterval(timer)
      events.forEach(event => el.removeEventListener(event, update))
    }
  }, [p.elRef, p.timeline, replay, p.phase])
  const duration = range ? range.edge - range.earliest : 0
  const behind = range ? Math.round(range.live - (drag == null ? range.now : range.earliest + drag * duration)) : 0
  const delayed = behind >= 2
  function skip(seconds: number) {
    const current = p.timeline()
    if (!current) return
    p.seek(current.now + seconds)
    wake()
  }

  function wake() {
    clearTimeout(idle.current)
    setAwake(true)
    idle.current = window.setTimeout(() => setAwake(false), 3000)
  }

  useEffect(() => {
    const el = p.elRef.current
    const resize = () => setFull(document.fullscreenElement === stage.current)
    const update = () => setPip(!!document.pictureInPictureElement)
    document.addEventListener('fullscreenchange', resize)
    el?.addEventListener('enterpictureinpicture', update)
    el?.addEventListener('leavepictureinpicture', update)
    wake()
    return () => {
      clearTimeout(idle.current)
      document.removeEventListener('fullscreenchange', resize)
      el?.removeEventListener('enterpictureinpicture', update)
      el?.removeEventListener('leavepictureinpicture', update)
    }
  }, [p.elRef])

  async function fullscreen() {
    try {
      if (document.fullscreenElement) await document.exitFullscreen()
      else if (stage.current?.requestFullscreen) await stage.current.requestFullscreen()
      else (video() as HTMLVideoElement & { webkitEnterFullscreen(): void }).webkitEnterFullscreen()
    } catch { setNotice('Fullscreen is unavailable in this window.') }
  }

  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey ||
          (e.target as HTMLElement)?.closest('input, textarea, [contenteditable], [role=dialog], [role=slider], [role=listbox], [role=combobox]')) return
      if (!embedded && e.key === 'f') void fullscreen()
      if (replay && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
        e.preventDefault()
        skip(e.key === 'ArrowLeft' ? -5 : 5)
      }
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  })

  async function picture() {
    try {
      if (pip) await document.exitPictureInPicture()
      else await video()?.requestPictureInPicture()
    } catch { setNotice('Picture in picture is unavailable for this stream.') }
  }

  const icon = (label: string, glyph: string, action: () => void) => (
    <button aria-label={label} title={label} onClick={action} className="grid size-9 shrink-0 place-items-center rounded text-white hover:bg-white/20 focus-visible:bg-white/20">
      <Icon name={glyph} size={19} />
    </button>
  )
  const visible = awake || !playing || pip || drag != null
  return (
    <div ref={stage} onPointerMove={wake} onPointerDown={wake} onFocus={wake}
      className={cn('@container relative isolate overflow-hidden bg-black text-white', embedded || full ? 'h-dvh w-full' : 'aspect-video w-full rounded-lg', !visible && 'cursor-none')}>
      <video ref={p.bind} crossOrigin="anonymous" playsInline preload="none" poster={mount + '/poster.jpg'}
        aria-label={name + ' video'} className="absolute inset-0 size-full object-contain" onClick={p.toggle} />
      {!playing && !busy && !p.error && (
        <button onClick={p.toggle} aria-label="Play" className="absolute inset-0 grid place-items-center bg-black/20 hover:bg-black/10">
          <span className="grid size-14 place-items-center rounded-full bg-accent text-accent-fg shadow-xl sm:size-16"><Icon name="play" size={28} /></span>
        </button>
      )}
      {busy && <div role="status" className="pointer-events-none absolute inset-0 grid place-items-center">
        <span className="inline-flex items-center gap-2 rounded-md bg-black/80 px-3 py-2 text-sm"><Icon name="refresh" size={18} className="animate-spin" />{p.phase === 'connecting' ? 'Connecting' : p.phase === 'reconnecting' ? 'Reconnecting' : 'Buffering'}</span>
      </div>}
      {p.error && <div role="alert" className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-black/80 p-2 text-center text-sm">
        {p.error.title}<button onClick={p.retry} className="rounded bg-accent px-3 py-1 text-accent-fg">Retry</button>
      </div>}
      {notice && <button className="absolute left-2 top-2 rounded bg-black/80 p-2 text-xs" onClick={() => setNotice('')}>{notice} ×</button>}
      {embedded && <a className="absolute left-2 top-2 max-w-[90%] rounded bg-black/75 px-2 py-1 text-xs hover:underline" target="_blank" rel="noopener noreferrer" href={'/player' + mount}>{name}</a>}
      <div className={cn('absolute inset-x-0 bottom-0 flex flex-col bg-gradient-to-t from-black/95 to-transparent px-1 pb-1 pt-6 transition-opacity focus-within:pointer-events-auto focus-within:opacity-100 @lg:px-3 @lg:pb-2', !visible && 'pointer-events-none opacity-0')}>
        {replay && range && duration > 0.5 && (
          <div className="mx-3" onPointerCancel={() => setDrag(null)}>
            <Fader label="Live timeline" value={drag ?? (range.now - range.earliest) / duration}
              onChange={setDrag} onCommit={fraction => {
                setDrag(null)
                p.seek(range.earliest + fraction * duration)
              }} />
          </div>
        )}
        <div className="flex items-center gap-0.5 @lg:gap-1">
          {icon(playing || busy ? 'Pause' : p.error ? 'Retry' : 'Play', playing || busy ? 'pause' : 'play', p.error ? p.retry : p.toggle)}
          {replay && <button type="button" onClick={() => skip(-5)} disabled={!range || range.now - range.earliest < 0.25}
            aria-label="Rewind 5 seconds" title="Rewind 5 seconds" className="grid size-9 shrink-0 place-items-center rounded hover:bg-white/20 disabled:opacity-40">
            <svg viewBox="0 0 24 24" className="size-6" aria-hidden="true">
              <path d="M5 8a9 9 0 1 1-1 8M5 3v5h5" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" />
              <text x="12.5" y="17" textAnchor="middle" fill="currentColor" fontSize="11" fontWeight="bold">5</text>
            </svg>
          </button>}
          {icon(p.muted || !p.volume ? 'Unmute' : 'Mute', p.muted || !p.volume ? 'mute' : 'volume', p.toggleMute)}
          <div className="hidden w-24 @lg:block"><Fader label="Volume" value={p.muted ? 0 : p.volume / 100} onChange={v => p.setVolume(v * 100)} /></div>
          {replay && <button onClick={() => p.goLive()} title="Jump to live" aria-label="Jump to live" className="inline-flex h-9 items-center gap-1 whitespace-nowrap rounded px-1 font-mono text-[11px] font-semibold uppercase hover:bg-white/20">
            <span className={cn('size-2 rounded-full', playing && !delayed ? 'bg-live' : 'bg-white/60')} />{delayed ? `−${behind}s Live` : playing ? 'Live' : 'Go live'}
          </button>}
          <div className="flex-1" />
          {p.videoHeight > 0 && <span className="hidden font-mono text-xs @sm:block">{p.videoHeight}p</span>}
          {document.pictureInPictureEnabled && (playing || pip) && icon(pip ? 'Exit picture in picture' : 'Picture in picture', 'player-pip', picture)}
          {icon(full ? 'Exit fullscreen' : 'Fullscreen', full ? 'player-collapse' : 'player-expand', fullscreen)}
        </div>
      </div>
    </div>
  )
}
