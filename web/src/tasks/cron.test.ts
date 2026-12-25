import { describe, expect, test } from 'bun:test'
import { at } from '../app/time.ts'
import { next, parse } from './cron.ts'

// Printed by the server's own code (internal/schedules, Cron.NextIn, each
// start found after the one before) on 2026-12-12, so the dialog's next three
// starts agree with next_runs. Amsterdam and New York change their clocks;
// Jakarta, Makassar, Jayapura and UTC do not.
const fromServer: [string, string, string, string, string, string][] = [
  ['0 2 * * *', 'Asia/Jakarta', '2026-12-12T04:30:00Z', '2026-12-12T19:00:00Z', '2026-12-13T19:00:00Z', '2026-12-14T19:00:00Z'],
  // 02:30 does not exist in Amsterdam on 28 March 2027: no start that day.
  ['30 2 * * *', 'Europe/Amsterdam', '2027-03-27T00:00:00Z', '2027-03-27T01:30:00Z', '2027-03-29T00:30:00Z', '2027-03-30T00:30:00Z'],
  // 02:30 happens twice in Amsterdam on 25 October 2026: one start.
  ['30 2 * * *', 'Europe/Amsterdam', '2026-10-24T00:00:00Z', '2026-10-24T00:30:00Z', '2026-10-25T01:30:00Z', '2026-10-26T01:30:00Z'],
  ['30 1 * * *', 'America/New_York', '2026-10-31T00:00:00Z', '2026-10-31T05:30:00Z', '2026-11-01T05:30:00Z', '2026-11-02T06:30:00Z'],
  ['0 3 * * 0', 'Europe/Amsterdam', '2026-12-12T04:30:00Z', '2026-12-13T02:00:00Z', '2026-12-20T02:00:00Z', '2026-12-27T02:00:00Z'],
  ['*/20 9-10 1,15 * 1-5', 'Asia/Makassar', '2026-12-12T04:30:00Z', '2026-12-14T01:00:00Z', '2026-12-14T01:20:00Z', '2026-12-14T01:40:00Z'],
  ['0 0 */10 * *', 'UTC', '2026-12-12T04:30:00Z', '2026-12-21T00:00:00Z', '2026-12-31T00:00:00Z', '2027-01-01T00:00:00Z'],
  ['@weekly', 'Asia/Jayapura', '2026-12-12T04:30:00Z', '2026-12-12T15:00:00Z', '2026-12-19T15:00:00Z', '2026-12-26T15:00:00Z'],
  ['0 0 29 2 *', 'UTC', '2026-12-12T04:30:00Z', '2028-02-29T00:00:00Z', '2032-02-29T00:00:00Z', '2036-02-29T00:00:00Z'],
]

describe('the next starts worked out in the page', () => {
  test('agree with the server, with and without daylight saving', () => {
    for (const [expr, zone, from, ...want] of fromServer) {
      const got = next(expr, zone, Date.parse(from), 3).map((t) => new Date(t).toISOString().replace('.000', ''))
      expect({ expr, zone, got }).toEqual({ expr, zone, got: want })
    }
  })

  test('name a bad expression in the page’s words', () => {
    expect(() => parse('61 2 * * *')).toThrow('The minute part takes 0 to 59.')
    expect(() => parse('0 25 * * *')).toThrow('The hour part takes 0 to 23.')
    expect(() => parse('0 2 * *')).toThrow('Write five parts: minute, hour, day of month, month, day of week.')
    expect(() => next('0 0 31 2 *', 'UTC', Date.parse('2026-12-12T04:30:00Z'), 3)).toThrow('This matches no time in the next 5 years.')
  })
})

describe('one time style', () => {
  const now = Date.parse('2026-12-12T04:30:00Z')
  test('is 24-hour, with Today, Tomorrow and the day written out', () => {
    expect(at('2026-12-12T19:00:00Z', 'Asia/Jakarta', { now })).toBe('Tomorrow, 02:00')
    expect(at('2026-12-12T13:00:00Z', 'Asia/Jakarta', { now })).toBe('Today, 20:00')
    expect(at('2026-12-13T19:00:00Z', 'Asia/Jakarta', { now })).toBe('Mon 14 Dec, 02:00')
    expect(at('2026-12-12T00:36:20Z', 'Asia/Jakarta', { now, secs: true })).toBe('Today, 07:36:20')
    expect(at('2025-11-20T08:30:00Z', 'Asia/Jakarta', { now })).toBe('Thu 20 Nov 2025, 15:30')
  })
})
