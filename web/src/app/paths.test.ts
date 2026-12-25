import { describe, expect, test } from 'bun:test'
import { homePath, parseId, placeOf, projectPath, switchPath } from './paths.ts'

describe('addresses', () => {
  test('a project opens on its Overview, at its own address', () => {
    expect(projectPath(3)).toBe('/projects/3')
    expect(projectPath(3, 'servers')).toBe('/projects/3/servers')
    expect(homePath([{ id: 4 }, { id: 7 }])).toBe('/projects/4')
    expect(homePath([])).toBeNull()
  })

  test('the project and the section are read from the address', () => {
    expect(placeOf('/projects/2/servers')).toEqual({ projectId: 2, section: { key: 'servers', title: 'Servers' } })
    expect(placeOf('/projects/2/servers/9')).toEqual({ projectId: 2, section: { key: 'servers', title: 'Servers' } })
    expect(placeOf('/projects/2')).toEqual({ projectId: 2, section: { key: 'overview', title: 'Overview' } })
    expect(placeOf('/projects/2/')).toEqual({ projectId: 2, section: { key: 'overview', title: 'Overview' } })
    // The Overview has no address of its own below the project.
    expect(placeOf('/projects/2/overview')).toEqual({ projectId: 2, section: null })
    expect(placeOf('/projects/2/nope')).toEqual({ projectId: 2, section: null })
    expect(placeOf('/projects/x/servers').projectId).toBeNull()
    expect(placeOf('/projects/new')).toEqual({ projectId: null, section: null })
    expect(placeOf('/')).toEqual({ projectId: null, section: null })
  })

  test('switching keeps the section and drops the rest', () => {
    expect(switchPath('/projects/1/history', 2)).toBe('/projects/2/history')
    expect(switchPath('/projects/1/servers/9', 2)).toBe('/projects/2/servers')
    expect(switchPath('/projects/1', 2)).toBe('/projects/2')
    expect(switchPath('/projects/1/nope', 2)).toBe('/projects/2')
    expect(switchPath('/', 5)).toBe('/projects/5')
  })

  test('only whole numbers from 1 are ids', () => {
    expect(parseId('1')).toBe(1)
    expect(parseId('42')).toBe(42)
    for (const s of ['0', '01', '-1', '1.5', '1e3', ' 1', '', '99999999999999999', undefined]) {
      expect(parseId(s)).toBeNull()
    }
  })
})
