// Mirrors console.log/warn/error to the backend's /debug/log endpoint,
// which just writes each one to its own stdout - a log file outside the
// WebView2 process, readable even while the page itself looks hung.
// Devtools console access hasn't been reachable in this environment
// (WebView2's remote-debugging flags haven't taken effect), so this is
// the practical stand-in: anything logged from the frontend shows up in
// relily's own terminal/log output instead of a devtools console nobody
// can open. Imported once, for its side effect, before anything else in
// main.jsx - every console.* call anywhere in the app is covered from
// startup, not just ones that remember to opt in.
const methods = ['log', 'warn', 'error']
for (const method of methods) {
  const original = console[method].bind(console)
  console[method] = (...args) => {
    original(...args)
    const msg = args
      .map((a) => {
        if (typeof a === 'string') return a
        if (a instanceof Error) return a.stack || a.message
        try {
          return JSON.stringify(a)
        } catch {
          return String(a)
        }
      })
      .join(' ')
    fetch('/debug/log', { method: 'POST', body: `[${method}] ${msg}` }).catch(() => {})
  }
}
