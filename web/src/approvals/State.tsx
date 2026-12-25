

export function State({ word, tone }: { word: string; tone: string }) {
  return (
    <span className={`state ${tone}`}>
      <i className="dot" aria-hidden="true" />
      {word}
    </span>
  )
}
