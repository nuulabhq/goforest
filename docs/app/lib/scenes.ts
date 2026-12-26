import type { LandmarkId } from './three/park-map-scene'

// Keep the six navigable regions separate from the places visited along a trail.
// The coordinates locate Timber's feet on each 1254 × 408 painting.
export type Mark = [x: number, y: number, height: number]
function stop(action: string, path: Mark[], sound: LandmarkId | null = null) {
  return { action, path, sound }
}

export const scenes = {
  directory: stop('Trace the trail', [[418, 335, 82], [471, 346, 104], [529, 364, 135], [605, 387, 173]]),
  market: stop('Toss confetti', [[410, 301, 84], [477, 325, 112], [525, 347, 132], [584, 385, 171]]),
  library: stop('Turn a page', [[579, 272, 75], [620, 302, 99], [657, 340, 123], [734, 381, 172]]),
  hourglass: stop('Stir the leaves', [[704, 338, 76], [597, 348, 102], [562, 367, 135], [665, 385, 175]]),
  'lab-orm': stop('Splash the wheel', [[451, 309, 80], [505, 324, 101], [534, 351, 125], [601, 386, 166]], 'waterfall'),
  'lab-resilience': stop('Switch the signal', [[414, 287, 72], [513, 317, 99], [629, 341, 131], [690, 388, 176]]),
  'lab-ai': stop('Stoke the fire', [[663, 251, 66], [569, 275, 97], [511, 325, 128], [589, 381, 164]]),
  'lab-cli': stop('Plane the wood', [[395, 294, 80], [490, 324, 104], [555, 351, 128], [622, 385, 170]]),
  camp: stop('Light the lantern', [[817, 306, 75], [739, 319, 102], [642, 349, 136], [586, 382, 177]]),
  frame: stop('Mark the joints', [[857, 317, 82], [769, 339, 99], [703, 355, 130], [642, 386, 170]]),
  orchard: stop('Pick an apple', [[539, 322, 70], [482, 341, 94], [566, 364, 137], [688, 388, 168]]),
  post: stop('Send a letter', [[401, 313, 72], [492, 334, 98], [563, 357, 130], [662, 386, 169]]),
  bell: stop('Ring the bell', [[529, 349, 68], [469, 358, 96], [524, 366, 130], [627, 387, 163]]),
  canoe: stop('Make ripples', [[409, 338, 82], [496, 345, 112], [568, 362, 136], [657, 387, 169]], 'bridge'),
  nursery: stop('Grow a seedling', [[850, 315, 70], [792, 334, 93], [706, 353, 123], [642, 388, 167]]),
  range: stop('Hit the bullseye', [[428, 286, 67], [507, 305, 99], [566, 349, 130], [690, 388, 165]]),
  stars: stop('Find a constellation', [[539, 328, 81], [481, 340, 105], [590, 363, 138], [707, 387, 161]]),
  junction: stop('Signal the train', [[458, 297, 69], [482, 318, 99], [514, 350, 131], [554, 384, 168]]),
  balloon: stop('Fire the burner', [[423, 310, 61], [506, 339, 97], [585, 362, 125], [690, 383, 177]]),
  cinema: stop('Start the show', [[683, 295, 78], [593, 319, 101], [536, 346, 128], [560, 382, 166]]),
  mine: stop('Light the crystals', [[912, 300, 52], [832, 325, 79], [707, 345, 115], [620, 383, 162]]),
  garden: stop('Scatter petals', [[885, 208, 67], [839, 259, 94], [765, 335, 130], [672, 381, 180]]),
  harbor: stop('Catch the breeze', [[413, 268, 83], [493, 292, 103], [562, 339, 136], [660, 385, 169]], 'bridge'),
}

export type SceneId = keyof typeof scenes
export type BannerId = LandmarkId | SceneId
export function isScene(id: string): id is SceneId {
  return Object.hasOwn(scenes, id)
}

// The badges still carry their region's trim color. Every chapter inherits
// its parent stop even in archived releases, whose ordering can differ.
export interface GuideStop {
  scene: SceneId
  label: string
  code: string
}
function badge(scene: SceneId, label: string, code: string): GuideStop {
  return { scene, label, code }
}
const stops: Partial<Record<string, GuideStop>> = {
  learn: badge('camp', 'Scout Camp', 'LOG'),
  'architecture-di': badge('frame', 'Timber Frame', 'DI'),
  graphql: badge('orchard', 'Apple Orchard', 'GQL'),
  'databases-datalakes-nosql': badge('canoe', 'Canoe Landing', 'DB'),
  microservices: badge('post', 'Forest Post', 'RPC'),
  'realtime-webhooks': badge('bell', 'Camp Bell', 'LIVE'),
  'batteries-ecosystem': badge('nursery', 'Tree Nursery', 'GROW'),
  'testing-e2e': badge('range', 'Archery Range', 'TEST'),
  'observability-benchmarks': badge('stars', 'Observatory', 'OBS'),
  sdks: badge('junction', 'Pine Junction', 'SDK'),
  'cli-deployment': badge('balloon', 'Balloon Meadow', 'SHIP'),
  examples: badge('cinema', 'Pine Cinema', 'APPS'),
  troubleshooting: badge('mine', 'Crystal Mine', 'FIX'),
  upgrading: badge('garden', 'Terrace Garden', 'UP'),
  compatibility: badge('harbor', 'Sailboat Harbor', 'FIT'),
}
export function guideStop(guide: { slug: string, parentSlug?: string }) {
  return stops[guide.parentSlug ?? guide.slug]
}
