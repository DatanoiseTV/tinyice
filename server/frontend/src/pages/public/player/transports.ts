/**
 * Video / low-latency transports. Imported dynamically from usePlayback so
 * audio-only listeners never download hls.js.
 */

import type Hls from 'hls.js'

export interface VideoChoices {
  levels: { label: string; value: string }[]
  tracks: { label: string; value: string }[]
  level: string
  track: string
}

export interface HlsHandle {
  engine: Hls
  chooseLevel: (value: string) => void
  chooseTrack: (value: string) => void
}

// Keep preferences mount-specific. A saved index could point to a different
// rendition when an encoder changes the ladder, so save its description.
function preference(key: string, value?: string) {
  try {
    if (value !== undefined) localStorage.setItem(key, value)
    return localStorage.getItem(key)
  } catch { return null }
}

/** master.m3u8 when the mount publishes a variant ladder, else playlist.m3u8. */
export async function resolveHLSUrl(path: string): Promise<string> {
  try {
    const res = await fetch(`${path}/master.m3u8`, { method: 'HEAD' })
    if (res.ok) return `${path}/master.m3u8`
  } catch { /* network error: fall through to the plain playlist */ }
  return `${path}/playlist.m3u8`
}

/**
 * Negotiate a WHEP viewer session and bind the remote stream to the element.
 * Resolves to a cleanup function, or null when negotiation failed.
 */
export async function attachWHEP(path: string, el: HTMLMediaElement): Promise<(() => void) | null> {
  if (typeof RTCPeerConnection === 'undefined') return null
  const pc = new RTCPeerConnection({ iceServers: [{ urls: 'stun:stun.l.google.com:19302' }] })
  const remote = new MediaStream()
  pc.addTransceiver('video', { direction: 'recvonly' })
  pc.addTransceiver('audio', { direction: 'recvonly' })
  pc.ontrack = (ev) => {
    for (const track of ev.streams[0].getTracks()) remote.addTrack(track)
    el.srcObject = remote
  }
  try {
    const offer = await pc.createOffer()
    await pc.setLocalDescription(offer)
    // The server does not trickle: wait for gathering, with a short timeout
    // for networks that cannot reach the STUN server.
    await new Promise<void>((resolve) => {
      if (pc.iceGatheringState === 'complete') return resolve()
      const t = setTimeout(resolve, 2000)
      pc.addEventListener('icegatheringstatechange', () => {
        if (pc.iceGatheringState === 'complete') { clearTimeout(t); resolve() }
      })
    })
    const res = await fetch(`${path}/whep`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/sdp' },
      body: pc.localDescription?.sdp ?? offer.sdp ?? '',
    })
    if (!res.ok) { pc.close(); return null }
    await pc.setRemoteDescription({ type: 'answer', sdp: await res.text() })
    return () => { pc.close(); el.srcObject = null }
  } catch {
    pc.close()
    return null
  }
}

/** Prefer MSE on desktop Chromium. Its native HLS support can report
 * playable while stalling on separate audio and video renditions. */
export async function attachHLS(
  url: string, el: HTMLMediaElement, current: () => boolean,
  update: (choices: VideoChoices) => void, fatal: (detail: string) => void,
): Promise<HlsHandle | null> {
  if (el.canPlayType('application/vnd.apple.mpegurl') && /Apple/.test(navigator.vendor)) {
    el.src = url
    return null
  }
  const { default: Hls } = await import('hls.js')
  if (!current()) return null
  if (!Hls.isSupported()) {
    el.src = url
    return null
  }
  const hls = new Hls({
    autoStartLoad: false, enableWorker: true, lowLatencyMode: false, startLevel: 0,
    // Allow a 15-second replay even on streams with one-second segments.
    liveSyncDurationCount: 4, liveMaxLatencyDurationCount: 20,
    maxBufferLength: 30, backBufferLength: 30,
  })
  const levelKey = `tinyice-level:${url}`
  const trackKey = `tinyice-track:${url}`
  const levels = () => hls.levels.map(({ height, bitrate }, i) => {
    const duplicate = hls.levels.some((l, j) => i !== j && l.height === height)
    const rate = `${Math.round(bitrate / 1000)} kbps`
    return { value: String(i), label: height ? `${height}p${duplicate ? ' · ' + rate : ''}` : rate }
  })
  const tracks = () => hls.audioTracks.length ? hls.audioTracks : hls.allAudioTracks
  const refresh = () => {
    if (!current()) return
    const list = tracks()
    const audio = list.map((t, i) => ({
      value: String(i),
      label: t.lang && !list.some((a, j) => i !== j && a.lang === t.lang) ? t.lang : t.name || `Track ${i + 1}`,
    }))
    const active = hls.audioTrack >= 0 ? hls.audioTrack :
      list.findIndex(t => t.name === hls.config.audioPreference?.name || (!hls.config.audioPreference && t.default))
    update({ levels: levels(), tracks: audio, level: String(hls.manualLevel), track: String(Math.max(active, 0)) })
  }
  const chooseLevel = (value: string) => {
    const level = Number(value)
    if (level !== -1 && !hls.levels[level]) return
    preference(levelKey, levels()[level]?.label ?? '')
    if (hls.loadingEnabled) hls.nextLevel = level
    else {
      hls.startLevel = Math.max(0, level)
      hls.loadLevel = level
    }
    refresh()
  }
  const chooseTrack = (value: string) => {
    const track = tracks()[Number(value)]
    if (!track) return
    preference(trackKey, track.name)
    hls.setAudioOption(track)
    refresh()
  }
  hls.on(Hls.Events.MANIFEST_PARSED, () => {
    const savedTrack = preference(trackKey)
    if (savedTrack && hls.allAudioTracks.some(t => t.name === savedTrack)) hls.config.audioPreference = { name: savedTrack }
    const savedLevel = preference(levelKey)
    const level = levels().findIndex(l => l.label === savedLevel)
    if (level >= 0) {
      hls.startLevel = level
      hls.loadLevel = level
    }
    refresh()
  })
  hls.on(Hls.Events.LEVELS_UPDATED, refresh)
  hls.on(Hls.Events.AUDIO_TRACKS_UPDATED, refresh)
  hls.on(Hls.Events.AUDIO_TRACK_SWITCHING, refresh)
  hls.on(Hls.Events.ERROR, (_, error) => {
    if (error.fatal && current()) fatal(error.details)
  })
  hls.attachMedia(el)
  hls.loadSource(url)
  return { engine: hls, chooseLevel, chooseTrack }
}
