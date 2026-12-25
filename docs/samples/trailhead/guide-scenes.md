# Illustrated documentation stops

These backgrounds were made with the built-in ImageGen tool using [Lakeside](../../public/forest/lakeside.webp) as the visual reference. The six park locations have their [original illustrations](illustrations.md). Each additional guide has its own setting. Child pages follow their parent, including in older versions. The guide to the example applications uses Pine Cinema. The searchable application collection has the maker fair.

The [scene list](../../app/lib/scenes.ts) assigns walking paths, action labels and sounds. [SceneEffects](../../app/components/SceneEffects.vue) draws the interactive details in the same 1254 × 408 coordinate system. The [guide badges](../../app/components/GuideMotif.vue) use the park's original shield and a new illustration inside each one.

## Guide directory

[directory.webp](../../public/forest/scenes/directory.webp)

```text
Use case: illustration-story. Create ONE single very wide 3:1 cinematic panorama for the welcome desk of this same animated forest park, in the exact gorgeous hand-painted cel animation style and color palette of the reference. The reference contains three strips, we need a single wide painting here. Invent a NEW location. A strong focal subject at 73% across: a beautiful park ranger information board, constructed of whittled dark wood with a little green shingle cap, a huge unfolded cream-yellow illustrated trail map pinned onto it, depicting a winding dashed red route through charming little green pine trees and a blue river. An old brass lantern hangs from one side. A vintage red rucksack and a rolled chart lean on its right post. Giant towering redwood trees with rich dark bark and lush ferns frame a sunlit forest glade. Far away a glimpse of pine-clad hills and golden rays. Fireweed wildflowers and crisp highlights. Wide unobstructed sandy footpath in the foreground at the lower edge, from the left side to in front of the board, for our animated character. Main board centered vertically, filling three quarters of image height, entirely at right of center, left third is shady trees. Vibrant color, deep lush teal shadows, bright soft sunlight, clean ink contours, iconic silhouettes. Absolutely NO characters people animals gophers, no letters, words or numbers, no UI, frames, logos or lettering anywhere, even on map. No cabins, waterfalls, bridges. No panels or divisions. Full bleed wide 3:1 landscape.
```

## Panorama prompts

Each sheet uses this prompt followed by the three strip descriptions below. The site serves an individual WebP for each scene. Each cut excludes four pixels near the boundary before scaling to the banner dimensions.

```text
Use case: illustration-story. Make a SQUARE full-bleed triptych sprite sheet for the same animated forest guide as the supplied image, consisting of EXACTLY THREE DISTINCT SUPER-WIDE panoramic background paintings stacked vertically in three equal horizontal bands with straight horizontal hard cuts at 1/3 height and 2/3 height. Each strip is an uninterrupted 3:1 panorama from left edge to right edge. No borders, gutters, typography, margins or lettering. Use the attached illustration purely as the style and panel layout reference, reinvent all of its scenery. Match its exceptional hand painted cel animation art, clean ink contours, graphic deep teal shadows, warm sunlit highlights, layered evergreens, dappled sunbeams, crisp jewel colors and atmospheric depth. Distinct locations, camera angles, times of day and foregrounds. Very legible, beautiful iconic silhouettes. In EACH of the three strips place the fully visible main subject at 72% across from the left and centered vertically in the band, LARGE and impressive. Reserve the left third for naturally darker scenery. Leave clear walkable ground for a character from the middle at x=40% to x=65% near the lower edge of each scene, with no obstructions in this area. Draw ONLY scenery. No characters, no humans or animals, no signs, letters, numbers, symbols, UI or borders. No waterfall, cabin, footbridge, watchtower, mountain gateway or zipline. No 3D or photorealism. Each band is a NEW scene.
```

### Example apps, reference and releases

[market.webp](../../public/forest/scenes/market.webp) · [library.webp](../../public/forest/scenes/library.webp) · [hourglass.webp](../../public/forest/scenes/hourglass.webp)

