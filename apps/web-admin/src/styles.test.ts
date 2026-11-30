/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const styles = readFileSync('src/styles.css', 'utf8')

describe('Admin 动效偏好', () => {
  it('prefers-reduced-motion 下关闭旋转和过渡动效', () => {
    expect(styles).toMatch(/@media\s*\(prefers-reduced-motion:\s*reduce\)/)
    expect(styles).toMatch(/animation-duration:\s*0?\.01ms\s*!important/)
    expect(styles).toMatch(/transition-duration:\s*0?\.01ms\s*!important/)
  })
})
