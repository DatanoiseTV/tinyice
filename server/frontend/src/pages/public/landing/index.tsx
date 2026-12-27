import { useMemo, useState } from 'react'
import { Panel, Legend, Readout, Tally } from '@/ui/console'
import { Button, Segmented } from '@/ui/controls'
import { EmptyState } from '@/ui/display'
import { Icon, registerIcons } from '@/ui/icons'
import { CopyButton, SearchInput } from '@/ui/kit'
import { compact } from '@/lib/format'
import { toast } from '@/lib/toast'
import { Brand, PublicShell } from '../shared/Chrome'
import { MiniPlayer, PlayButton, PlayerProvider, useMiniPlayer } from '../shared/Player'
import { StationRow } from '../shared/StationCard'
import { pageMeta, playerPath, streamUrl, useStations, type Station } from '../shared/stations'
import { MARKDOWN_CLASS, renderSafeMarkdown } from '../shared/markdown'

registerIcons({
  favorite: { d: 'M10 2l2.4 5 5.6.8-4 3.9.9 5.6L10 14.6l-4.9 2.7.9-5.6-4-3.9L7.6 7z', fill: true },
})

const favoritesKey = 'tinyice-public-favorites'
function readFavorites(): string[] {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(favoritesKey) || '[]')
    if (Array.isArray(saved)) return saved.filter((v) => typeof v === 'string')
  } catch { /* A private browser may block storage. */ }
  return []
}

type Filter = 'all' | 'video' | 'audio' | 'favorites'

function Masthead({ stations, connected }: { stations: Station[]; connected: boolean }) {
  const m = pageMeta()
  const live = stations.filter((s) => s.live)
  const viewers = live.reduce((n, s) => n + s.viewers, 0)
  const listeners = live.reduce((n, s) => n + s.listeners, 0)
  return (
    <section className="grid items-center gap-5 py-6 sm:grid-cols-[minmax(0,1fr)_auto] sm:py-9">
      <div className="flex items-center gap-4">
        {m.logoUrl && <div className="shrink-0"><Brand size={72} /></div>}
        <div className="min-w-0 [overflow-wrap:anywhere]">
          <h1 className="text-[30px] font-semibold leading-[1.1] tracking-tight text-ink lg:text-[42px]">{m.title}</h1>
          {m.subtitle && <p className="mt-1 text-[15px] text-muted">{m.subtitle}</p>}
        </div>
      </div>
      <div className="grid grid-cols-3 divide-x divide-line sm:[&>div>div]:justify-end sm:text-right">
        <Readout className="sm:pr-5" label="On air" value={live.length} />
        <Readout className="px-3 sm:px-5" label="Watching" value={compact(viewers)} />
        <Readout className="pl-3 sm:pl-5" label="Listening" value={compact(listeners)} />
      </div>
      {!connected && <p role="status" className="text-warn sm:col-span-2">Reconnecting. Showing the last known stream status.</p>}
    </section>
  )
}