```text
TOP STRIP: Example applications. Summer maker fair in an alpine park, three lovely colorful open market stalls of varying sizes in a crescent facing the viewer. Sunny bunting of tiny triangular pennants above. Rich striped canvas awnings, big cherry red and cream in the center, turquoise and honey yellow on the sides. The stalls display beautiful handmade miniature wooden sailboats, windmills and toy wagons on counters. A broad sandy plaza across the front, pine borders and little daisies.
MIDDLE STRIP: API Reference. A majestic woodland library built right into the open hollow of a HUGE living redwood. Close view into warm curved shelves packed with beautifully arranged multicolored leather bound books nestled inside the trunk. Curving wooden steps around the tree, two warm brass hanging lamps, a large open cream-colored blank page book upon an ornate wooden reading pedestal at 76% across. Tangled roots and ferns. Golden afternoon sun streaming in from the left. Empty dirt floor across foreground.
BOTTOM STRIP: Version archive. A magnificent monumental brass hourglass with honey-gold sand in an elaborately carved dark oak frame stands outdoors on a low stone plinth on the right in a tranquil autumn grove, surrounded by maple foliage in brilliant yellow ochre orange and crimson, blue distant hills, bright mossy rocks and fallen red maple leaves. The whole magical hourglass visible, very large and centered at 73%. Unobstructed warm earth foreground.
```

### Data, resilience and AI playgrounds

[lab-orm.webp](../../public/forest/scenes/lab-orm.webp) · [lab-resilience.webp](../../public/forest/scenes/lab-resilience.webp) · [lab-ai.webp](../../public/forest/scenes/lab-ai.webp)

```text
TOP STRIP: Data playground. A gigantic chestnut-colored wooden water wheel on its own axle between two low stone supports at the edge of a bright turquoise mountain creek. A narrow wooden millrace feeds it from upper right. Lively white spray, wild flowers and a dry open gravel bank from the left through center foreground.
MIDDLE STRIP: Resilience playground. A bright red enamel traditional railway semaphore signal and a striped moving arm by a curving single narrow-gauge mountain railroad switch, a green glowing circular lamp. Shiny rails curving away to far right through a cut between slopes in the trees. Warm red poppies, pine forest and open dirt on the left and center near foreground. No train.
BOTTOM STRIP: AI playground. A cozy circular stone fire pit with glowing burning logs centered at 74%, surrounded by little sawn log seats and a brass kettle hanging from a simple wooden tripod next to the fire in a secluded alpine wildflower meadow under a deep peach and pink sunset. Deep blue firs, pale smoke, open sandy ground across foreground.
```

### CLI playground, Learn and architecture

[lab-cli.webp](../../public/forest/scenes/lab-cli.webp) · [camp.webp](../../public/forest/scenes/camp.webp) · [frame.webp](../../public/forest/scenes/frame.webp)

```text
TOP STRIP: CLI playground. Outdoor carpentry bench at a forest workshop. Warm sun pours over beautiful honey pine boards, pile of wood shavings, mallet, hand plane, neatly arranged old tools on a rack and a round wooden wagon wheel propped up behind the workbench. Bright sunlit packed dirt across foreground.
MIDDLE STRIP: Learn by building. A wonderfully detailed small triangular orange canvas scouting tent with its flaps wide open, a bedroll and a bright green backpack with a rolled mat outside and a glowing lantern in a pine grove clearing full of wildflowers, rolling alpine meadows beyond. Wide open grassy soil foreground.
BOTTOM STRIP: Architecture. A large, beautiful timber frame in the process of being raised, an open skeleton of a great hall made of heavy interlocking golden beams, no walls, no roof, with wooden supports and a rope pulley lifting a crossbeam. A few logs stacked nearby on the right. Pine forest in sunshine. Wide open dirt foreground.
```

### GraphQL, microservices and real time

[orchard.webp](../../public/forest/scenes/orchard.webp) · [post.webp](../../public/forest/scenes/post.webp) · [bell.webp](../../public/forest/scenes/bell.webp)

