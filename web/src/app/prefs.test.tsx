import { $, $$, at, click, domForThisFile, mount, stub, text } from '../test/harness.tsx'
import { beforeEach, describe, expect, test } from 'bun:test'
import { homePath, switchPath } from './paths.ts'
import { defaultPrefs, prefsKey, readPrefs, writePrefs } from './prefs.ts'

domForThisFile()
beforeEach(() => localStorage.clear())

const blocked = {
  getItem: () => {
    throw new DOMException('blocked', 'SecurityError')
  },
  setItem: () => {
    throw new DOMException('blocked', 'SecurityError')
  },
}

describe('preferences', () => {
  test('nothing stored gives the defaults', () => {
    expect(readPrefs()).toEqual({ start: 'overview' })
    expect(defaultPrefs.start).toBe('overview')
  })

  test('a choice is kept under one versioned key', () => {
    expect(writePrefs({ start: 'history' })).toBe(true)
    expect(JSON.parse(localStorage.getItem(prefsKey)!)).toEqual({ v: 1, start: 'history' })
    expect(readPrefs()).toEqual({ start: 'history' })
  })

  test('garbage, another version or an unknown page reads as the defaults', () => {
    for (const raw of ['{', 'null', '"tasks"', '[]', '{"start":"tasks"}', '{"v":2,"start":"tasks"}', '{"v":1,"start":"members"}', '{"v":1,"start":7}']) {
      localStorage.setItem(prefsKey, raw)
      expect(readPrefs()).toEqual(defaultPrefs)
    }
  })

  test('blocked storage never throws', () => {
    expect(readPrefs(blocked)).toEqual(defaultPrefs)
    expect(writePrefs({ start: 'tasks' }, blocked)).toBe(false)
  })
})

describe('the start page', () => {
  test('a project opens on the chosen page; one the sidebar does not offer gives the Overview', () => {
    expect(homePath([{ id: 4 }], 'tasks')).toBe('/projects/4/tasks')
    expect(homePath([{ id: 4 }], 'nope')).toBe('/projects/4')
    expect(homePath([{ id: 4 }], 'overview')).toBe('/projects/4')
    expect(switchPath('/account', 5, 'servers')).toBe('/projects/5/servers')
    expect(switchPath('/account', 5, 'nope')).toBe('/projects/5')
    // A section in the address wins over the preference.
    expect(switchPath('/projects/1/history', 5, 'servers')).toBe('/projects/5/history')
    expect(switchPath('/projects/1', 5, 'servers')).toBe('/projects/5')
  })

  test('/ goes to the chosen page', async () => {
    writePrefs({ start: 'history' })
    await mount('/', stub({}))
    expect(at.path).toBe('/projects/1/history')
    expect($('.brand')?.getAttribute('href')).toBe('/projects/1/history')
  })

  test('a deep link wins over the preference', async () => {
    writePrefs({ start: 'history' })
    await mount('/projects/1/tasks', stub({}))
    expect(at.path).toBe('/projects/1/tasks')
    await mount('/projects/1', stub({}))
    expect(at.path).toBe('/projects/1')
  })

  test('a stored page that is not offered opens the Overview', async () => {
    localStorage.setItem(prefsKey, '{"v":1,"start":"settings"}')
    await mount('/', stub({}))
    expect(at.path).toBe('/projects/1')
  })
})

describe('the Preferences section of the Account page', () => {
  test('is a labelled radio group the keyboard reaches, saved on change', async () => {
    await mount('/account', stub({}), 'viewer')
    const box = $('fieldset.prefs')!
    expect(text(box.querySelector('legend'))).toBe('Start page')
    expect(text($('#acc-prefs'))).toBe('Preferences')
    expect(text($('.prefs-note'))).toBe('These choices are kept in this browser and affect only you.')
    const radios = $$('fieldset.prefs input[type="radio"]') as HTMLInputElement[]
    expect(radios.map((r) => text(r.closest('label')))).toEqual(['Overview', 'Tasks', 'Servers', 'History'])
    expect(new Set(radios.map((r) => r.name)).size).toBe(1)
    expect(radios.every((r) => !r.disabled && r.tabIndex !== -1)).toBe(true)
    expect(radios.find((r) => r.checked)?.value).toBe('overview')

    radios[2].focus()
    expect(document.activeElement).toBe(radios[2])
    // Space or an arrow key on a focused radio clicks it.
    await click(radios[2])
    expect(readPrefs()).toEqual({ start: 'servers' })
    expect(radios[2].checked).toBe(true)
    const status = $('.prefs-status')!
    expect(status.getAttribute('role')).toBe('status')
    expect(text(status)).toBe('Saved. Projects now open on Servers.')
  })

  test('the project Settings page gets no preference', async () => {
    await mount('/projects/1/settings', stub({}))
    expect($('fieldset.prefs')).toBeNull()
  })
})