function Board() {
  const { stations, connected } = useStations()
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const [favorites, setFavorites] = useState(readFavorites)
  const { markdown } = pageMeta()
  const html = useMemo(() => markdown && renderSafeMarkdown(markdown), [markdown])
  const needle = query.trim().toLowerCase()
  const visible = stations.filter((s) =>
    (filter === 'all' || (filter === 'favorites' ? favorites.includes(s.mount) : (filter === 'video') === s.hasVideo)) &&
    (!needle || [s.name, s.mount, s.song, s.genre, s.description].some((v) => v.toLowerCase().includes(needle))))
  const audio = visible.filter((s) => !s.hasVideo && s.live)
  const video = visible.filter((s) => s.hasVideo && s.live)
  const off = visible.filter((s) => !s.live)

  function favorite(s: Station) {
    const saved = favorites.includes(s.mount)
    const label = saved ? 'Remove from favorites' : 'Add to favorites'
    return (
      <button type="button" aria-label={`${label} · ${s.name || s.mount}`} title={label} aria-pressed={saved}
        className="grid size-9 place-items-center rounded-md text-muted hover:bg-hover hover:text-ink aria-pressed:text-accent"
        onClick={() => {
          const next = saved ? favorites.filter((m) => m !== s.mount) : [...favorites, s.mount]
          setFavorites(next)
          try { localStorage.setItem(favoritesKey, JSON.stringify(next)) }
          catch { toast.info('Storage unavailable. Favorites will last until you reload.') }
        }}>
        <Icon name="favorite" size={18} solid={saved} />
      </button>
    )
  }

  return (
    <PlayerProvider>
      <Masthead stations={stations} connected={connected} />
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <SearchInput className="min-w-0 flex-1 basis-64 [&_input]:h-10!" value={query} onChange={setQuery} placeholder="Search rooms, stations or tracks" />
        <div className="max-sm:w-full [&_button]:h-9! max-sm:[&_button]:flex-1 max-sm:[&_button]:px-1! max-sm:[&>div]:w-full">
          <Segmented<Filter> label="Stream type" options={[
            { value: 'all', label: 'All' }, { value: 'video', label: 'Video' },
            { value: 'audio', label: 'Audio' }, { value: 'favorites', label: 'Favorites' },
          ]} value={filter} onChange={setFilter} />
        </div>
      </div>
      <div className="space-y-3 pb-10">
        {!visible.length && (
          <Panel legend="Stream guide" flush>
            {stations.length ? (
              <EmptyState icon={<Icon name="search" size={20} />} title={filter === 'favorites' && !favorites.length ? 'Star a stream to save it here' : 'No matching streams'}
                action={<Button onClick={() => { setQuery(''); setFilter('all') }}>Show all streams</Button>} />
            ) : <EmptyState icon={<Icon name="streams" size={20} />} title="No streams listed" body="This guide updates when a stream goes live." action={<a href="/explore" className="text-accent hover:underline">Open Explore</a>} />}
          </Panel>
        )}
        {audio.length > 0 && (
          <Panel legend="Live audio" lamp="live" flush>
            <ul>{audio.map((s) => <StationRow key={s.mount} s={s} favorite={favorite(s)} />)}</ul>
          </Panel>
        )}
        {video.length > 0 && (
          <Panel legend="Live video" lamp="live" actions={<Legend>{video.length} on air</Legend>} flush>
            <ul className="grid gap-px overflow-hidden rounded-b-lg bg-line md:grid-cols-2">
              {video.map((s) => (
                <li key={s.mount} className="flex min-w-0 items-center gap-2 max-[370px]:flex-wrap max-[370px]:justify-between bg-surface px-3 py-3 hover:bg-raised sm:px-4 md:last:odd:col-span-2">
                  <div className="min-w-0 flex-1 max-[370px]:basis-full [overflow-wrap:anywhere]">
                    <a className="text-[16px] font-semibold text-ink hover:underline" href={playerPath(s.mount)}>{s.name || s.mount}</a>
                    {s.song && <p className="mt-0.5 text-sm text-muted">{s.song}</p>}
                    <div className="mt-1 flex items-center gap-2 text-xs text-muted">
                      <Tally on label="Live" />
                      <span className="inline-flex items-center gap-1"><Icon name="eye" size={14} /><span className="num font-mono">{s.viewers}</span><span className="sr-only">watching</span></span>
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center [&_button]:size-9">
                    <CopyButton text={streamUrl(s.mount) + (s.format.includes('mpegurl') ? '/playlist.m3u8' : '')} label={`Copy stream URL for ${s.name || s.mount}`} />
                    {favorite(s)}
                  </div>
                  <PlayButton station={s} />
                </li>
              ))}
            </ul>
          </Panel>
        )}
        {off.length > 0 && (
          <Panel legend="Off air" title={String(off.length)} lamp="off" flush>
            <ul>{off.map((s) => <StationRow key={s.mount} s={s} favorite={favorite(s)} />)}</ul>
          </Panel>
        )}
        {html && <Panel legend="Station information"><div className={`${MARKDOWN_CLASS} [overflow-wrap:anywhere]`} dangerouslySetInnerHTML={{ __html: html }} /></Panel>}
      </div>
      <PlayerPad />
      <MiniPlayer stations={stations} />
    </PlayerProvider>
  )
}

function PlayerPad() {
  const p = useMiniPlayer()
  return <div className={p.mount ? 'h-16' : 'h-0'} aria-hidden />
}

export function App() {
  return (
    <PublicShell>
      <main className="mx-auto max-w-[1080px] px-5">
        <Board />
      </main>
    </PublicShell>
  )
}
