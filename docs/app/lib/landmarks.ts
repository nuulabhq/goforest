import type { LandmarkId } from './three/park-map-scene'

// Percentage coordinates in the uncropped valley.webp illustration.
export const landmarkCenters = {
  cabin: [16, 64],
  waterfall: [48, 59],
  mountain: [50, 26],
  bridge: [80, 69],
  zipline: [84, 26],
  watchtower: [17, 24],
} as const satisfies Record<LandmarkId, readonly [number, number]>
