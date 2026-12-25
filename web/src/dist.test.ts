// The built page asks no other host for anything. This reads every file
// `bun run build` wrote to web/dist and finds each http:// and https://
// address in it. Each one allowed is named below with why the page never
// fetches it; any other fails the test.
import { describe, expect, test } from 'bun:test'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'

const dist = join(import.meta.dir, '..', 'dist')

const allowed: Record<string, string> = {
  // The license the sidebar names: a link a person may follow. The page
  // loads nothing from it.
  'https://www.gnu.org/licenses/agpl-3.0.html': 'the license link in the sidebar',
  // XML namespace names: React and the inline icons name them to build
  // SVG and MathML elements. They are identifiers, not addresses to load.
  'http://www.w3.org/2000/svg': 'SVG namespace',
  'http://www.w3.org/1999/xlink': 'XLink namespace',
  'http://www.w3.org/1998/Math/MathML': 'MathML namespace',
  'http://www.w3.org/XML/1998/namespace': 'XML namespace',
  // React writes this into the text of an error thrown by its minified
  // build, for a developer to look the code up.
  'https://react.dev/errors/': "React's error text",
  // React Router writes this into the text of an error it throws when it
  // is used the wrong way.
  'https://reactrouter.com/en/main/routers/picking-a-router': "React Router's error text",
  // React Router's base for parsing a path into a URL when there is no
  // window, as on a server. In the browser it uses the page's own origin.
  'http://localhost': "React Router's base without a window",
}

function files(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    return statSync(p).isDirectory() ? files(p) : [p]
  })
}

function built(): string[] {
  if (!existsSync(join(dist, 'index.html'))) {
    throw new Error('web/dist has no index.html. Run `bun run build` (or scripts/build.sh) first.')
  }
  return files(dist)
}

describe('the built page', () => {
  test('names no host beyond the allowed ones', () => {
    const found = new Map<string, string[]>()
    for (const f of built()) {
      const text = readFileSync(f, 'latin1')
      for (const m of text.matchAll(/https?:\/\/[^\s"'`()<>\\]*/g)) {
        const address = m[0].replace(/[.,;:]+$/, '')
        if (!(address in allowed)) found.set(address, [...(found.get(address) ?? []), f.slice(dist.length + 1)])
      }
    }
    expect(Object.fromEntries(found)).toEqual({})
  })

  test('links its scripts, styles and icon by path on mangest itself', () => {
    const html = readFileSync(join(dist, 'index.html'), 'utf8')
    const refs = [...html.matchAll(/\s(?:src|href)="([^"]*)"/g)].map((m) => m[1])
    expect(refs.length).toBeGreaterThanOrEqual(3)
    for (const ref of refs) {
      expect(ref).toMatch(/^\/(?!\/)/)
    }
    expect(html).not.toMatch(/rel="(preconnect|dns-prefetch|prefetch)"/)
  })

  test('loads no font and no file from another host in its styles', () => {
    for (const f of built().filter((f) => f.endsWith('.css'))) {
      const css = readFileSync(f, 'utf8')
      expect(css).not.toContain('@font-face')
      expect(css).not.toContain('@import')
      for (const m of css.matchAll(/url\(\s*['"]?([^'")]*)/g)) {
        expect(m[1]).toMatch(/^(\/(?!\/)|data:|#)/)
      }
    }
  })
})
