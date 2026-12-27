import { useEffect, useState } from 'react'
import { Select } from '@/ui/controls'
import { Legend } from '@/ui/console'
import type { usePlayback } from './usePlayback'

// Safari exposes HLS audio through the media element rather than hls.js.
interface NativeTrack { enabled: boolean; label: string; language: string }
type NativeMedia = HTMLMediaElement & { audioTracks?: ArrayLike<NativeTrack> & EventTarget }

function NativeAudio({ media }: { media: NativeMedia | null }) {
  const [tracks, setTracks] = useState<NativeTrack[]>([])
  useEffect(() => {
    const list = media?.audioTracks
    if (!list) return
    const read = () => setTracks(Array.from(list))
    read()
    const events = ['addtrack', 'removetrack', 'change']
    for (const event of events) list.addEventListener(event, read)
    return () => { for (const event of events) list.removeEventListener(event, read) }
  }, [media])
  if (tracks.length < 2) return null
  return (
    <label className="flex min-w-0 max-w-full flex-col gap-1">
      <Legend>Audio</Legend>
      <Select value={String(tracks.findIndex(t => t.enabled))} className="w-auto! min-w-24"
        options={tracks.map((t, i) => ({ value: String(i), label: t.label || t.language || `Track ${i + 1}` }))}
        onValueChange={value => tracks.forEach((t, i) => { t.enabled = i === Number(value) })} />
    </label>
  )
}

/** Only show controls the active transport can actually change. */
export function VideoOptions({ playback }: { playback: ReturnType<typeof usePlayback> }) {
  const { choices, chooseLevel, chooseTrack, videoHeight } = playback
  const resolution = videoHeight ? `${videoHeight}p` : ''
  const auto = resolution && choices?.level === '-1' ? `Auto · ${resolution}` : 'Auto'
  return (
    <>
      {choices && choices.levels.length > 1 && chooseLevel ? (
        <label className="flex min-w-0 max-w-full flex-col gap-1">
          <Legend>Quality</Legend>
          <Select value={choices.level} onValueChange={chooseLevel} className="w-auto! min-w-24"
            options={[{ value: '-1', label: auto }, ...choices.levels.slice().reverse()]} />
        </label>
      ) : resolution && <span className="num font-mono text-xs text-muted">{resolution}</span>}
      {!choices && playback.transport === 'HLS' && <NativeAudio media={playback.elRef.current} />}
      {choices && choices.tracks.length > 1 && chooseTrack && (
        <label className="flex min-w-0 max-w-full flex-col gap-1">
          <Legend>Audio</Legend>
          <Select value={choices.track} onValueChange={chooseTrack} className="w-auto! min-w-24 [&>span]:[overflow-wrap:anywhere]" options={choices.tracks} />
        </label>
      )}
    </>
  )
}
