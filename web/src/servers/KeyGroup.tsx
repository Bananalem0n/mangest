// The Host key group, the same on a server's panel and a repository's.

import { LongValue, Pair, Pairs, Say, StateWord, type Act, type GroupSpec } from '../app/panel.tsx'
import { at } from '../app/time.ts'
import { keyWord, type KnownKey } from './hostkey-words.ts'

/**
 * keyGroup is the Host key group of a server, or of a repository's git host:
 * the state in words, who confirmed it, and the fingerprints with copy.
 */
export function keyGroup({ title, name, key, act, kept }: { title: string; name: string; key: KnownKey & { changedType?: string }; act: Act | null; kept: string | null }): GroupSpec {
  const k = key.state
  const type = keyWord(key.type)
  const fp = key.fingerprint
  const by = key.confirmedBy ? `${key.confirmedBy}${key.confirmedAt ? `, ${at(key.confirmedAt)}` : ''}` : ''
  const base = { id: 'key', title, act, open: k !== 'confirmed' }
  if (k === 'confirmed')
    return {
      ...base,
      summary: `Confirmed ${type} key${by ? `, by ${by}` : ''}`,
      body: (
        <Pairs>
          <Pair label="State" wide>
            Confirmed<span className="faint"> · </span>
            {type}
          </Pair>
          {by && (
            <Pair label="Confirmed by" wide>
              {by}
            </Pair>
          )}
          <LongValue label="Fingerprint" value={fp} copy={`Copy the fingerprint of ${name}`} />
        </Pairs>
      ),
    }
  if (k === 'changed')
    return {
      ...base,
      summary: (
        <>
          <StateWord word="Changed" tone="negative" />: the key sent now is not the confirmed one
        </>
      ),
      body: (
        <Pairs>
          <Pair label="State" wide sub={kept ? 'You kept the old key.' : undefined}>
            <StateWord word="Changed" tone="negative" />
          </Pair>
          <LongValue label="Confirmed key" value={fp} copy={`Copy the confirmed fingerprint of ${name}`} after={`${type}${by ? `, confirmed by ${by}` : ''}`} />
          <LongValue
            label="Sent now"
            value={key.changedFingerprint}
            copy={`Copy the fingerprint ${name} sends now`}
            after={`${keyWord(key.changedType ?? '')}${key.changedAt ? `, first seen ${at(key.changedAt)}` : ''}`}
          />
        </Pairs>
      ),
    }
  if (k === 'seen')
    return {
      ...base,
      summary: (
        <>
          <StateWord word="Seen before, not confirmed" tone="warning" />: an {type} key
        </>
      ),
      body: (
        <Pairs>
          <Pair label="State" wide>
            <StateWord word="Seen before, not confirmed" tone="warning" />
            <span className="faint"> · </span>
            {type}
          </Pair>
          <Pair label="Seen" wide>
            Before keys had to be confirmed
          </Pair>
          <LongValue label="Fingerprint" value={fp} copy={`Copy the fingerprint of ${name}`} />
        </Pairs>
      ),
    }
  return {
    ...base,
    summary: (
      <>
        <StateWord word="Not confirmed" tone="warning" />: mangest has no key for it yet
      </>
    ),
    body: (
      <>
        <Pairs>
          <Pair label="State" wide>
            <StateWord word="Not confirmed" tone="warning" />
          </Pair>
        </Pairs>
        <Say>mangest has no key for {name} yet.</Say>
      </>
    ),
  }
}
