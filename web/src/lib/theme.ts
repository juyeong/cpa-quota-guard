// Management Center applies data-theme="dark"/"white" on its root and removes
// the attribute for light. Read only that presentation state, never its stores.
export function followTheme() {
  let parentRoot: HTMLElement | undefined
  if (window.parent !== window) {
    try {
      parentRoot = window.parent.document.documentElement
    } catch {
      // A standalone or cross-origin embed uses the system palette.
    }
  }
  const system = window.matchMedia("(prefers-color-scheme: dark)")
  const sync = () => {
    document.documentElement.classList.toggle("dark", parentRoot ? parentRoot.dataset.theme === "dark" : system.matches)
  }
  sync()
  if (parentRoot) {
    const observer = new MutationObserver(sync)
    observer.observe(parentRoot, { attributes: true, attributeFilter: ["data-theme"] })
    return () => observer.disconnect()
  }
  system.addEventListener("change", sync)
  return () => system.removeEventListener("change", sync)
}
