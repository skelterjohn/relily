# relily

A fast feedback loop for editing LilyPond files: watch one or more `.ly` files, rebuild to SVG on change, and live-refresh a browser view. Click a note to jump to its spot in the source.

Not an editor, not a Frescobaldi replacement — just the render-and-refresh loop, so you can edit with whatever tool you want (including an AI assistant) without switching apps to see the result.

Status: early skeleton. See [docs/design.md](docs/design.md) for the current thinking — it's a living doc we're iterating on, not a spec.

## Running it

Requires Go, Node, [Wails v2](https://wails.io), and a `lilypond` binary (on
`PATH`, auto-discovered on Windows under
`C:\Program Files (x86)\lilypond-*`, or pass `-lilypond /path/to/lilypond`).

```
wails build
build\bin\relily.exe path\to\score.ly [path\to\another.ly ...]
```

`wails build` handles everything in one step: installs/builds the frontend,
embeds it, and compiles the single native binary. That binary opens a native
window *and* keeps listening on a plain port (`-port`, default `8787`), so
it's also reachable from a regular browser tab. Each file argument gets its
own tab; editing a watched `.ly` file on disk rebuilds it and refreshes
automatically. There's a `testdata/hello.ly` fixture to try this against
without pointing it at real work.

**Fast frontend iteration**, without a full `wails build` per change: run
```
build\bin\relily.exe path\to\score.ly   # or any already-built binary
```
alongside
```
cd frontend && npm run dev
```
and open `http://localhost:5173` in your browser - Vite's dev server proxies
`/api/*` to the Go backend on `:8787` (see `frontend/vite.config.js`) and
hot-reloads on every edit. The native file-dialog bindings aren't available
outside the Wails window; the UI falls back to a typed-path modal in a plain
browser tab.

`go build ./...` from the repo root also works for a quick compile check,
but the resulting binary needs the real `wails build` (which sets required
build tags) to actually run as a GUI app.

## Code signing

Windows builds are signed under a free [SignPath.io](https://signpath.io)
certificate for open source projects — see [CODE_SIGNING.md](CODE_SIGNING.md).

## License

MIT — see [LICENSE](LICENSE).
