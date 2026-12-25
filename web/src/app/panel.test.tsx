// The one anatomy of every side panel: head,
// what needs you, the action bar, the folded groups with Expand all, the
// label-and-value pairs and the long value with its copy button.

import { beforeEach, describe, expect, test } from 'bun:test'
import { $, $$, click, domForThisFile, mountNode, text } from '../test/harness.tsx'
import { LongValue, Pair, Pairs, Panel, type GroupSpec } from './panel.tsx'

domForThisFile()

beforeEach(() => localStorage.clear())

const groups = (explain = ''): GroupSpec[] => [
  { id: 'test', title: 'Last test', summary: 'Login passed, Today, 09:41', open: explain === 'test', body: <p>checks</p> },
  { id: 'key', title: 'Host key', summary: 'Confirmed ed25519 key', open: explain === 'key', body: <p>key</p> },
  { id: 'conn', title: 'Connection', summary: 'User deploy at 10.20.1.11, port 22', body: <p>conn</p> },
]

const labelled = () => $$('.pnl .btn').map(text)
const bar = () => $$('.abar > *').map((e) => (e.classList.contains('sep') ? '|' : e.getAttribute('aria-label') ?? text(e)))
const openGroups = () => $$('.fold-btn').filter((b) => b.getAttribute('aria-expanded') === 'true').map((b) => text(b.querySelector('.fold-t')))
const control = () => $('.folds-h .pib')

describe('the head', () => {
  test('shows the name, its status word beside it, and one line under them', async () => {
    await mountNode(<Panel kind="server" name="web-02" status={{ word: 'Key changed', tone: 'negative' }} line="Runs on this server are stopped." groups={[]} />)
    expect(text($('.ph h2'))).toBe('web-02')
    expect(text($('.ph .state.negative'))).toBe('Key changed')
    expect(text($('.ph-line'))).toBe('Runs on this server are stopped.')
  })

  test('a panel with nothing to say shows no word', async () => {
    await mountNode(<Panel kind="task" name="Health check" groups={[]} />)
    expect($('.ph .state')).toBeNull()
  })
})

describe('the action bar', () => {
  const props = {
    kind: 'server',
    name: 'web-01',
    main: { icon: 'run', text: 'Run a task', label: 'Run a task on web-01', onClick: () => {} },
    icons: [
      { icon: 'test', label: 'Test the connection to web-01', onClick: () => {} },
      null,
      { icon: 'history', label: 'Runs on web-01', to: '/runs' },
    ],
    danger: { icon: 'trash', label: 'Remove web-01', onClick: () => {} },
    groups: [],
  } as const

  test('has one labelled button, then icons in order, then the destructive one apart', async () => {
    await mountNode(<Panel {...props} />)
    expect(bar()).toEqual(['Run a task', 'Test the connection to web-01', 'Runs on web-01', '|', 'Remove web-01'])
    expect(labelled()).toEqual(['Run a task'])
    expect($('.abar .pib.danger')?.getAttribute('aria-label')).toBe('Remove web-01')
  })

  test('every icon button has a title and an aria-label naming the row', async () => {
    await mountNode(<Panel {...props} />)
    for (const b of $$('.pib')) {
      expect(b.getAttribute('title')).toBeTruthy()
      expect(b.getAttribute('aria-label')).toBe(b.getAttribute('title'))
    }
  })

  test('when something needs the person, its fix is the one labelled button and the main action becomes the first icon', async () => {
    await mountNode(
      <Panel
        {...props}
        main={{ ...props.main, off: 'Run a task on web-01: stopped until its host key is settled' }}
        needs={{ tone: 'negative', text: 'web-01 sent a different host key.', action: { icon: 'key', text: 'Review the new key', label: 'Review the new key of web-01', to: '/k' } }}
      />,
    )
    expect(labelled()).toEqual(['Review the new key'])
    expect($('.needs.negative .btn')).not.toBeNull()
    expect(bar()[0]).toBe('Run a task on web-01: stopped until its host key is settled')
    const first = $('.abar .pib')!
    expect(first.getAttribute('aria-disabled')).toBe('true')
    expect(first.getAttribute('title')).toBe('Run a task on web-01: stopped until its host key is settled')
  })

  test('a block for someone who cannot act has no button', async () => {
    await mountNode(<Panel kind="server" name="web-01" needs={{ tone: 'warning', text: 'A project admin confirms it.' }} groups={[]} />)
    expect(text($('.needs.warning'))).toBe('A project admin confirms it.')
    expect($('.needs .btn')).toBeNull()
  })
})

