import { StrictMode } from "react"
import { createRoot } from "react-dom/client"
import "./styles/tokens.css"
import "./styles/app.css"
import "./styles/design.css"
import { App } from "./App"

// Tag native Wails shell & host OS so CSS can adjust titlebar clearance.
const wails = (window as unknown as { _wails?: { environment?: { OS?: string } } })._wails
if (wails) {
  document.documentElement.classList.add("native-shell")
  const os = wails.environment?.OS ?? ""
  document.documentElement.dataset.os = os
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
