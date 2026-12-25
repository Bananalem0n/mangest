// Icons. They inherit the text colour.

import type { SectionKey } from './paths.ts'

export function BrandMark() {
  return (
    <svg width="22" height="22" viewBox="0 0 22 22" aria-hidden="true">
      <rect x="1" y="1" width="8" height="8" rx="2" fill="#5fd0a3" />
      <rect x="13" y="1" width="8" height="8" rx="2" fill="#6a6f76" />
      <rect x="1" y="13" width="8" height="8" rx="2" fill="#6a6f76" />
      <rect x="13.5" y="13.5" width="7" height="7" rx="1.5" fill="none" stroke="#969a9f" strokeDasharray="2 2" />
    </svg>
  )
}

export function MenuIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 20 20" aria-hidden="true">
      <path d="M3 5h14M3 10h14M3 15h14" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  )
}

export function Chevron() {
  return (
    <svg width="10" height="10" viewBox="0 0 10 10" aria-hidden="true">
      <path d="M2 3.5l3 3 3-3" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

const stroke = { fill: 'none', stroke: 'currentColor', strokeWidth: 1.5 } as const

export type ActionName =
  | 'test'
  | 'history'
  | 'edit'
  | 'file'
  | 'plus'
  | 'sync'
  | 'stop'
  | 'run'
  | 'trash'
  | 'download'
  | 'copy'
  | 'archive'
  | 'person'
  | 'lock'
  | 'pause'
  | 'send'
  | 'check'
  | 'undo'
  | 'key'
  | 'tag'
  | 'chev'
  | 'expand'
  | 'collapse'
  | 'clock'
  | 'star'
  | 'up'
  | 'down'

/** The icons of the icon buttons, 16 px. */
export function ActionIcon({ name }: { name: ActionName }) {
  return (
    <svg
      width="16"
      height="16"
      viewBox="0 0 16 16"
      aria-hidden="true"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.4"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {name === 'test' && <path d="M1.6 8.6h2.9l1.7-4.6 3 8.2 1.7-3.6h3.5" />}
      {name === 'run' && <path d="M5.2 3.4v9.2L12.6 8z" fill="currentColor" stroke="none" />}
      {name === 'history' && (
        <>
          <circle cx="8" cy="8" r="5.6" />
          <path d="M8 4.9v3.3l2.2 1.4" />
        </>
      )}
      {name === 'edit' && <path d="M3 13l.7-2.9 6.8-6.8 2.2 2.2-6.8 6.8z" />}
      {name === 'file' && (
        <>
          <path d="M4 1.9h5l3 3v9.2H4z" />
          <path d="M9 1.9v3h3" />
        </>
      )}
      {name === 'plus' && <path d="M8 3.2v9.6M3.2 8h9.6" />}
      {name === 'sync' && (
        <>
          <path d="M12.9 8.4a5 5 0 0 1-9.1 2.4M3.1 7.6a5 5 0 0 1 9.1-2.4" />
          <path d="M12.4 2.6v2.7H9.7M3.6 13.4v-2.7h2.7" />
        </>
      )}
      {name === 'stop' && <path d="M4.6 4.6l6.8 6.8M11.4 4.6l-6.8 6.8" />}
      {name === 'trash' && <path d="M2.8 4.4h10.4M6.2 4.4V2.8h3.6v1.6M4.2 4.4l.6 8.8h6.4l.6-8.8M6.8 6.8v4M9.2 6.8v4" />}
      {name === 'download' && <path d="M8 2.6v7.6M4.8 7.2L8 10.4l3.2-3.2M3 13.2h10" />}
      {name === 'copy' && (
        <>
          <rect x="5.4" y="5.4" width="7.6" height="7.6" rx="1.4" />
          <path d="M10.6 5.4V3.6A1 1 0 0 0 9.6 2.6H3.6a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h1.8" />
        </>
      )}
      {name === 'archive' && <path d="M2.4 3h11.2v3H2.4zM3.4 6v7h9.2V6M6.4 8.6h3.2" />}
      {name === 'person' && <path d="M6.4 7.2a2.4 2.4 0 1 0 0-4.8 2.4 2.4 0 0 0 0 4.8zM1.8 13.4c.5-2.4 2.3-3.6 4.6-3.6s4 1.2 4.6 3.6M12.4 5.4v4M10.4 7.4h4" />}
      {name === 'lock' && <path d="M4 7.2h8v6H4zM5.6 7.2V5.4a2.4 2.4 0 0 1 4.8 0v1.8" />}
      {name === 'pause' && <path d="M5.6 3.6v8.8M10.4 3.6v8.8" />}
      {name === 'send' && <path d="M2.4 7.6l11.2-5-4.4 11-2-4.6zM7.2 9l6.4-6.4" />}
      {name === 'check' && <path d="M3.2 8.4l3 3 6.6-6.8" />}
      {name === 'undo' && <path d="M5.6 3.4L2.8 6.2 5.6 9M2.8 6.2h6.4a3.6 3.6 0 0 1 0 7.2H6.4" />}
      {name === 'key' && (
        <>
          <circle cx="5" cy="10.6" r="2.7" />
          <path d="M7 8.6l6.2-6.2M11.2 4.6l1.6 1.6M9.6 6.2l1.2 1.2" />
        </>
      )}
      {name === 'tag' && (
        <>
          <path d="M2.6 2.6h5.2l5.6 5.6-5.2 5.2-5.6-5.6z" />
          <circle cx="5.4" cy="5.4" r=".9" fill="currentColor" stroke="none" />
        </>
      )}
      {name === 'chev' && <path d="M6 4l4 4-4 4" />}
      {name === 'expand' && <path d="M4.8 6L8 2.8 11.2 6M4.8 10L8 13.2 11.2 10" />}
      {name === 'collapse' && <path d="M4.8 2.8L8 6l3.2-3.2M4.8 13.2L8 10l3.2 3.2" />}
      {name === 'clock' && (
        <>
          <circle cx="8" cy="8" r="5.6" />
          <path d="M8 4.9v3.3l2.2 1.4" />
        </>
      )}
      {name === 'star' && <path d="M8 2.2l1.8 3.7 4 .6-2.9 2.8.7 4L8 11.4l-3.6 1.9.7-4-2.9-2.8 4-.6z" />}
      {name === 'up' && <path d="M4.8 9.6L8 6.4l3.2 3.2" />}
      {name === 'down' && <path d="M4.8 6.4L8 9.6l3.2-3.2" />}
    </svg>
  )
}

export function Tick() {
  return (
    <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true">
      <path d="M3 7.4l2.6 2.6L11 4.6" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

export function SectionIcon({ section }: { section: SectionKey }) {
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
      {section === 'overview' && (
        <>
          {/* A page with a short list: what needs a person today. */}
          <rect x="2.5" y="2" width="11" height="12" rx="1.5" {...stroke} />
          <path d="M5 5.5h6M5 8h6M5 10.5h3.5" {...stroke} strokeLinecap="round" />
        </>
      )}
      {section === 'tasks' && <path d="M4.5 3.2v9.6L12.5 8z" {...stroke} strokeLinejoin="round" />}
      {section === 'standards' && (
        <>
          {/* A ruler-straight line with a tick: the level servers should meet. */}
          <path d="M2 12.5h12" {...stroke} strokeLinecap="round" />
          <path d="M4.5 7.2l2.3 2.3 4.7-5" {...stroke} strokeLinecap="round" strokeLinejoin="round" />
        </>
      )}
      {section === 'history' && (
        <>
          <circle cx="8" cy="8" r="6" {...stroke} />
          <path d="M8 4.5V8l2.5 1.5" {...stroke} strokeLinecap="round" />
        </>
      )}
      {section === 'servers' && (
        <>
          <rect x="2" y="2.5" width="12" height="4.5" rx="1.2" {...stroke} />
          <rect x="2" y="9" width="12" height="4.5" rx="1.2" {...stroke} />
          <circle cx="5" cy="4.75" r=".9" fill="currentColor" />
          <circle cx="5" cy="11.25" r=".9" fill="currentColor" />
        </>
      )}
      {section === 'repositories' && (
        <>
          <circle cx="4.5" cy="3.5" r="1.7" {...stroke} />
          <circle cx="4.5" cy="12.5" r="1.7" {...stroke} />
          <circle cx="11.5" cy="6" r="1.7" {...stroke} />
          <path d="M4.5 5.2v5.6M11.5 7.7c0 2.3-3 2.3-6.2 3.6" {...stroke} />
        </>
      )}
      {section === 'approvals' && (
        <>
          {/* Two ticks. */}
          <path d="M2.5 8.4l2.6 2.6 4.4-5.6" {...stroke} strokeLinecap="round" strokeLinejoin="round" />
          <path d="M8.6 11l4.9-5.6" {...stroke} strokeLinecap="round" />
        </>
      )}
      {section === 'credentials' && (
        <>
          <circle cx="5.5" cy="8" r="2.7" {...stroke} />
          <path d="M8.2 8h5.8M11.8 8v2.2M13.8 8v1.6" {...stroke} strokeLinecap="round" />
        </>
      )}
      {section === 'members' && (
        <>
          <circle cx="6" cy="5.5" r="2.4" {...stroke} />
          <path
            d="M1.8 13.2c.5-2.3 2.1-3.5 4.2-3.5s3.7 1.2 4.2 3.5M10.6 3.4a2.3 2.3 0 0 1 0 4.3M12.3 10c1.1.5 1.8 1.6 2.1 3.2"
            {...stroke}
            strokeLinecap="round"
          />
        </>
      )}
      {section === 'settings' && (
        <>
          <circle cx="8" cy="8" r="2.3" {...stroke} />
          <path
            d="M8 2.2v1.5M8 12.3v1.5M2.2 8h1.5M12.3 8h1.5M3.9 3.9l1.1 1.1M11 11l1.1 1.1M12.1 3.9L11 5M5 11l-1.1 1.1"
            {...stroke}
            strokeLinecap="round"
          />
        </>
      )}
    </svg>
  )
}
