// Small words and helpers the panels share, apart from React.

/** copyText puts text on the clipboard where the browser allows it. */
export function copyText(t: string): Promise<boolean> {
  try {
    return navigator.clipboard.writeText(t).then(
      () => true,
      () => false,
    )
  } catch {
    return Promise.resolve(false)
  }
}

/** listWords joins names as a sentence does: "a, b and c". */
export function listWords(a: string[]): string {
  if (a.length <= 1) return a.join('')
  return `${a.slice(0, -1).join(', ')} and ${a[a.length - 1]}`
}

export const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

/** lc1 lowers the first letter, to put a phrase inside a sentence. */
export const lc1 = (s: string) => s.charAt(0).toLowerCase() + s.slice(1)
