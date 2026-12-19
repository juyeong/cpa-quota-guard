// Compatibility with Management Center's opt-in remembered login. Its v2
// encoding is reversible obfuscation, not a security boundary or a plugin API.
export const rememberedLoginStorageKey = "cli-proxy-auth"
const prefix = "enc::v2::"

export function readRememberedLogin(storage: Pick<Storage, "getItem">, page: URL): string {
  if (page.protocol !== "https:" && page.protocol !== "http:") return ""
  try {
    const raw = storage.getItem(rememberedLoginStorageKey)
    if (!raw?.startsWith(prefix)) return ""
    const mask = new TextEncoder().encode(`cli-proxy-api-webui::secure-storage|${page.host}`)
    const encoded = atob(raw.slice(prefix.length))
    const bytes = Uint8Array.from(encoded, (char, i) => char.charCodeAt(0) ^ mask[i % mask.length]!)
    const { state } = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes)) ?? {}
    if (state?.rememberPassword !== true || typeof state.apiBase !== "string" || typeof state.managementKey !== "string") return ""
    const apiBase = new URL(state.apiBase)
    if (apiBase.protocol !== page.protocol || apiBase.origin !== page.origin) return ""
    // The shared API client builds the header, and CPA validates the key.
    return state.managementKey.trim()
  } catch {
    return ""
  }
}

export function browserRememberedLogin() {
  try {
    return readRememberedLogin(window.localStorage, new URL(window.location.href))
  } catch {
    return ""
  }
}
