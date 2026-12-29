import { createContext, useContext, type ReactNode } from "react"
import { createPortal } from "react-dom"

export const ToolbarContext = createContext<HTMLDivElement | null>(null)

export function ToolbarPortal({ children }: { children: ReactNode }) {
  const target = useContext(ToolbarContext)
  if (!target) return null
  return createPortal(children, target)
}
