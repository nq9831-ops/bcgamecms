import { readFile, writeFile } from 'node:fs/promises'

const seeds = JSON.parse(await readFile('assets/manifests/game-seeds.json', 'utf8'))
const style = JSON.parse(await readFile('assets/brand/style-bible.json', 'utf8'))

const games = seeds.map((seed) => ({
  gameId: seed.gameId,
  visualMotif: seed.motif,
  palette: seed.palette,
  coverPrompt: `Create a premium mobile game cover for ${seed.gameId}. Subject: ${seed.motif}. Style: ${style.gameArt}. Lighting: ${style.lighting}. Composition: ${style.composition}. Palette: ${seed.palette.join(', ')}. No text, no logos, no watermark, no baked CTA.`,
  heroPrompt: `Create a widescreen cinematic hero illustration for ${seed.gameId}. Subject: ${seed.motif}. Keep the left 45 percent visually quiet for a separate text layer. Style: ${style.gameArt}. Lighting: ${style.lighting}. Palette: ${seed.palette.join(', ')}. No text, no logos, no watermark.`,
  iconPrompt: `Create a square app icon for ${seed.gameId}. One instantly readable central silhouette based on ${seed.motif}. Bold simplified shapes, strong contrast, subtle dimensional light, safe margin 12 percent. No text, no letters, no watermark.`,
  motionPrompt: `Animate a 3.5 second seamless loop for ${seed.gameId}. Motion beats: ${seed.motion}. Use restrained mechanical motion, no flashing, no fake win celebration. End on a pose that matches the first frame.`,
  videoPrompt: `Create a 5 second muted cinematic demo loop for ${seed.gameId}. Subject: ${seed.motif}. Motion beats: ${seed.motion}. Dark premium mobile game aesthetic, controlled glow, no text, no logos, no fake live footage, no people dealing cards.`,
  audioPalette: seed.audio
}))

await writeFile(
  'assets/manifests/recipes.json',
  JSON.stringify({ schemaVersion: '1.0.0', style: style.styleId, games }, null, 2)
)
console.log(`recipes=${games.length}`)
