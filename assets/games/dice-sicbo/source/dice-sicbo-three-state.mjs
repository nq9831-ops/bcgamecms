export const SICBO_THREE_DURATION_MS = 5000

const clamp = (value, min = 0, max = 1) => Math.min(max, Math.max(min, value))
const lerp = (from, to, amount) => from + (to - from) * amount
const easeInOut = (value) => value < 0.5 ? 4 * value ** 3 : 1 - ((-2 * value + 2) ** 3) / 2
const easeOut = (value) => 1 - (1 - value) ** 3

export function getSicboThreeSceneState(timeMs) {
  const time = ((timeMs % SICBO_THREE_DURATION_MS) + SICBO_THREE_DURATION_MS) % SICBO_THREE_DURATION_MS
  const lift = time < 1800 ? 0 : time < 2500 ? easeOut((time - 1800) / 700) : time < 3500 ? 1 : time < 4600 ? 1 - easeInOut((time - 3500) / 1100) : 0
  const visibility = time < 2000 ? 0 : time < 2400 ? easeOut((time - 2000) / 400) : time < 4400 ? 1 : 1 - easeInOut((time - 4400) / 600)
  const shakeEnvelope = time < 250 || time > 1800 ? 0 : Math.sin(((time - 250) / 1550) * Math.PI) ** 1.4
  const cup = {
    position: [Math.sin(time * 0.037) * 0.42 * shakeEnvelope, 0.12 + lift * 3.2, Math.cos(time * 0.029) * 0.16 * shakeEnvelope],
    rotation: [Math.sin(time * 0.026) * 0.05 * shakeEnvelope, Math.sin(time * 0.021) * 0.08 * shakeEnvelope, Math.sin(time * 0.043) * 0.1 * shakeEnvelope],
    lift,
  }
  const fall = clamp((time - 2050) / 650)
  const reset = easeInOut(clamp((time - 4400) / 600))
  const starts = [[-0.45, 0.68, 0], [0, 0.72, 0.08], [0.45, 0.68, -0.04]]
  const finals = [[-1.55, 0.62, 0.42], [0, 0.62, -0.12], [1.55, 0.62, 0.36]]
  const finalRotations = [[0.12, -0.35, 0.08], [-0.08, 0.22, -0.12], [0.16, 0.48, 0.05]]
  const spins = [[2.4, -3.2, 1.8], [-2.8, 2.6, -2.2], [3.1, -2.4, 2.7]]
  const dice = starts.map((start, index) => {
    const position = [
      lerp(start[0], finals[index][0], easeOut(fall)),
      0.62 + (1 - fall) * 2.1 + Math.abs(Math.sin(fall * Math.PI * 3)) * (1 - fall) * 0.72,
      lerp(start[2], finals[index][2], easeOut(fall)),
    ]
    const rotation = finalRotations[index].map((value, axis) => value + (1 - easeOut(fall)) * spins[index][axis] * Math.PI * 2)
    return {
      position: [lerp(position[0], start[0], reset), lerp(position[1], start[1], reset), lerp(position[2], start[2], reset)],
      rotation: [lerp(rotation[0], 0, reset), lerp(rotation[1], 0, reset), lerp(rotation[2], 0, reset)],
      visibility,
    }
  })
  const dolly = Math.sin((time / SICBO_THREE_DURATION_MS) * Math.PI * 2) * 0.18
  return {
    time,
    phase: time < 1800 ? 'shake' : time < 2500 ? 'lift' : time < 3500 ? 'reveal' : time < 4600 ? 'return' : 'settle',
    cup,
    dice,
    camera: { position: [0.2, 7.4 - dolly * 0.35, 10.6 - dolly], target: [0, 0.7, 0] },
  }
}
