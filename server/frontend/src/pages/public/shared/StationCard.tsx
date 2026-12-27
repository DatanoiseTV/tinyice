import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Badge } from '@/ui/display'
import { Legend, Tally } from '@/ui/console'
import { Icon, Logo } from '@/ui/icons'
import { CopyButton } from '@/ui/kit'
import { codec } from '@/lib/format'
import { cn } from '@/lib/cn'
import { PlayButton, useMiniPlayer } from './Player'
import { pageMeta, playerPath, streamUrl, type Station } from './stations'

/** Refresh only visible stills. No media elements or HLS connections on the guide. */
export function Poster({ mount }: { mount: string }) {
  const img = useRef<HTMLImageElement>(null)
  const [stamp, setStamp] = useState(0)
  const [ready, setReady] = useState(false)
  const [logoFailed, setLogoFailed] = useState(false)
  const { logoUrl } = pageMeta()

  useEffect(() => {
    const refresh = () => {
      if (document.hidden || !img.current) return
      const { top, bottom } = img.current.getBoundingClientRect()
      if (bottom > 0 && top < window.innerHeight) setStamp(Math.floor(Date.now() / 45000))
    }
    const timer = window.setInterval(refresh, 45000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [])

  return (
    <div className="relative grid aspect-video w-full place-items-center overflow-hidden bg-bg">
      {!ready && (logoUrl && !logoFailed
        ? <img src={logoUrl} alt="" width={64} height={64} onError={() => setLogoFailed(true)} className="rounded-md" />
        : <Logo size={56} />)}
      <img ref={img} src={`${mount}/poster.jpg${stamp ? `?v=${stamp}` : ''}`} alt="" loading="lazy" decoding="async"
        onLoad={() => setReady(true)} onError={() => setReady(false)}
        className={cn('absolute inset-0 size-full object-contain', !ready && 'opacity-0')} />
    </div>
  )
}

/** Live video uses a linked still and a separate, always visible Watch action. */
export function VideoCard({ s, favorite, details }: { s: Station; favorite?: ReactNode; details?: boolean }) {
  const name = s.name || s.mount
  return (
    <li className="flex min-w-0 flex-col overflow-hidden rounded-lg border border-line bg-surface transition-colors hover:border-line-strong focus-within:border-accent">
      <a href={playerPath(s.mount)} className="group relative block focus-visible:-outline-offset-2">
        <Poster mount={s.mount} />
        <span className="absolute left-2 top-2 inline-flex items-center gap-2 rounded bg-bg/95 px-2 py-1">
          <Tally on label="Live" />
          <span className="inline-flex items-center gap-1 text-xs text-ink">
            <Icon name="eye" size={14} /><span className="num font-mono">{s.viewers}</span><span className="sr-only">watching</span>
          </span>
        </span>
        <div className="border-t border-line px-3 pt-3 [overflow-wrap:anywhere]">
          <h3 className="text-[16px] font-semibold leading-snug text-ink group-hover:underline">{name}</h3>
          {s.song && <p className="mt-1 text-sm text-muted">{s.song}</p>}
        </div>
      </a>
      {details && (
        <div className="space-y-2 px-3 pt-2 [overflow-wrap:anywhere]">
          {name !== s.mount && <p className="font-mono text-[11px] text-muted">{s.mount}</p>}
          <Meta s={s} />
          {s.description && <p className="text-xs text-muted">{s.description}</p>}
        </div>
      )}
      <div className="mt-auto flex flex-wrap items-center justify-between gap-2 p-3">
        <PlayButton station={s} />
        <div className="flex items-center [&_button]:size-9">
          <CopyButton text={streamUrl(s.mount) + (s.format.includes('mpegurl') ? '/playlist.m3u8' : '')} label={`Copy stream URL for ${name}`} />
          {favorite}
        </div>
      </div>
    </li>
  )
}

function Meta({ s }: { s: Station }) {
  const fmt = s.format.includes('mpegurl') ? 'HLS' : s.format ? codec(s.format) : ''
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {fmt && <Badge>{fmt}</Badge>}
      {s.bitrate > 0 && <Badge className="num font-mono">{s.bitrate} kbps</Badge>}
      {s.hasVideo && <Badge tone="info">Video</Badge>}
      {s.genre && <Badge>{s.genre}</Badge>}
    </div>
  )
}

function Audience({ s }: { s: Station }) {
  const n = s.hasVideo ? s.viewers : s.listeners
  const label = s.hasVideo ? 'viewer' : 'listener'
  return (
    <span className="inline-flex items-baseline gap-1.5">
      <span className="num font-mono text-[15px] font-medium text-ink">{n}</span>
      <Legend>{label}{n !== 1 && 's'}</Legend>
    </span>
  )
}

function Actions({ s }: { s: Station }) {
  return (
    <div className="flex items-center gap-0.5">
      <CopyButton text={streamUrl(s.mount) + (s.format.includes('mpegurl') ? '/playlist.m3u8' : '')} label="Copy stream URL" />
      <a href={playerPath(s.mount)} aria-label={`Open player for ${s.mount}`} title="Open player" className="flex size-7 items-center justify-center rounded-md text-faint transition-colors hover:bg-hover hover:text-ink">
        <Icon name="external" size={14} />
      </a>
    </div>
  )
}

function Lines({ s, big }: { s: Station; big?: boolean }) {
  const nowPlaying = s.song || s.name || s.mount
  return (
    <>
      <div className="flex items-center gap-2">
        <Tally on={s.live} />
        <span className="min-w-0 [overflow-wrap:anywhere] font-mono text-[11px] text-faint">{s.mount}</span>
        {s.live && <Legend className="text-live">Live</Legend>}
      </div>
      <div className={cn('mt-1 [overflow-wrap:anywhere] font-medium text-ink', big ? 'text-base' : 'text-[14px]', !s.live && 'text-muted')} title={nowPlaying}>{nowPlaying}</div>
      <div className="[overflow-wrap:anywhere] text-xs text-muted">{s.song && s.name && s.name !== s.mount ? s.name : (big && s.description) || ' '}</div>
    </>
  )
}

/** Dense board row: the landing page list. */
export function StationRow({ s, favorite }: { s: Station; favorite: ReactNode }) {
  const p = useMiniPlayer()
  const active = p.mount === s.mount
  return (
    <li className={cn('flex items-center gap-3 border-b border-line px-4 py-3 last:border-b-0 max-sm:flex-wrap', active && 'bg-accent/[0.06]')}>
      <PlayButton station={s} size="lg" />
      <div className="min-w-0 flex-1 max-sm:basis-[calc(100%-3.5rem)]">
        <Lines s={s} big />
        <div className="mt-2 md:hidden"><Meta s={s} /></div>
      </div>
      <div className="hidden shrink-0 md:block"><Meta s={s} /></div>
      <div className="flex shrink-0 items-center gap-3 max-sm:w-full max-sm:justify-between min-[370px]:max-sm:pl-14">
        <Audience s={s} />
        <div className="flex items-center [&_button]:size-9 [&_a]:size-9"><Actions s={s} />{favorite}</div>
      </div>
    </li>
  )
}

/** Card: the Explore grid. */
export function StationCard({ s }: { s: Station }) {
  const p = useMiniPlayer()
  if (s.live && s.hasVideo) return <VideoCard s={s} details />
  const active = p.mount === s.mount
  return (
    <li className={cn('flex min-w-0 flex-col overflow-hidden rounded-lg border bg-surface transition-colors', active ? 'border-accent' : 'border-line hover:border-line-strong')}>
      <div className="flex min-w-0 flex-1 flex-col p-4">
        <Lines s={s} big />
        <div className="mt-3"><Meta s={s} /></div>
        {s.description && <p className="mt-2 line-clamp-2 text-xs text-muted">{s.description}</p>}
        <div className="mt-auto flex flex-wrap items-center justify-between gap-3 pt-4">
          <div className="flex items-center gap-2.5"><PlayButton station={s} /><Audience s={s} /></div>
          <div className="flex items-center [&_button]:size-9 [&_a]:size-9"><Actions s={s} /></div>
        </div>
      </div>
    </li>
  )
}
