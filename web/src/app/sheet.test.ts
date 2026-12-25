import { describe, expect, test } from 'bun:test'
import { followsLink, onEscape } from './sheet.ts'

function key(k: string): Event {
  return Object.assign(new Event('keydown'), { key: k })
}

describe('the phone menu sheet', () => {
  test('closes on Escape, and only on Escape', () => {
    const doc = new EventTarget()
    let closed = 0
    onEscape(doc, () => closed++)
    doc.dispatchEvent(key('Enter'))
    doc.dispatchEvent(key('a'))
    expect(closed).toBe(0)
    doc.dispatchEvent(key('Escape'))
    expect(closed).toBe(1)
  })

  test('stops listening once it is closed', () => {
    const doc = new EventTarget()
    let closed = 0
    const stop = onEscape(doc, () => closed++)
    stop()
    doc.dispatchEvent(key('Escape'))
    expect(closed).toBe(0)
  })

  test('closes on a click that follows a link, even to the page on screen', () => {
    // A click lands on the link, or on the icon or text inside it.
    const link = { closest: (s: string) => (s === 'a[href]' ? link : null) }
    const icon = { closest: (s: string) => (s === 'a[href]' ? link : null) }
    expect(followsLink(link as unknown as EventTarget)).toBe(true)
    expect(followsLink(icon as unknown as EventTarget)).toBe(true)
  })

  test('stays open on a click between the links', () => {
    const group = { closest: () => null }
    expect(followsLink(group as unknown as EventTarget)).toBe(false)
    expect(followsLink(null)).toBe(false)
    expect(followsLink(new EventTarget())).toBe(false)
  })
})
