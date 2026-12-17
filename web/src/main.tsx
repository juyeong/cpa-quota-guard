import { StrictMode, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { App } from "@/app"
import { followTheme } from "@/lib/theme"
import "./styles.css"

function Root() {
  useEffect(followTheme, [])
  return <App />
}

createRoot(document.getElementById("root")!).render(<StrictMode><Root /></StrictMode>)
