import type { LandmarkId } from '~/lib/three/park-map-scene'

export function useForestSound() {
  const volume = useState('forest-volume', () => 32)
  const muted = useState('forest-muted', () => false)
  const unavailable = useState('forest-sound-error', () => false)
  const landmark = useState<LandmarkId | null>('forest-sound-landmark', () => null)
  return { volume, muted, unavailable, landmark }
}

// One audio graph for the app, including navigation between layouts. Browsers
// require a user gesture to start it. No files are fetched for muted visitors.
export function useForestAmbience() {
  const { volume, muted, unavailable, landmark } = useForestSound()
  const preference = 'forest-sound'
  let context: AudioContext | undefined
  let master: GainNode
  let river: GainNode
  let loadingWater = false
  const abort = new AbortController()

  async function loop(track: string, output: GainNode) {
    const audio = context!
    const response = await fetch('/forest/sounds/' + track + '.mp3', { signal: abort.signal })
    if (!response.ok) throw new Error('Could not load ' + track)
    const buffer = await audio.decodeAudioData(await response.arrayBuffer())
    if (abort.signal.aborted) return
    const source = audio.createBufferSource()
    source.buffer = buffer
    source.loop = true
    source.connect(output)
    source.start()
  }

  function failed() {
    if (abort.signal.aborted) return
    unavailable.value = true
    void context?.close()
    context = undefined
    loadingWater = false
  }

  function mix() {
    if (!context) return
    const level = landmark.value === 'waterfall' ? .85 : landmark.value === 'bridge' ? .48 : 0
    const quiet = muted.value || volume.value === 0
    master.gain.setTargetAtTime(quiet ? 0 : volume.value / 100, context.currentTime, .055)
    river.gain.setTargetAtTime(level, context.currentTime, .38)
    if (level && !quiet && !loadingWater) {
      loadingWater = true
      void loop('water', river).catch(() => { loadingWater = false })
    }
  }

  function play() {
    if (document.hidden || muted.value || volume.value === 0) return
    try {
      if (!context) {
        unavailable.value = false
        context = new AudioContext()
        master = context.createGain()
        river = context.createGain()
        master.gain.value = river.gain.value = 0
        master.connect(context.destination)
        river.connect(master)
        void loop('woods', master).catch(failed)
        mix()
      }
      if (context.state !== 'running') void context.resume().catch(failed)
    } catch { failed() }
  }

  function gesture() {
    if (!unavailable.value && context?.state !== 'running') play()
  }

  onMounted(() => {
    try {
      const saved = JSON.parse(localStorage.getItem(preference) || 'null')
      if (Number.isFinite(saved?.volume)) volume.value = Math.max(0, Math.min(100, saved.volume))
      muted.value = saved?.muted === true
    } catch { /* Storage may be disabled. */ }

    watch([volume, muted], () => {
      try {
        localStorage.setItem(preference, JSON.stringify({ volume: volume.value, muted: muted.value }))
      } catch { /* Keep the in-memory choice. */ }
      if (!muted.value && volume.value > 0) play()
      mix()
    })
    watch(landmark, mix)
    const options = { signal: abort.signal }
    window.addEventListener('click', gesture, options)
    window.addEventListener('keydown', gesture, options)
    document.addEventListener('visibilitychange', () => {
      if (document.hidden || muted.value || volume.value === 0) void context?.suspend()
      else if (context) play()
    }, options)
  })

  onBeforeUnmount(() => {
    abort.abort()
    void context?.close()
  })
}
