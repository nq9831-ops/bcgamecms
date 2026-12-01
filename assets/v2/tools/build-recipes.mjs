import { readFile, writeFile } from 'node:fs/promises'
const seeds = JSON.parse(await readFile('assets/v2/manifests/game-seeds.json','utf8'))
const style = JSON.parse(await readFile('assets/v2/brand/style-bible.json','utf8'))
const games = seeds.map(seed => ({
  gameId: seed.gameId,
  category: seed.category,
  motif: seed.motif,
  palette: seed.palette,
  iconPrompt: `Create a premium square game icon for ${seed.name}. ${seed.motif}. ${seed.category === 'table' ? style.tableArt : seed.category === 'slot' ? style.slotArt : style.crashLotteryArt}. One readable central silhouette, strong contrast, dimensional materials, 12 percent safe margin. No text, no letters, no logo, no watermark.`,
  coverPrompt: `Create a 16:9 game cover for ${seed.name}. ${seed.motif}. ${seed.category === 'table' ? style.tableArt : seed.category === 'slot' ? style.slotArt : style.crashLotteryArt}. ${style.lighting}. Composition: ${style.composition}. Palette: ${seed.palette.join(', ')}. No baked headline, amount, CTA, logo or watermark.`,
  heroPrompt: `Create a 1920x1080 cinematic hero for ${seed.name}. ${seed.motif}. ${seed.category === 'table' ? style.tableArt : seed.category === 'slot' ? style.slotArt : style.crashLotteryArt}. ${style.lighting}. Keep the left 40 percent visually quiet for a separate text layer. No text, logo or watermark.`,
  modelBrief: seed.models,
  motionPrompt: `Create a restrained 3.5 second seamless result animation for ${seed.name}. Motion beats: ${seed.motion}. Mechanical state changes only, no flashing, no fake win celebration. End on a pose matching the first frame.`,
  videoPrompt: `Create a 5 second muted cinematic demo loop for ${seed.name}. ${seed.motif}. Motion beats: ${seed.motion}. ${style.lighting}. No people, no fake live footage, no text, no logo, no watermark.`,
  audioPalette: seed.audio
}))
await writeFile('assets/v2/manifests/recipes.json', JSON.stringify({schemaVersion:'2.0.0',style:style.styleId,games},null,2))
console.log(`recipes=${games.length}`)
