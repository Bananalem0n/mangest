// The phone menu sheet (on phones and tablets the sidebar is a
// menu sheet) closes on Escape, and on any link in it.

/** onEscape calls close when Escape is pressed in doc, until the function it returns is called. */
export function onEscape(doc: EventTarget, close: () => void): () => void {
  const onKey = (e: Event) => {
    if ((e as KeyboardEvent).key === 'Escape') close()
  }
  doc.addEventListener('keydown', onKey)
  return () => doc.removeEventListener('keydown', onKey)
}

/**
 * followsLink reports whether a click on target follows a link. Picking the
 * page already on screen changes no address, and must close the sheet too.
 */
export function followsLink(target: EventTarget | null): boolean {
  const el = target as { closest?: (selector: string) => unknown } | null
  return typeof el?.closest === 'function' && el.closest('a[href]') != null
}