describe('the folded groups', () => {
  test('each group is one line, its heading and a summary, closed but for the one that explains the state', async () => {
    await mountNode(<Panel kind="server" name="web-02" groups={groups('key')} />)
    expect($$('.fold-btn .fold-t').map(text)).toEqual(['Last test', 'Host key', 'Connection'])
    expect($$('.fold-btn .fold-s').map(text)).toEqual(['Login passed, Today, 09:41', 'Confirmed ed25519 key', 'User deploy at 10.20.1.11, port 22'])
    expect(openGroups()).toEqual(['Host key'])
    expect(text($('.folds-h h3'))).toBe('Details1 of 3 open')
    const b = $$('.fold-btn')[1]
    expect($(`#${b.getAttribute('aria-controls')}`)?.hidden).toBe(false)
    expect($(`#${$$('.fold-btn')[0].getAttribute('aria-controls')}`)?.hidden).toBe(true)
  })

  test('a click opens a group and another closes it', async () => {
    await mountNode(<Panel kind="server" name="web-01" groups={groups()} />)
    await click($$('.fold-btn')[2])
    expect(openGroups()).toEqual(['Connection'])
    await click($$('.fold-btn')[2])
    expect(openGroups()).toEqual([])
  })

  test('Expand all opens every group and is remembered for that kind of panel', async () => {
    await mountNode(<Panel kind="server" name="web-01" groups={groups()} />)
    expect(control()?.getAttribute('aria-label')).toBe('Expand all groups of web-01')
    await click(control())
    expect(openGroups()).toEqual(['Last test', 'Host key', 'Connection'])
    expect(control()?.getAttribute('aria-label')).toBe('Collapse all groups of web-01')
    expect(localStorage.getItem('mangest.unfold.server')).toBe('all')

    await mountNode(<Panel kind="server" name="db-01" groups={groups()} />)
    expect(openGroups()).toEqual(['Last test', 'Host key', 'Connection'])
    await mountNode(<Panel kind="task" name="Health check" groups={groups()} />)
    expect(openGroups()).toEqual([])
  })

  test('Collapse all closes the explaining group too and forgets the choice', async () => {
    localStorage.setItem('mangest.unfold.server', 'all')
    await mountNode(<Panel kind="server" name="web-02" groups={groups('key')} />)
    await click(control())
    expect(openGroups()).toEqual([])
    expect(control()?.getAttribute('aria-label')).toBe('Expand all groups of web-02')
    expect(localStorage.getItem('mangest.unfold.server')).toBeNull()
    await mountNode(<Panel kind="server" name="web-02" groups={groups('key')} />)
    expect(openGroups()).toEqual(['Host key'])
  })

  test('a group opened by hand is not remembered', async () => {
    await mountNode(<Panel kind="server" name="web-01" groups={groups()} />)
    await click($$('.fold-btn')[0])
    await mountNode(<Panel kind="server" name="web-01" groups={groups()} />)
    expect(openGroups()).toEqual([])
  })

  test('the group buttons and the control are real buttons', async () => {
    await mountNode(<Panel kind="server" name="web-01" groups={groups()} />)
    for (const b of [...$$('.fold-btn'), control()!]) expect(b.tagName).toBe('BUTTON')
  })

  test('a panel with one group has no Expand all', async () => {
    await mountNode(<Panel kind="standard-cell" name="web-01" groups={groups().slice(0, 1)} />)
    expect(control()).toBeNull()
  })

  test("a group's own action sits at the right of its row", async () => {
    const g = groups()
    g[1].act = { icon: 'key', label: 'See the host key web-01 sends now', to: '/k' }
    await mountNode(<Panel kind="server" name="web-01" groups={g} />)
    expect($$('.fold')[1].querySelector('.fold-h > .pib')?.getAttribute('aria-label')).toBe('See the host key web-01 sends now')
  })
})

describe('pairs and long values', () => {
  test('label above value; a long value has its copy button on the label line', async () => {
    await mountNode(
      <Pairs>
        <Pair label="Environment">Production</Pair>
        <LongValue label="Fingerprint" value="SHA256:5kuoXmz/Fb2Rg" copy="Copy the fingerprint of web-01" />
      </Pairs>,
    )
    expect($$('dl.st dt').map(text)).toEqual(['Environment', 'Fingerprint'])
    expect(text($('dl.st dd'))).toBe('Production')
    const copy = $('dl.st .long dt .pib')!
    expect(copy.getAttribute('aria-label')).toBe('Copy the fingerprint of web-01')
    expect(text($('dl.st .long code.lv'))).toBe('SHA256:5kuoXmz/Fb2Rg')
  })
})
