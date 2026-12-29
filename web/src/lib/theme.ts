export type ThemePref = "light" | "dark" | "system"

export function loadThemePref(): ThemePref {
  try {
    const saved = localStorage.getItem("polywire_theme")
    if (saved === "light" || saved === "dark" || saved === "system") return saved
  } catch {
    // ignore
  }
  return "system"
}

export function systemPrefersDark(): boolean {
  if (typeof window === "undefined" || !window.matchMedia) return false
  return window.matchMedia("(prefers-color-scheme: dark)").matches
}

export function resolveTheme(pref: ThemePref, systemDark: boolean): "light" | "dark" {
  if (pref === "system") return systemDark ? "dark" : "light"
  return pref
}
