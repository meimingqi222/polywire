import { innerWire, outerWire, wireWidth } from "./brandPaths"

export function BrandMark({ size = 30 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 32 32"
      fill="none"
      strokeWidth={wireWidth}
      strokeLinecap="round"
      aria-hidden="true"
      style={{ display: "block", flexShrink: 0 }}
    >
      <path d={outerWire} stroke="var(--brand-graphite)" />
      <path d={innerWire} stroke="var(--brand-copper)" />
    </svg>
  )
}