```text
TOP STRIP: GraphQL. A magical orchard. A single majestic spreading apple tree with an intricate branching canopy, shiny bright red apples amid sunlit green leaves. Two bushel baskets at the base of the tree. Warm grass with a walkable path in the foreground.
MIDDLE STRIP: Microservices. An idyllic forest post office in the open air. A row of rounded brightly colored retro metal mailboxes on wooden posts, in red, blue, green and amber. One is open with a stack of cream envelopes, raised red flags. Fir trees, flowers and a sandy path in front of the boxes.
BOTTOM STRIP: Real-time webhooks. Large warm brass swinging camp bell hanging from a stout carved wooden crossbar between two tall posts, a long braided rope with a wooden pull, pine needles, golden morning haze over blue woodland hills and the wide open grassy path in the foreground.
```

### Data lakes, ecosystem and testing

[canoe.webp](../../public/forest/scenes/canoe.webp) · [nursery.webp](../../public/forest/scenes/nursery.webp) · [range.webp](../../public/forest/scenes/range.webp)

```text
TOP STRIP: Data lakes and databases. A vivid scarlet canoe pulled onto the sunny shore of a still turquoise alpine lake next to a little wooden dock, paddles. Calm reflections of pine forests and jagged blue peaks, peach clouds, lily pads, wide dry sandy near bank all across the foreground.
MIDDLE STRIP: Ecosystem. A lush open-air tree nursery with rows of beautiful small potted evergreen seedlings, a vintage green watering can, sacks of potting soil, a delicate small Victorian greenhouse made of glass with teal iron tracery glowing in sunlight, sunny dirt apron in front.
BOTTOM STRIP: Testing. Forest archery practice range. Three charming round bullseye targets on wooden stands in a grassy clearing in staggered sizes. Nearest and largest target on the right around 76%, bright painted concentric red, cream, blue and yellow rings, two arrows in the bullseye. Large hay bales, a grassy dirt lane across front.
```

### Observability, deployment and example guides

[stars.webp](../../public/forest/scenes/stars.webp) · [balloon.webp](../../public/forest/scenes/balloon.webp) · [cinema.webp](../../public/forest/scenes/cinema.webp)

```text
TOP STRIP: Observability. A grand astronomical brass refracting telescope on a substantial wood tripod angled up toward the starry lavender evening sky in a high pine meadow. A round, distinctive mint-green copper observatory dome behind it to right. Distant lavender peaks and bright grassy foreground.
MIDDLE STRIP: CLI and deployment. A red and gold striped hot air balloon with basket below at 74% across floats very low just rising from an alpine meadow of golden flowers. Abundant open blue sky with white summer clouds over distant gentle slopes. A small wicker picnic basket near the right edge. Wide grassy ground in front.
BOTTOM STRIP: Example apps guide. A grand outdoor summer cinema at blue dusk. A rectangle of warm cream projection cloth stretched between pine trunks, displaying a picturesque painted scene of fir trees in silhouette and a sunrise, surrounded by strings of golden bulbs. To the right a vintage film projector with two circular reels on a box pointing towards the screen. Broad grassy space in front.
```

### Troubleshooting, upgrades and compatibility

[mine.webp](../../public/forest/scenes/mine.webp) · [garden.webp](../../public/forest/scenes/garden.webp) · [harbor.webp](../../public/forest/scenes/harbor.webp)

```text
TOP STRIP: Troubleshooting. The glowing mouth of a deep jewel mine surrounded by angular amethyst and turquoise crystals, natural dark rocky opening. A rust-red ore cart filled with violet crystals on the right. Brass lamps, overhanging ferns and a broad gravel lane lit by sunlight in front.
MIDDLE STRIP: Upgrading. A beautiful terraced alpine flower garden in late spring, curving stone steps climb up to an elegant rose-covered open pergola trellis on the right at the top of the hill. Rose vines, pink flowering trees with airborne petals, pines and green mountains in background. Broad flagstone landing along foreground.
BOTTOM STRIP: Compatibility. A colorful forest harbor, three different little wooden sailboats with crisp triangular sails in glowing turquoise, yellow and coral are moored side by side to pilings in a cove to the right. Blue water, distant headlands and peaceful pine trees. A broad walkable empty plank wharf stretches all across the foreground.
```
