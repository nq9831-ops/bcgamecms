import { mkdir, writeFile } from 'node:fs/promises'
import path from 'node:path'

const sampleRate = 48000

function wav(samples) {
  const buffer = Buffer.alloc(44 + samples.length * 2)
  buffer.write('RIFF', 0)
  buffer.writeUInt32LE(36 + samples.length * 2, 4)
  buffer.write('WAVE', 8)
  buffer.write('fmt ', 12)
  buffer.writeUInt32LE(16, 16)
  buffer.writeUInt16LE(1, 20)
  buffer.writeUInt16LE(1, 22)
  buffer.writeUInt32LE(sampleRate, 24)
  buffer.writeUInt32LE(sampleRate * 2, 28)
  buffer.writeUInt16LE(2, 32)
  buffer.writeUInt16LE(16, 34)
  buffer.write('data', 36)
  buffer.writeUInt32LE(samples.length * 2, 40)
  for (let i = 0; i < samples.length; i++) {
    buffer.writeInt16LE(Math.max(-32767, Math.min(32767, Math.round(samples[i] * 32767))), 44 + i * 2)
  }
  return buffer
}

function envelope(length, attack = 0.005, release = 0.08) {
  return (i) => {
    const t = i / sampleRate
    const attackGain = Math.min(1, t / attack)
    const releaseGain = Math.min(1, (length - t) / release)
    return Math.max(0, attackGain * releaseGain)
  }
}

function tone(frequency, seconds, decay = 6) {
  const length = Math.floor(seconds * sampleRate)
  const gain = envelope(seconds)
  return Float32Array.from({ length }, (_, i) => {
    const t = i / sampleRate
    return Math.sin(2 * Math.PI * frequency * t) * Math.exp(-decay * t) * gain(i) * 0.7
  })
}

function noise(seconds, decay = 10) {
  const length = Math.floor(seconds * sampleRate)
  const gain = envelope(seconds, 0.001, 0.04)
  return Float32Array.from({ length }, (_, i) => (Math.random() * 2 - 1) * Math.exp(-decay * i / sampleRate) * gain(i) * 0.5)
}

function mix(...layers) {
  const length = Math.max(...layers.map((layer) => layer.length))
  const output = new Float32Array(length)
  for (const layer of layers) {
    for (let i = 0; i < layer.length; i++) output[i] += layer[i]
  }
  return output
}

const args = process.argv.slice(2)
const value = (flag) => args[args.indexOf(flag) + 1]
const type = value('--type')
const out = value('--out')
if (!type || !out) throw new Error('usage: --type <chip|card|dice|button|ambient> --out <file.wav>')

let samples
switch (type) {
  case 'chip':
    samples = mix(tone(1200, 0.12, 28), tone(2400, 0.08, 40), noise(0.05, 60))
    break
  case 'card':
    samples = mix(noise(0.18, 18), tone(180, 0.1, 25))
    break
  case 'dice':
    samples = mix(noise(0.32, 12), tone(90, 0.18, 18), tone(140, 0.12, 22))
    break
  case 'button':
    samples = mix(tone(880, 0.07, 45), tone(1320, 0.05, 55))
    break
  case 'ambient': {
    const seconds = 12
    const length = sampleRate * seconds
    samples = Float32Array.from({ length }, (_, i) => {
      const t = i / sampleRate
      const fade = Math.min(1, t / 0.5, (seconds - t) / 0.5)
      return (Math.sin(2 * Math.PI * 110 * t) * 0.08 + Math.sin(2 * Math.PI * 164.81 * t) * 0.04) * fade
    })
    break
  }
  default:
    throw new Error(`unknown type: ${type}`)
}

await mkdir(path.dirname(out), { recursive: true })
await writeFile(out, wav(samples))
console.log(out)
