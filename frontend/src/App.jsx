import { cloneElement, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import * as pdfjsLib from 'pdfjs-dist'
import pdfjsWorkerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import { ConfigProvider, Tabs, theme as antdTheme } from 'antd'
import { DndContext, PointerSensor, useSensor } from '@dnd-kit/core'
import { SortableContext, arrayMove, horizontalListSortingStrategy, useSortable } from '@dnd-kit/sortable'
import { CSS as dndCSS } from '@dnd-kit/utilities'
import './App.css'

// ?url (Vite) bundles the worker as its own asset and gives back a path
// to it, rather than relying on a CDN - keeps PDF rendering working
// fully offline, same as everything else in this single-binary app.
pdfjsLib.GlobalWorkerOptions.workerSrc = pdfjsWorkerUrl

export default function App() {
  const [files, setFiles] = useState([])
  const [current, setCurrent] = useState(null)
  const [pagesByPath, setPagesByPath] = useState({})
  const [modalPath, setModalPath] = useState(null) // null = closed, string (possibly '') = open
  const [logPath, setLogPath] = useState(null) // path whose terminal-output modal is open, or null
  const [defaultsOpen, setDefaultsOpen] = useState(false)
  const [aboutOpen, setAboutOpen] = useState(false)
  // Mirrors the module-level publishingCount below (see its own comment)
  // into React state, so a publish anywhere - this file, another tab,
  // or "Publish all" - shows the one app-wide blocking modal.
  const [publishing, setPublishing] = useState(false)
  useEffect(() => {
    publishingListeners.add(setPublishing)
    return () => publishingListeners.delete(setPublishing)
  }, [])
  // Which open file's document-settings dropdown (DocumentMenu) is open,
  // or null - lifted up here, same reasoning as activeMenu below, so it
  // can be kept mutually exclusive with defaultsOpen. Both render the
  // same SettingsFields - lily/format/publishTo - and PublishField's own
  // text input only writes back onBlur, so having both open at once let
  // "Apply to all open files" save the new shared default, then closing
  // the still-open per-doc field re-save *its* (now-stale) local text
  // over top of that a moment later. Simplest fix isn't making that
  // field reactive to an external apply - it's just never letting both
  // be open at the same time.
  const [docMenuOpenPath, setDocMenuOpenPath] = useState(null)
  // Which top-level menubar menu (File/Help) is open, or null - lifted up
  // here rather than kept local to each menu so the two can coordinate:
  // once one is open ("menu mode"), hovering the other should switch
  // straight to it, the way a native menu bar behaves.
  const [activeMenu, setActiveMenu] = useState(null)
  const [nativeMenu, setNativeMenu] = useState(false) // true on macOS - see Platform() below
  const requestedRef = useRef(new Set())
  const buildingRef = useRef(new Set()) // paths that were building as of the last poll
  const currentRef = useRef(null) // mirrors `current`, for the native-menu event handlers below (set up once, so they'd otherwise close over a stale value)

  const buildingPaths = useMemo(
    () => new Set(files.filter((f) => f.building).map((f) => f.path)),
    [files],
  )

  // Keyed off the name string, not the active fileInfo object itself -
  // `files` is a whole new array/objects every 1s poll (see loadFiles),
  // so depending on the object would re-fire (and re-call WindowSetTitle)
  // every poll even though the name hasn't actually changed.
  const activeName = useMemo(
    () => files.find((f) => f.path === current)?.name,
    [files, current],
  )
  const windowTitle = activeName ? `relily - ${activeName}` : 'relily'

  useEffect(() => {
    window.runtime?.WindowSetTitle(windowTitle)
  }, [windowTitle])

  const loadPages = useCallback(async (path, count) => {
    if (count === 0) {
      setPagesByPath((prev) => ({ ...prev, [path]: [] }))
      return
    }
    const texts = await Promise.all(
      Array.from({ length: count }, (_, i) =>
        fetch('/api/svg?path=' + encodeURIComponent(path) + '&page=' + i).then((res) =>
          res.ok ? res.text() : '',
        ),
      ),
    )
    setPagesByPath((prev) => ({ ...prev, [path]: texts }))
  }, [])

  // Polls rather than being pushed notifications over a persistent
  // connection - an earlier SSE-based version of this kept producing
  // delivery issues under concurrent rebuilds (buffer overflows, and
  // failures that were hard to reproduce outside the real Wails webview).
  // Polling is trivially robust and just as responsive at this scale.
  const loadFiles = useCallback(async () => {
    const res = await fetch('/api/files')
    const data = await res.json()
    setFiles(data)
    setCurrent((prev) => prev ?? data[0]?.path ?? null)

    // A file that was building and now isn't just finished a rebuild -
    // refetch its pages regardless of whether we'd already fetched before,
    // since the content may have changed.
    const wasBuilding = buildingRef.current
    const nowBuilding = new Set(data.filter((f) => f.building).map((f) => f.path))
    for (const f of data) {
      if (f.format === 'pdf') continue // the <iframe> fetches its own content, keyed off f.rev - see ScorePanel
      if (wasBuilding.has(f.path) && !nowBuilding.has(f.path) && !f.error) {
        loadPages(f.path, f.pages)
      }
    }
    buildingRef.current = nowBuilding

    return data
  }, [loadPages])

  useEffect(() => {
    loadFiles()
    const interval = setInterval(loadFiles, 1000)
    return () => clearInterval(interval)
  }, [loadFiles])

  // Fetch pages for any open, error-free, not-currently-building file we
  // haven't fetched yet - not just the active one - so each tab keeps its
  // own already-rendered panel (and therefore its own scroll position) when
  // you switch back to it. A fallback net alongside the transition
  // detection above, for a file that finishes between two polls without
  // ever being observed mid-build.
  useEffect(() => {
    for (const f of files) {
      if (f.format === 'pdf') continue
      if (f.error || f.building || requestedRef.current.has(f.path)) continue
      requestedRef.current.add(f.path)
      loadPages(f.path, f.pages)
    }
  }, [files, loadPages])

  async function openPath(path) {
    const res = await fetch('/api/open', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path }),
    })
    if (!res.ok) {
      throw new Error(await res.text())
    }
    const data = await res.json()
    await loadFiles()
    setCurrent(data.path)
    return data.path
  }

  async function closePath(path) {
    if (!path) return
    try {
      // AbortSignal.timeout, not an unbounded await - the backend itself
      // has been confirmed fast and responsive even while the UI
      // otherwise looked hung (a live goroutine dump came back in
      // ~200ms), so this isn't expected to ever actually fire. It's a
      // watchdog for closing specifically, same reasoning as PdfPanel's
      // own render watchdog: don't let one request that never settles
      // leave the whole close flow - and the tab the user is trying to
      // get rid of - stuck forever. Proceeds with the client-side close
      // either way; worst case on a timeout, the backend's own copy
      // lingers until restart instead of the UI staying frozen.
      await fetch('/api/close', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path }),
        signal: AbortSignal.timeout(5000),
      })
    } catch (err) {
      console.warn('[relily] /api/close did not complete, closing locally anyway:', err)
    }
    requestedRef.current.delete(path)
    setPagesByPath((prev) => {
      const next = { ...prev }
      delete next[path]
      return next
    })
    const data = await loadFiles()
    setCurrent((prev) => (prev === path ? (data[0]?.path ?? null) : prev))
  }

  // Drag-to-reorder for the tab strip - see the Tabs element's
  // renderTabBar below for how dnd-kit actually wires dragging up to
  // this. Reordering within `files` directly (rather than computing a
  // path-only order array first) since dnd-kit's arrayMove already
  // operates on the same kind of array a reorder needs.
  async function reorderTabs(fromPath, toPath) {
    if (fromPath === toPath) return
    const order = files.map((f) => f.path)
    const from = order.indexOf(fromPath)
    const to = order.indexOf(toPath)
    if (from === -1 || to === -1) return
    const next = arrayMove(order, from, to)
    // Optimistic reorder - moves the tab visibly immediately rather than
    // waiting on a round trip and the next 1s poll. /api/reorder persists
    // the same order server-side so later polls don't snap it back.
    setFiles((prev) => next.map((p) => prev.find((f) => f.path === p)))
    await fetch('/api/reorder', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ order: next }),
    })
  }

  async function pickFile() {
    // Only present when running inside the Wails desktop shell, which can
    // show a real native dialog and hand back real paths - a plain
    // browser tab has no way to do that (see OpenFileModal).
    const selectLyFiles = window.go?.main?.App?.SelectLyFiles
    if (!selectLyFiles) {
      setModalPath('')
      return
    }
    try {
      const paths = await selectLyFiles()
      // Opened one at a time (not Promise.all) so a failure partway
      // through still leaves the earlier ones open rather than racing
      // loadFiles/setCurrent calls against each other - each openPath
      // already awaits its own /api/open + refetch before the next starts.
      const errors = []
      for (const path of paths || []) {
        try {
          await openPath(path)
        } catch (err) {
          errors.push(`${path}: ${err.message || err}`)
        }
      }
      if (errors.length) {
        alert(errors.join('\n'))
      }
    } catch (err) {
      alert(err.message || String(err))
    }
  }

  // Keeps the Defaults dialog and any open per-document DocumentMenu
  // mutually exclusive (see docMenuOpenPath's own comment for why) -
  // opening Defaults closes whichever file's menu was open; see
  // toggleDocMenu below for the other direction.
  function openDefaults() {
    setDocMenuOpenPath(null)
    setDefaultsOpen(true)
  }

  function toggleDocMenu(path) {
    setDefaultsOpen(false)
    setDocMenuOpenPath((p) => (p === path ? null : path))
  }

  // "Publish all" (File menu, and its native-macOS-menu
  // equivalent via menu:publishAll below). Synchronous, same as this
  // button's own per-file "Publish now" (PublishField) - there's no
  // per-document field to show an inline result in for a whole-menu
  // action, so any failures just get one alert, same pattern as
  // pickFile's own multi-file-open error handling below.
  async function publishAllNow() {
    beginPublishing()
    try {
      const res = await fetch('/api/publish/all', { method: 'POST' })
      const data = await res.json()
      if (data.failures?.length) {
        alert(data.failures.map((f) => `${f.file}: ${f.error}`).join('\n'))
      }
    } finally {
      endPublishing()
    }
  }

  useEffect(() => {
    currentRef.current = current
  }, [current])

  // macOS gets the real native menu bar (see app.go's Menu(), wired up
  // only there in main.go) instead of this app's own full-width
  // .menubar/FileMenu - its menu bar is a system-level fixture outside
  // any window, so going frameless and drawing our own would just be
  // throwing away a correctly-placed title bar for no reason.
  useEffect(() => {
    window.go?.main?.App?.Platform().then((p) => setNativeMenu(p === 'darwin'))
  }, [])

  // The native menu (macOS only - see above) can't run this logic itself:
  // "Open..." needs the same native-dialog-then-POST flow as the + button,
  // "Close" needs whichever file is currently focused, and only the
  // frontend knows either of those. Harmlessly registered on every
  // platform - window.runtime is absent in a plain browser tab, and
  // nothing ever emits these events where there's no native menu to begin
  // with (Windows/Linux use the in-app FileMenu directly instead, with no
  // event indirection needed since it's already in the same React tree).
  useEffect(() => {
    const offOpen = window.runtime?.EventsOn('menu:open', pickFile)
    const offClose = window.runtime?.EventsOn('menu:close', () => closePath(currentRef.current))
    const offDefaults = window.runtime?.EventsOn('menu:defaults', openDefaults)
    const offPublishAll = window.runtime?.EventsOn('menu:publishAll', publishAllNow)
    const offAbout = window.runtime?.EventsOn('menu:about', () => setAboutOpen(true))
    return () => {
      offOpen?.()
      offClose?.()
      offDefaults?.()
      offPublishAll?.()
      offAbout?.()
    }
  }, [])

  function onDragOver(e) {
    e.preventDefault()
  }

  function onDrop(e) {
    e.preventDefault()
    const file = e.dataTransfer.files[0]
    if (!file) return
    // Regular (non-Electron) browsers don't expose a dropped file's absolute
    // path for security reasons - file.path only works in Electron-like
    // contexts. When it's missing, fall back to the modal pre-filled with
    // just the filename so the user only has to add the directory.
    if (file.path) {
      openPath(file.path).catch(() => {})
    } else {
      setModalPath(file.name)
    }
  }

  // Frameless windows (see main.go's Frameless: true, non-macOS only - see
  // nativeMenu) already get an edge-resize zone for free from Wails itself
  // (a window-wide mousemove listener watching for the cursor coming
  // within 6px of the outer edge), but 6px is thin enough - especially
  // for the corner's diagonal case - to be hard to land on reliably. This
  // calls the exact same native resize Wails' own edge detection would
  // (window.WailsInvoke("resize:<edge>"), handled on the Go side in both
  // the Windows and Linux frontends - see internal/frontend/desktop/{windows,linux}/frontend.go's
  // "resize:" message handling), just from a deliberately bigger, visible
  // grip instead of waiting for the cursor to land in that thin zone.
  //
  // stopPropagation matters here, not just preventDefault: our 16px grip
  // overlaps that same native 6px zone, so Wails' own window-level
  // mousedown listener sees this click too - and since its own edge
  // detection is independent of ours, it can decide the cursor is only
  // within range of the *bottom* edge (not the right one) and fire a
  // second, conflicting "resize:s-resize" right after this one, which is
  // what was making resize work vertically but not horizontally. Stopping
  // the event here keeps that listener from ever seeing it.
  function startResize(e) {
    e.preventDefault()
    e.stopPropagation()
    window.WailsInvoke?.('resize:se-resize')
  }

  // The tab strip itself - antd's Tabs (type="editable-card" gets us a
  // close "x" and a "+" add button for free) used purely as a styled tab
  // switcher: its own content area is hidden via CSS (.relilyTabs
  // .ant-tabs-body-holder in App.css) since the actual per-document
  // content is ScorePanel below, kept persistently mounted across tab
  // switches for its own reasons (scroll position - see ScorePanel's own
  // comment) that have nothing to do with how the tab buttons render.
  const tabItems = useMemo(
    () =>
      files.map((f) => ({
        key: f.path,
        label: (
          <span className="tabLabel">
            <span
              className="tabIconWrap"
              onClick={(e) => {
                e.stopPropagation()
                setLogPath(f.path)
              }}
              title="Show build output"
            >
              <TabStatusIcon file={f} />
            </span>
            {f.error && <span className="tabErrorMarker" />}
            {f.name}
          </span>
        ),
      })),
    [files],
  )

  function onTabEdit(targetKey, action) {
    // antd's convention: for 'add', targetKey is actually the click
    // event, not a key - there's nothing per-tab about adding one.
    if (action === 'add') {
      pickFile()
    } else {
      closePath(targetKey)
    }
  }

  // Drag-to-reorder via dnd-kit, wrapping antd's own tab bar rather than
  // replacing it - this is antd's own documented pattern for reordering
  // Tabs (ant.design/components/tabs, "Drag to reorder tabs"). The 4px
  // activation distance keeps an ordinary click-to-switch-tabs from ever
  // registering as a drag.
  const dndSensor = useSensor(PointerSensor, { activationConstraint: { distance: 4 } })

  function onTabDragEnd(event) {
    const { active, over } = event
    if (over && active.id !== over.id) reorderTabs(active.id, over.id)
  }

  function renderTabBar(tabBarProps, DefaultTabBar) {
    return (
      <DndContext sensors={[dndSensor]} onDragEnd={onTabDragEnd}>
        <SortableContext items={files.map((f) => f.path)} strategy={horizontalListSortingStrategy}>
          <DefaultTabBar {...tabBarProps}>{(node) => <DraggableTabNode id={node.key}>{node}</DraggableTabNode>}</DefaultTabBar>
        </SortableContext>
      </DndContext>
    )
  }

  return (
    // antd components (just Tabs, for now) are themed via tokens here
    // rather than CSS overrides, to actually get the "well-worn library"
    // benefit instead of just re-fighting antd's own styles - dark
    // algorithm as the base (this app is dark-only, see #root in
    // App.css), with colorBgContainer/colorBorder nudged to match the
    // existing chrome's own grays rather than antd's default dark
    // palette, which read a little blue-tinted next to it.
    <ConfigProvider
      theme={{
        algorithm: antdTheme.darkAlgorithm,
        token: {
          colorBgContainer: '#1e1e1e',
          colorBorder: '#666',
          colorBorderSecondary: '#555',
        },
        components: {
          Tabs: {
            // The active tab's label defaults to colorPrimary (antd's
            // accent blue) - reads harshly bright against this app's
            // near-black background compared to everything else, which
            // is all plain grays/white (see #root in App.css). Plain
            // white instead, same as every other active/selected bit of
            // chrome here - the active tab is already distinguished by
            // its own background/ink-bar, doesn't need the text color
            // doing it too.
            itemColor: '#ccc',
            itemHoverColor: '#fff',
            itemSelectedColor: '#fff',
            // Inactive tabs' own default (colorFillAlter) is close
            // enough to colorBgContainer (the active tab/panel's #1e1e1e)
            // to barely read as a separate tab at a glance - lighter,
            // matching the contrast the old hand-rolled tabs had between
            // active/inactive.
            cardBg: '#3a3a3a',
          },
        },
      }}
    >
      <div className="app" onDragOver={onDragOver} onDrop={onDrop}>
        {/* Replaces the native title bar (see main.go's Frameless: true,
          only on non-macOS - macOS keeps its real title bar plus the
          native menu, see the nativeMenu check above). Most of this row
          is a drag handle (the --wails-draggable: drag CSS custom
          property, Wails' own default), so dragging it moves the window
          same as a real title bar would; double-click maximizes/restores,
          also matching a real one. */}
        {!nativeMenu && (
          <div className="menubar" onDoubleClick={() => window.runtime?.WindowToggleMaximise()}>
            <img className="menubarLogo" src="/logo.svg" alt="" />
            <FileMenu
              activeMenu={activeMenu}
              setActiveMenu={setActiveMenu}
              onOpen={pickFile}
              onClose={() => closePath(current)}
              onDefaults={openDefaults}
              onPublishAll={publishAllNow}
            />
            <HelpMenu
              activeMenu={activeMenu}
              setActiveMenu={setActiveMenu}
              onAbout={() => setAboutOpen(true)}
            />
            {/* Centered independently of the (unequal-width) logo/File group
                on the left and window controls on the right - a real title
                bar centers its title the same way, which this replaces (see
                main.go's Frameless: true). pointer-events: none so it's
                still just drag handle underneath, not an extra click target. */}
            <div className="menubarTitle">{windowTitle}</div>
            <div className="windowControls">
              <div
                className="winBtn"
                onClick={() => window.runtime?.WindowMinimise()}
                title="Minimize"
              >
                &#x2013;
              </div>
              <div
                className="winBtn"
                onClick={() => window.runtime?.WindowToggleMaximise()}
                title="Maximize"
              >
                &#x25a1;
              </div>
              <div className="winBtn winBtnClose" onClick={() => window.runtime?.Quit()} title="Close">
                &#x2715;
              </div>
            </div>
          </div>
        )}
        {!nativeMenu && <div className="resizeGrip" onMouseDown={startResize} title="Drag to resize" />}
        <Tabs
          className="relilyTabs"
          type="editable-card"
          size="small"
          hideAdd={false}
          activeKey={current}
          items={tabItems}
          onChange={setCurrent}
          onEdit={onTabEdit}
          renderTabBar={renderTabBar}
          addIcon={<span title="Open a file">+</span>}
        />
        {files.map((f) => (
          <ScorePanel
            key={f.path}
            path={f.path}
            active={f.path === current}
            error={f.error}
            pages={pagesByPath[f.path]}
            building={buildingPaths.has(f.path)}
            format={f.format}
            rev={f.rev}
            zoom={f.zoom}
            stretchToFit={f.stretchToFit}
            paging={f.paging}
            pageTurnAfter={f.pageTurnAfter}
            scrollTop={f.scrollTop}
            scrollLeft={f.scrollLeft}
            docMenuOpen={docMenuOpenPath === f.path}
            onToggleDocMenu={() => toggleDocMenu(f.path)}
          />
        ))}
        {modalPath !== null && (
          <OpenFileModal
            initialPath={modalPath}
            onClose={() => setModalPath(null)}
            onOpen={openPath}
          />
        )}
        {logPath !== null && <LogModal path={logPath} onClose={() => setLogPath(null)} />}
        {defaultsOpen && <DefaultsModal onClose={() => setDefaultsOpen(false)} />}
        {aboutOpen && <AboutModal onClose={() => setAboutOpen(false)} />}
        {publishing && <PublishingModal />}
        {/* Shared across both menubar menus now (rather than one scrim per
            menu) since only one of them can ever be open at once - clicking
            anywhere outside either menu closes whichever is open. Position:
            fixed means nesting location doesn't matter for where it
            actually paints; see .fileMenuButton's own z-index for why it
            stays clickable/hoverable *through* this despite that. */}
        {activeMenu && <div className="menuScrim" onClick={() => setActiveMenu(null)} />}
      </div>
    </ConfigProvider>
  )
}

// A plain in-app dropdown rather than a native OS menu - a native Windows
// menu bar renders in its own OS-chrome strip below the title bar, which
// looked and sat wrong next to this app's own dark-themed header right
// below it. Same three actions (Open.../Close/Defaults...), just as a
// button living in that header instead, styled to match the rest of it.
//
// activeMenu/setActiveMenu are shared with HelpMenu (lifted up into App) -
// only one of these two can ever be open, so "open" here just means
// activeMenu === 'file'. That sharing is also what makes the hover-switch
// below possible: HelpMenu's button runs the exact same check against the
// exact same state.
function FileMenu({ activeMenu, setActiveMenu, onOpen, onClose, onDefaults, onPublishAll }) {
  const open = activeMenu === 'file'

  function pick(fn) {
    setActiveMenu(null)
    fn()
  }

  return (
    <div className="fileMenuWrap">
      <div
        className="fileMenuButton"
        onClick={() => setActiveMenu(open ? null : 'file')}
        // Only switches on hover once a menu is already open ("menu mode") -
        // matches a native menu bar, where moving the mouse across unopened
        // top-level items does nothing, but once you've clicked one open,
        // sweeping across the others opens each in turn.
        onMouseEnter={() => {
          if (activeMenu && !open) setActiveMenu('file')
        }}
      >
        File
      </div>
      {open && (
        <div className="versionList fileMenuList">
          <div className="versionOption" onClick={() => pick(onOpen)}>
            Open...
          </div>
          <div className="versionOption" onClick={() => pick(onClose)}>
            Close
          </div>
          <div className="fileMenuDivider" />
          <div className="versionOption" onClick={() => pick(onPublishAll)}>
            Publish all
          </div>
          <div className="fileMenuDivider" />
          <div className="versionOption" onClick={() => pick(onDefaults)}>
            Defaults...
          </div>
        </div>
      )}
    </div>
  )
}

// Same in-app-dropdown-instead-of-native-menu reasoning as FileMenu, right
// next to it, and sharing its activeMenu/setActiveMenu (see FileMenu's
// comment). GitHub/"Report an issue..." just hand off to the OS browser
// (window.runtime.BrowserOpenURL) - nothing here depends on this file's
// own state the way Open/Close do, so there's no need to thread those
// through a callback prop the way onOpen/onClose are. "About relily..."
// opens a modal, which does live in this file's state (see AboutModal),
// so that one's still a callback prop like FileMenu's onDefaults.
function HelpMenu({ activeMenu, setActiveMenu, onAbout }) {
  const open = activeMenu === 'help'

  function pick(fn) {
    setActiveMenu(null)
    fn()
  }

  function go(url) {
    pick(() => window.runtime?.BrowserOpenURL(url))
  }

  return (
    <div className="fileMenuWrap">
      <div
        className="fileMenuButton"
        onClick={() => setActiveMenu(open ? null : 'help')}
        onMouseEnter={() => {
          if (activeMenu && !open) setActiveMenu('help')
        }}
      >
        Help
      </div>
      {open && (
        <div className="versionList fileMenuList">
          <div
            className="versionOption"
            onClick={() => go('https://github.com/skelterjohn/relily')}
          >
            GitHub
          </div>
          <div
            className="versionOption"
            onClick={() => go('https://github.com/skelterjohn/relily/issues')}
          >
            Report an issue...
          </div>
          <div className="fileMenuDivider" />
          <div className="versionOption" onClick={() => pick(onAbout)}>
            About relily...
          </div>
        </div>
      )}
    </div>
  )
}

// Shows lilypond's captured stdout+stderr for one file. Polls /api/log
// itself (rather than relying on the app's slower 1s /api/files poll) so
// the output visibly streams in while a build known to take many seconds is
// running, and stops polling as soon as the response says the build is
// done - the log value from that same response is already the final one.
function LogModal({ path, onClose }) {
  const [cmd, setCmd] = useState('')
  const [log, setLog] = useState('')
  const [building, setBuilding] = useState(true)
  const [elapsed, setElapsed] = useState(0)
  const preRef = useRef(null)

  useEffect(() => {
    let cancelled = false
    let timer = null

    async function poll() {
      let data
      try {
        const res = await fetch('/api/log?path=' + encodeURIComponent(path))
        data = await res.json()
      } catch {
        return
      }
      if (cancelled) return
      setCmd(data.cmd || '')
      setLog(data.log || '')
      setBuilding(!!data.building)
      setElapsed(data.elapsedSeconds || 0)
      if (data.building) {
        timer = setTimeout(poll, 300)
      }
    }
    poll()

    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [path])

  useEffect(() => {
    const el = preRef.current
    if (el) el.scrollTop = el.scrollHeight
  }, [log])

  return (
    <div className="modalOverlay" onClick={onClose}>
      <div className="modal logModal" onClick={(e) => e.stopPropagation()}>
        <div className="modalTitle">
          Build output ({Math.round(elapsed)}s{building ? '…' : ''})
        </div>
        {cmd && <div className="cmdBox">{cmd}</div>}
        <pre className="logContent" ref={preRef}>
          {log || (building ? 'Starting…' : '(no output)')}
        </pre>
        <div className="modalActions">
          <button type="button" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </div>
  )
}

// Wraps one antd tab button (the whole node rc-component/tabs would have
// rendered - see App's renderTabBar) to make it a dnd-kit sortable item.
// cloneElement injects the ref/style/listeners dnd-kit needs directly
// onto that existing node rather than adding another DOM layer around
// it - a plain wrapping <div> here would break antd's own tab-strip
// layout assumptions (gaps, the active tab's ink bar position, etc.),
// since those are computed against the actual .ant-tabs-tab elements
// being direct children of the nav list, not grandchildren.
function DraggableTabNode({ id, children }) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id })
  const style = {
    ...children.props.style,
    transform: dndCSS.Translate.toString(transform),
    transition,
    cursor: 'move',
    ...(isDragging ? { zIndex: 1 } : {}),
  }
  return cloneElement(children, { style, ref: setNodeRef, ...attributes, ...listeners })
}

// Building takes priority over a stale error/success from the previous
// build - the file field doesn't clear until the new build actually
// finishes.
function TabStatusIcon({ file }) {
  if (file.building) return <span className="tabSpinner" title="Rendering…" />
  if (file.error) return <WarningIcon />
  return <NoteIcon />
}

function NoteIcon() {
  return (
    <svg className="tabIcon" width="12" height="12" viewBox="0 0 16 16" fill="white" aria-hidden="true">
      <ellipse cx="4.6" cy="12.2" rx="3.1" ry="2.3" transform="rotate(-18 4.6 12.2)" />
      <rect x="7.1" y="2" width="1.3" height="10.5" />
      <path d="M8.4 2 C 12 3 13 6 11.8 8.5 C 12.3 5.8 10.8 3.8 8.4 4.2 Z" />
    </svg>
  )
}

function WarningIcon() {
  return (
    <svg
      className="tabIcon"
      width="12"
      height="12"
      viewBox="0 0 16 16"
      fill="none"
      aria-hidden="true"
    >
      <path d="M8 1.5 L15 14.5 H1 Z" stroke="white" strokeWidth="1.3" strokeLinejoin="round" />
      <rect x="7.3" y="6" width="1.4" height="4" fill="white" />
      <circle cx="8" cy="11.8" r="0.9" fill="white" />
    </svg>
  )
}

// One persistent panel per open file, shown/hidden with display rather than
// mounted/unmounted, so each file keeps its own scroll position (a shared
// element would reset to whatever scrollTop the previous tab left behind)
// and its SVG only needs fetching once. Wrapped in a non-scrolling
// positioned container so DocumentMenu's hamburger can sit fixed in the
// top-right corner, ignoring whatever the inner viewer scrolls to - an
// absolutely-positioned child of the *scrolling* element itself would
// scroll away with the content instead of staying put.
function ScorePanel({
  path,
  active,
  error,
  pages,
  building,
  format,
  rev,
  zoom,
  stretchToFit,
  paging,
  pageTurnAfter,
  scrollTop,
  scrollLeft,
  docMenuOpen,
  onToggleDocMenu,
}) {
  const ref = useRef(null)
  // Stretch-to-fit's actual target size: see this component's other
  // useEffect below and the matching PdfPanel comment on stretchToFitRef's
  // use. Null until the first measurement lands (nothing to apply yet).
  const [viewerSize, setViewerSize] = useState(null)
  // Tracks .viewerScroll's own scroll position continuously (via onScroll
  // below), not just read once - needed so the useLayoutEffect right
  // below can restore it after `pages` changes (a rebuild finishing):
  // each .page div keeps the same key/identity across a rebuild, but
  // dangerouslySetInnerHTML replaces its *content* wholesale, and a page
  // that's now taller/shorter than before can still shift what's sitting
  // at the old scrollTop - restoring explicitly keeps you on the page
  // you were checking instead of needing to scroll back down to it after
  // every edit. Seeded from the scrollTop/scrollLeft props (the file's
  // last-persisted position - see saveScrollPosition) rather than {0,0}:
  // useRef's initial value only ever applies on the very first render,
  // so this restores whatever was saved from a *previous app launch* on
  // mount, then lets the user's own scrolling (via onScroll) take over
  // from there without this effect ever re-seeding it.
  const scrollRef = useRef({ top: scrollTop || 0, left: scrollLeft || 0 })

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || format === 'pdf') return
    el.scrollTop = scrollRef.current.top
    el.scrollLeft = scrollRef.current.left
  }, [pages, format])

  useEffect(() => {
    const el = ref.current
    if (!el || format === 'pdf') return // PdfPanel manages its own canvases, not this ref - and doesn't expose textedit:// links to bind anyway (pdf.js renders a flat raster per page; the point-and-click annotations are a separate layer this pass doesn't build)
    const bound = []
    for (const a of el.querySelectorAll('a')) {
      const href = a.getAttribute('xlink:href') || a.getAttribute('href')
      if (!href || !href.startsWith('textedit://')) continue
      a.style.cursor = 'pointer'
      const handler = (e) => {
        e.preventDefault()
        const target = toVSCodeURI(href)
        if (target) window.location.href = target
      }
      a.addEventListener('click', handler)
      bound.push([a, handler])
    }
    return () => {
      for (const [a, handler] of bound) a.removeEventListener('click', handler)
    }
  }, [pages, format])

  // Stretch-to-fit means "the whole page visible at once" - scaled so
  // *one* dimension exactly fills the viewer and the other has room to
  // spare, not "fill the width and let height run off the bottom." That
  // needs an actual target box in pixels to scale each page's own
  // (possibly different) aspect ratio against - .viewerScroll's own
  // clientWidth/clientHeight, which (thanks to .viewer's flex:1 1 auto +
  // min-height:0 one level up, and .viewerScroll's own overflow:auto -
  // both in App.css) reflects the space available from the flex parent
  // regardless of how tall the stacked pages inside it are, not the
  // content's own height - so there's no feedback loop from measuring it.
  // Applied as explicit pixel width/height on each .page div below, with
  // .page.stretchToFit svg (App.css) set to 100%/100% rather than
  // 100%/auto so the svg's own default preserveAspectRatio="xMidYMid
  // meet" does the actual letterboxing - no need to know each page's own
  // aspect ratio here at all.
  useEffect(() => {
    const el = ref.current
    if (!el || format === 'pdf') return
    function measure() {
      const style = getComputedStyle(el)
      const width = el.clientWidth - parseFloat(style.paddingLeft || '0') - parseFloat(style.paddingRight || '0')
      const height = el.clientHeight - parseFloat(style.paddingTop || '0') - parseFloat(style.paddingBottom || '0')
      if (width <= 0 || height <= 0) return
      setViewerSize((prev) => (prev && prev.width === width && prev.height === height ? prev : { width, height }))
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [format])

  let content
  if (error) {
    content = <pre className="buildError">{error}</pre>
  } else if (format === 'pdf') {
    content = (
      <PdfPanel
        path={path}
        rev={rev}
        building={building}
        zoom={zoom}
        stretchToFit={stretchToFit}
        paging={paging}
        pageTurnAfter={pageTurnAfter}
        scrollTop={scrollTop}
        scrollLeft={scrollLeft}
      />
    )
  } else {
    // zoom: <factor>, not transform:scale - zoom affects actual layout
    // size (so .viewer's own overflow:auto scrolling still works right at
    // >100%), where transform only repaints at a different size without
    // the box model noticing. Set as a CSS custom property on .page (not
    // inline directly on the svg - that's raw injected HTML, not a React
    // element) so the actual .page svg CSS rule can read it; it inherits
    // down through the DOM same as any other custom property regardless
    // of how that DOM was built. stretchToFit overrides the SVG's own
    // physical-unit natural size instead (.page.stretchToFit svg in
    // App.css) - --zoom-factor is pinned to 1 in that case so the two
    // don't fight (zoom:1 is a no-op, leaving width/height as the only
    // thing actually sizing it). The explicit width/height themselves
    // come from viewerSize (see the measuring effect above) - without
    // them .page's height would default to auto (content height), and
    // the svg's own aspect-ratio letterboxing (.page.stretchToFit svg's
    // width/height:100% in App.css) has nothing to letterbox *within*.
    //
    // Horizontal paging (issue #1): .viewer.horizontal switches to a
    // single non-wrapping flex row (see App.css) - each page's own
    // marginRight is the normal gap, except after a page ending a
    // "spread" (isSpreadEnd), which gets a bigger one to mark where
    // you'd actually turn the page.
    const horizontal = paging === 'horizontal'
    content = (
      <div className={'viewer' + (building ? ' building' : '')}>
        <div
          className={'viewerScroll' + (horizontal ? ' horizontal' : '')}
          ref={ref}
          onScroll={(e) => {
            const pos = { top: e.currentTarget.scrollTop, left: e.currentTarget.scrollLeft }
            scrollRef.current = pos
            saveScrollPosition(path, pos.top, pos.left)
          }}
        >
          {(pages || []).map((p, i) => (
            <div
              className={'page' + (stretchToFit ? ' stretchToFit' : '')}
              key={i}
              style={{
                '--zoom-factor': stretchToFit ? 1 : (zoom || 100) / 100,
                ...(stretchToFit && viewerSize && { width: viewerSize.width, height: viewerSize.height }),
                ...(horizontal && {
                  marginRight: isSpreadEnd(i + 1, pageTurnAfter) ? SPREAD_GAP : PAGE_GAP,
                }),
              }}
              dangerouslySetInnerHTML={{ __html: p }}
            />
          ))}
        </div>
      </div>
    )
  }

  return (
    <div className="panelWrap" style={{ display: active ? 'flex' : 'none' }}>
      <DocumentMenu path={path} open={docMenuOpen} onToggle={onToggleDocMenu} />
      {content}
    </div>
  )
}

// Renders a PDF page by page via pdf.js onto plain <canvas> elements,
// laid out the same way SVG mode lays out its .page divs above
// (ScorePanel) - replaces an earlier version that just pointed an
// <iframe> at Chromium's own built-in PDF viewer. That worked, but
// being opaque meant no way to control page layout at all, which is
// what's actually wanted (https://github.com/skelterjohn/relily/issues/1,
// now built: see paging/pageTurnAfter) - pdf.js hands rendering to us a
// page at a time instead.
//
// Pages are rendered imperatively into containerRef (not returned as
// JSX) rather than kept in React state, since a <canvas> is a drawing
// surface pdf.js paints into directly - there's no serializable "value"
// for React to diff against on a re-render the way there is for the SVG
// pages' HTML strings.
function PdfPanel({ path, rev, building, zoom, stretchToFit, paging, pageTurnAfter, scrollTop, scrollLeft }) {
  // containerRef is the canvases' plain wrapper div, one level inside
  // .viewerScroll (viewerRef) - see the return JSX below. Its own size
  // isn't reliable for *height* (block/flex default height is its
  // content's height, i.e. however tall the canvases themselves already
  // are - circular for sizing those same canvases), only width (which
  // does inherit .viewerScroll's content width via normal block/flex
  // layout) - so stretch-to-fit's target box is measured from viewerRef
  // instead, same reasoning as ScorePanel's viewerSize for SVG mode.
  // viewerRef is .viewerScroll specifically, not the outer .viewer - see
  // .viewer's own comment in App.css for why that split exists; this is
  // the one that actually scrolls, so it's the one whose size/scroll
  // position mean anything here.
  const containerRef = useRef(null)
  const viewerRef = useRef(null)
  const [error, setError] = useState('')
  // The file's persisted scroll position (see saveScrollPosition/
  // fileInfo.ScrollTop) as of this component's first render - a lazy
  // useRef init, so later polls updating the scrollTop/scrollLeft props
  // (same value anyway, until the next debounced save lands) never
  // re-seed this. appliedInitialScrollRef marks once renderPages (below)
  // has actually used it for the first real render - after that, every
  // further render reads viewerEl.scrollTop fresh instead (wherever the
  // user's own scrolling has since taken it).
  const initialScrollRef = useRef({ top: scrollTop || 0, left: scrollLeft || 0 })
  const appliedInitialScrollRef = useRef(false)
  // `building` (a prop - see docSettings/the backend's own build state)
  // only covers the *LilyPond* compile; it's already back to false by
  // the time a new `rev` shows up and this panel starts its own reload
  // (fetching the new PDF bytes, parsing them, rendering every page) -
  // a real, visible amount of work the old (stale, pre-edit) canvases
  // sit through undimmed otherwise, reading as "done" when it isn't
  // yet. This covers that gap instead: true from the moment a reload
  // for a new rev starts, back to false once its first render actually
  // replaces the canvases (see the [path, rev] effect below) - ORed
  // with `building` for the className below, so the one dimming
  // overlay (.viewer.building::after in App.css) spans the *whole*
  // edit-to-updated-pixels round trip, not just the compile half of it.
  const [reloading, setReloading] = useState(false)
  const dimmed = building || reloading
  // Set by the main effect below to "re-render the already-loaded
  // document at whatever size/layout zoom/stretchToFit/paging/
  // pageTurnAfter currently say" - a *separate* effect (after this
  // component's definition) calls it whenever any of them change,
  // instead of those being dependencies of the main effect itself. They
  // don't need pdf.js to redo any work the main effect does (fetching +
  // parsing the PDF from scratch), only pdfDoc.getPage()+page.render()
  // again at a new size/margin - and ZoomField's range input fires on
  // every tick of a drag, so refetching the whole document per tick
  // would be real, avoidable waste. (Changing just the margins for
  // paging alone doesn't strictly need a re-render of the pixels too,
  // but reusing this same path is simpler than a second one, and still
  // far cheaper than reloading the document.)
  const rezoomRef = useRef(() => {})
  // renderPages() below is defined once per [path, rev] effect run, not
  // once per render - so it can't just close over the zoom/stretchToFit/
  // paging/pageTurnAfter *props* directly, or it'd keep reading whatever
  // they were at that one moment forever, never seeing a later change.
  // These refs track the latest values on every render instead, so
  // renderPages() always reads current ones each time it's
  // (re-)invoked via rezoomRef.
  const zoomRef = useRef(zoom)
  const stretchToFitRef = useRef(stretchToFit)
  const pagingRef = useRef(paging)
  const pageTurnAfterRef = useRef(pageTurnAfter)
  zoomRef.current = zoom
  stretchToFitRef.current = stretchToFit
  pagingRef.current = paging
  pageTurnAfterRef.current = pageTurnAfter
  useEffect(() => {
    setError('')
    const container = containerRef.current
    const viewerEl = viewerRef.current
    // rev starts at 0 before any build has finished - nothing to show yet,
    // same as an empty pages array in SVG mode.
    if (!container || !viewerEl || !(rev > 0)) return
    setReloading(true)

    let cancelled = false
    let pdfDoc = null
    // The object pdfjsLib.getDocument() itself returns (before .promise) -
    // *this* is what owns destroy(), not the resolved document (pdfDoc):
    // PDFDocumentProxy has no destroy() method of its own in this pdf.js
    // version, only PDFDocumentLoadingTask does. Calling destroy() on
    // pdfDoc instead - an easy mistake, since plenty of pdf.js-based code
    // out there does exactly that against older versions where it existed
    // as a convenience alias - threw a plain TypeError every single time a
    // loaded PDF's panel unmounted, with nothing ever catching it: that's
    // the permanent app-wide hang this file was fixed for. See
    // destroyLoadingTask below.
    let currentLoadingTask = null
    let resizeObserver = null
    // The in-flight page.render() task, if any - cancelled explicitly on
    // cleanup (see below) before destroying the loading task. Closing a
    // tab mid-render without this would risk a real hang some other way:
    // destroy() awaits the transport settling, and that's still blocked
    // rendering a page for a document being torn out from under it, with
    // nothing telling it to stop first.
    let activeRenderTask = null
    // Bumped on every renderPages() call - lets a render that's since
    // been superseded by a newer one (e.g. a resize firing again while
    // the previous pass is still awaiting page.render()) notice and bail
    // instead of the two racing to paint the same canvases.
    let generation = 0
    // Guards against a real infinite loop, not just wasted work: the
    // canvases' own height can push .viewer past overflow and grow a
    // scrollbar, which shrinks its content width, which (since container
    // is a plain block child of .viewer) shrinks *this* width too -
    // re-triggering the resize observer below, which re-renders narrower,
    // which can shrink the height back under the overflow threshold,
    // removing the scrollbar, growing the width back - forever. Skipping
    // a render when neither dimension has actually changed breaks that
    // cycle regardless of what's driving it. (Height joined width here
    // once stretch-to-fit started needing it too, below - .viewer's own
    // clientHeight doesn't suffer the same circularity width does, since
    // overflow:auto + min-height:0 keep it independent of the canvases'
    // own height, but it still needs the same dedup against firing a
    // render for a no-op ResizeObserver callback.)
    let lastRenderedSize = null

    // Deferred (setTimeout 0) and wrapped in try/catch purely as
    // defense in depth - cheap insurance against some synchronous
    // failure in a cleanup/effect context with no React error boundary
    // around it, not because this is expected to throw. (A previous
    // version of this file had a render watchdog that gave up and
    // showed a permanent error after one retry, on the theory that
    // pdf.js could wedge unpredictably - but with several PDFs loading
    // at once, e.g. at startup, legitimate contention alone was enough
    // to blow past that timeout, so what actually got "fixed" was
    // turning a merely-slow render into a permanently broken one. Once
    // destroy() was confirmed to be called on the wrong object (see
    // currentLoadingTask's own comment) as the actual, deterministic
    // cause of the original hang, there was no remaining evidence pdf.js
    // itself wedges here, so the watchdog/retry machinery was removed
    // rather than re-tuned.)
    function destroyLoadingTask(task) {
      setTimeout(() => {
        try {
          task?.destroy()?.catch(() => {})
        } catch (err) {
          console.warn('[relily] pdf.js loadingTask.destroy() threw synchronously for', path, err)
        }
      }, 0)
    }

    async function renderPages() {
      const style = getComputedStyle(viewerEl)
      const displayWidth =
        viewerEl.clientWidth - parseFloat(style.paddingLeft || '0') - parseFloat(style.paddingRight || '0')
      const displayHeight =
        viewerEl.clientHeight - parseFloat(style.paddingTop || '0') - parseFloat(style.paddingBottom || '0')
      if (displayWidth <= 0 || displayHeight <= 0) return
      if (
        lastRenderedSize !== null &&
        Math.abs(displayWidth - lastRenderedSize.width) < 1 &&
        Math.abs(displayHeight - lastRenderedSize.height) < 1
      ) {
        return
      }
      lastRenderedSize = { width: displayWidth, height: displayHeight }

      const myGeneration = ++generation

      // Rendered at pageWidth * devicePixelRatio, then scaled back down
      // to pageWidth via the canvas' own CSS size - the extra DPR factor
      // keeps it crisp on HiDPI displays instead of just upscaling a
      // lower-res raster.
      //
      // pageWidth's baseline (what "100% zoom" is relative to) is the
      // page's own natural size (its PDF point width converted to CSS px
      // at 96/in, matching how a browser renders an SVG's width="210mm"
      // at its real physical size) - the same regardless of paging:
      // horizontal paging doesn't get its own baseline, it only changes
      // layout direction and inter-page spacing (see the marginRight
      // logic below); pages that don't all fit in a single row scroll
      // via .viewer's own overflow:auto instead of shrinking or wrapping
      // (see .horizontal in App.css).
      //
      // stretchToFit means "the whole page visible at once" - scaled so
      // whichever of width/height is the *tighter* fit against the
      // viewer exactly fills it, the other side left with room to
      // spare, not "fill the width and let height run off needing a
      // scroll" (the previous, simpler behavior - reported as wrong: a
      // portrait page in a wide-but-short window would blow right past
      // the bottom edge). min() picks whichever ratio is smaller, i.e.
      // the more constraining dimension; the other dimension's own
      // scaled size then comes out under displayWidth/displayHeight
      // for free, same scale applied to both. None of this is capped at
      // displayWidth/Height for the non-stretchToFit, zoomed case:
      // zooming in past 100% should actually grow the page and let that
      // scrolling happen, not get silently clamped back down to
      // whatever already fits.
      const dpr = window.devicePixelRatio || 1
      const canvases = []
      for (let n = 1; n <= pdfDoc.numPages; n++) {
        const page = await pdfDoc.getPage(n)
        if (cancelled || myGeneration !== generation) return
        const baseViewport = page.getViewport({ scale: 1 })
        const naturalWidth = baseViewport.width * (96 / 72)
        const naturalHeight = baseViewport.height * (96 / 72)
        let pageWidth
        if (stretchToFitRef.current) {
          const fitScale = Math.min(displayWidth / naturalWidth, displayHeight / naturalHeight)
          pageWidth = naturalWidth * fitScale
        } else {
          pageWidth = naturalWidth * ((zoomRef.current || 100) / 100)
        }
        const viewport = page.getViewport({ scale: (pageWidth / baseViewport.width) * dpr })

        const canvas = document.createElement('canvas')
        canvas.className = 'page pdfPage'
        canvas.width = viewport.width
        canvas.height = viewport.height
        canvas.style.width = pageWidth + 'px'
        canvas.style.height = viewport.height / dpr + 'px'
        // Horizontal paging (issue #1) - see isSpreadEnd's own comment.
        // The container's own .horizontal class (applied in the JSX
        // return below) switches it to a single non-wrapping flex row;
        // this is the per-page spacing within that row, bigger after a
        // page ending a "spread" to mark where you'd actually turn the
        // page.
        if (pagingRef.current === 'horizontal') {
          canvas.style.marginRight = (isSpreadEnd(n, pageTurnAfterRef.current) ? SPREAD_GAP : PAGE_GAP) + 'px'
        }

        const task = page.render({ canvasContext: canvas.getContext('2d'), viewport })
        activeRenderTask = task
        try {
          await task.promise
        } catch (err) {
          // Expected when cleanup cancels this task out from under us
          // (see the cancelled check right below, and the cleanup
          // function's activeRenderTask?.cancel()) - anything else is a
          // genuine render failure and should still surface.
          if (!cancelled) throw err
        } finally {
          if (activeRenderTask === task) activeRenderTask = null
        }
        if (cancelled || myGeneration !== generation) return
        canvases.push(canvas)
      }
      if (cancelled || myGeneration !== generation) return
      // The very first successful render for this component instance -
      // i.e. this file just opened or was just restored on launch - uses
      // the persisted position (initialScrollRef) instead of reading
      // viewerEl fresh: it's a brand new element, so "fresh" is just 0,
      // which would silently throw away whatever was saved from a
      // previous app launch (see saveScrollPosition/scrollTop prop).
      // Every render after that first one reads fresh - safe since
      // nothing clears the old canvases out from under this (a previous
      // version did, as part of a reload's cleanup, which collapsed
      // .viewer's scrollHeight to 0 for however long the reload took and
      // let the browser clamp scrollTop right then; it doesn't anymore,
      // so whatever's here now is genuinely wherever the user currently
      // is, including anywhere they scrolled to *during* this reload).
      let restoreTop, restoreLeft
      if (!appliedInitialScrollRef.current) {
        appliedInitialScrollRef.current = true
        restoreTop = initialScrollRef.current.top
        restoreLeft = initialScrollRef.current.left
      } else {
        restoreTop = viewerEl.scrollTop
        restoreLeft = viewerEl.scrollLeft
      }
      container.replaceChildren(...canvases)
      viewerEl.scrollTop = restoreTop
      viewerEl.scrollLeft = restoreLeft
      setReloading(false)
    }

    // renderPages() is called detached below (not returned/awaited by
    // whatever triggered it - the initial load, or the resize observer),
    // so a rejection from it would otherwise become an unhandled promise
    // rejection instead of reaching the outer .catch below.
    function runRenderPages() {
      renderPages().catch((err) => {
        if (!cancelled) {
          setError(err.message || String(err))
          setReloading(false)
        }
      })
    }

    function load() {
      const loadingTask = pdfjsLib.getDocument({
        url: '/api/pdf?path=' + encodeURIComponent(path) + '&rev=' + rev,
      })
      currentLoadingTask = loadingTask
      loadingTask.promise
        .then((doc) => {
          if (cancelled) {
            destroyLoadingTask(loadingTask)
            return
          }
          pdfDoc = doc
          runRenderPages()
          // Re-fits all pages to the new size - e.g. the window being
          // resized, or the resize grip (see App's startResize) being
          // dragged. Observes viewerEl, not container: container's own
          // height doesn't track the viewer's available height (see its
          // own comment above), so a resize that only changes height
          // (not width) would go unnoticed if this watched container
          // instead.
          resizeObserver = new ResizeObserver(() => runRenderPages())
          resizeObserver.observe(viewerEl)
        })
        .catch((err) => {
          if (!cancelled) {
            setError(err.message || String(err))
            setReloading(false)
          }
        })
    }

    load()

    rezoomRef.current = () => {
      if (!pdfDoc) return
      lastRenderedSize = null // force a render even though the measured size hasn't changed - rendered size/layout depends on zoom/stretchToFit/paging/pageTurnAfter too, not just the viewer's own size
      runRenderPages()
    }

    return () => {
      cancelled = true
      rezoomRef.current = () => {}
      resizeObserver?.disconnect()
      activeRenderTask?.cancel()
      destroyLoadingTask(currentLoadingTask)
      // Deliberately *not* clearing the canvases here (a previous
      // version did, eagerly zeroing each one's dimensions to free its
      // backing store rather than waiting on GC) - this cleanup also
      // runs on every single edit's rebuild (a new `rev`), not just a
      // real close, and clearing the container here left it visibly
      // empty (.viewer's own dark background showing through) for
      // however long the reload took before the next render replaced
      // it - reported as a flash to black on every edit. Leaving the
      // stale-but-still-correct old canvases in place instead, until
      // the new render's own container.replaceChildren (below) swaps
      // them out atomically, trades that flash for a true unmount being
      // very slightly slower to release its canvas memory - see the
      // dedicated unmount-only effect right after this one, which still
      // does that eager cleanup for the case that's actually going away
      // rather than reloading.
    }
  }, [path, rev])

  // Runs only on a real unmount (the file actually being closed, not
  // just reloaded on a new `rev`) - see the [path, rev] effect's own
  // cleanup for why that one deliberately leaves the canvases alone.
  // Zeroing each one's dimensions here instead releases its backing
  // store (the actual decoded-pixel memory, the large part)
  // immediately, rather than leaving that up to whenever GC would
  // otherwise get around to it - worth doing once the panel is actually
  // going away for good. No need to also clear the container itself:
  // React removes this whole subtree from the DOM as part of the same
  // unmount.
  useEffect(() => {
    return () => {
      for (const canvas of containerRef.current?.querySelectorAll('canvas') ?? []) {
        canvas.width = 0
        canvas.height = 0
      }
    }
  }, [])

  // See rezoomRef's own comment: re-renders the already-loaded document
  // at the new size/layout instead of fetching+parsing it over again.
  useEffect(() => {
    rezoomRef.current()
  }, [zoom, stretchToFit, paging, pageTurnAfter])

  return (
    <div className={'viewer' + (dimmed ? ' building' : '')}>
      <div
        className="viewerScroll"
        ref={viewerRef}
        onScroll={(e) => saveScrollPosition(path, e.currentTarget.scrollTop, e.currentTarget.scrollLeft)}
      >
        {error ? (
          <pre className="buildError">{error}</pre>
        ) : (
          <div ref={containerRef} className={paging === 'horizontal' ? 'horizontal' : undefined} />
        )}
      </div>
    </div>
  )
}

// The per-document hamburger: LilyPond version and output format are
// settings for *this one file*, not shared across every open tab, so the
// menu lives on the document panel itself (top-right, floating over the
// content) rather than in the app's header. open/onToggle come from App
// (see docMenuOpenPath) rather than being local state here, so opening
// this can close the Defaults dialog (and vice versa) - see
// docMenuOpenPath's own comment for why that matters.
function DocumentMenu({ path, open, onToggle }) {
  // This standalone hamburger stays mounted (just hidden, not removed)
  // even while open - .dropdown is position: absolute, so it doesn't
  // contribute to docMenuWrap's flow height on its own; without something
  // in flow to reserve that height, docMenuWrap would collapse to 0 the
  // moment .dropdown replaced it, and .dropdown's "top: 100%" (which
  // depends on docMenuWrap's height) would suddenly anchor to the very
  // top of where the button used to be instead of its bottom - the
  // "whole thing hops up" jump. The *visible* hamburger while open is a
  // second one living inside .dropdown itself (see VersionMenu) for the
  // border-overlap trick; this one just holds the layout's shape.
  return (
    <div className="docMenuWrap">
      <div
        className="hamburger"
        style={open ? { visibility: 'hidden' } : undefined}
        onClick={onToggle}
        title="Document settings"
      >
        ☰
      </div>
      {open && (
        <>
          {/* Same invisible-overlay approach as the modals (.modalOverlay)
              and FileMenu - a document-level "mousedown outside this ref"
              listener turned out not to reliably dismiss this menu on an
              outside click, where the overlay click handler already in
              use elsewhere does. */}
          <div className="menuScrim" onClick={onToggle} />
          <VersionMenu filePath={path} onToggle={onToggle} />
        </>
      )}
    </div>
  )
}

function OpenFileModal({ initialPath, onClose, onOpen }) {
  const [path, setPath] = useState(initialPath)
  const [error, setError] = useState('')
  const inputRef = useRef(null)

  useEffect(() => {
    inputRef.current?.focus()
    inputRef.current?.select()
  }, [])

  async function submit(e) {
    e.preventDefault()
    if (!path.trim()) {
      setError('Enter a file path')
      return
    }
    try {
      await onOpen(path.trim())
      onClose()
    } catch (err) {
      setError(err.message || 'Failed to open file')
    }
  }

  return (
    <div className="modalOverlay" onClick={onClose}>
      <form className="modal" onClick={(e) => e.stopPropagation()} onSubmit={submit}>
        <div className="modalTitle">Open a .ly file</div>
        <input
          ref={inputRef}
          type="text"
          value={path}
          onChange={(e) => {
            setPath(e.target.value)
            setError('')
          }}
          placeholder="path/to/score.ly"
        />
        {error && <div className="modalError">{error}</div>}
        <div className="modalActions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit">Open</button>
        </div>
      </form>
    </div>
  )
}

// Both a per-document setting (/api/format?file=X, /api/lilypond?file=X)
// and the shared "new file" defaults (same endpoints, just without
// ?file=/"file") are served by the same backend handlers in dual mode -
// these two helpers are what let SettingsFields below be the single
// component for both, rather than two near-identical copies that would
// drift out of sync as options get added.
function fileQuery(filePath) {
  return filePath ? '?file=' + encodeURIComponent(filePath) : ''
}

function withFile(filePath, body) {
  return filePath ? { file: filePath, ...body } : body
}

// Persists a file's scroll position across app launches (ScorePanel/
// PdfPanel's own onScroll handlers call this) - module-level, not a hook,
// since there's nothing per-component about it: the debounce just needs
// to be keyed per *file*, not per render. Debounced rather than posting
// on every single scroll event, which can fire dozens of times a second
// during a drag-scroll - /api/scroll's handler does a full
// persistOpenFiles (a whole openfiles.json rewrite) per call, so without
// this, scrolling would mean constant disk writes for no benefit (only
// the *last* position before the user stops/moves on ever matters).
const scrollSaveTimers = new Map()
function saveScrollPosition(filePath, top, left) {
  clearTimeout(scrollSaveTimers.get(filePath))
  scrollSaveTimers.set(
    filePath,
    setTimeout(() => {
      scrollSaveTimers.delete(filePath)
      fetch('/api/scroll', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file: filePath, scrollTop: top, scrollLeft: left }),
      }).catch(() => {})
    }, 500),
  )
}

// Tracks whether *any* publish (a per-document "Publish now" - see
// PublishField - or the whole-app "Publish all" in App itself) is
// currently in flight, so App can show one app-wide blocking modal for
// either - "blocking" meaning exactly that: no close button, no
// click-outside dismiss, since it's reporting progress on something
// already running, not asking for input. A module-level counter (not a
// single boolean) rather than threading a setter prop down through
// ScorePanel/DocumentMenu/VersionMenu/SettingsFields to PublishField -
// nothing else in that chain cares about this, so four components
// passing it through untouched just to reach the one that uses it
// seemed like worse plumbing than a tiny shared counter, in the same
// spirit as scrollSaveTimers above. A counter instead of a boolean
// specifically so two publishes overlapping (a per-document click
// landing while "Publish all" is still running, say) don't have the
// first one to finish hide the modal out from under the second.
let publishingCount = 0
const publishingListeners = new Set()
function beginPublishing() {
  publishingCount++
  for (const fn of publishingListeners) fn(publishingCount > 0)
}
function endPublishing() {
  publishingCount--
  for (const fn of publishingListeners) fn(publishingCount > 0)
}

// Whether page n (1-based) ends a "spread" in horizontal paging mode -
// where the extra gap goes, marking where you'd actually turn the page
// (see ScorePanel/PdfPanel's paging/pageTurnAfter props,
// https://github.com/skelterjohn/relily/issues/1). "odd" means spreads
// are {1} alone (like a cover/title page), {2,3}, {4,5}, ... - a turn
// after every odd page. "even" means spreads are {1,2}, {3,4}, ... -
// pairs from the start, a turn after every even page.
function isSpreadEnd(n, pageTurnAfter) {
  return pageTurnAfter === 'even' ? n % 2 === 0 : n % 2 === 1
}

// How much extra space (beyond the normal gap) marks a spread boundary
// in horizontal paging mode - shared by both SVG and PDF rendering so
// the two formats read the same way at a glance.
const PAGE_GAP = 16
const SPREAD_GAP = 40

// A two-way toggle for the output format builds use - either *this one
// file*'s (filePath given, from the per-document menu) or the shared
// default new files start from (filePath omitted, from the Defaults
// dialog). Per-file, switching it rebuilds just this file in the
// background; the panel picks up the new format once that rebuild
// finishes (see ScorePanel), via the format field /api/files reports per
// file.
function FormatToggle({ filePath }) {
  const [format, setFormat] = useState('svg')

  useEffect(() => {
    fetch('/api/format' + fileQuery(filePath))
      .then((res) => res.json())
      .then((data) => setFormat(data.format || 'svg'))
  }, [filePath])

  async function choose(next) {
    if (next === format) return
    setFormat(next)
    await fetch('/api/format', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { format: next })),
    })
  }

  return (
    <div className="formatToggle">
      <div
        className={'formatOption' + (format === 'svg' ? ' active' : '')}
        onClick={() => choose('svg')}
      >
        SVG
      </div>
      <div
        className={'formatOption' + (format === 'pdf' ? ' active' : '')}
        onClick={() => choose('pdf')}
      >
        PDF
      </div>
    </div>
  )
}

// The actual settings controls (format toggle + LilyPond version picker),
// shared by both VersionMenu (the per-document hamburger dropdown) and
// DefaultsModal (the "File > Defaults..." dialog) - filePath present means
// "this one document," omitted means "the shared defaults for new files."
// Keeping this as one component is the point: a new setting added here
// shows up in both places automatically, instead of two copies silently
// drifting apart.
function SettingsFields({ filePath }) {
  const [versions, setVersions] = useState([])
  const [active, setActive] = useState('')
  const [expanded, setExpanded] = useState(false)
  const [addingPath, setAddingPath] = useState(null) // null = hidden, string = the typed-path fallback is showing
  const [error, setError] = useState('')

  useEffect(() => {
    fetch('/api/lilypond' + fileQuery(filePath))
      .then((res) => res.json())
      .then((data) => {
        setVersions(data.versions || [])
        setActive(data.active || '')
      })
  }, [filePath])

  // Clicking a version applies it immediately and collapses the list back
  // to the closed select box, like a normal <select> - no separate confirm
  // step. It does NOT close the hamburger menu itself: picking a version is
  // one administrative task among possibly others in that menu, not a
  // reason to dismiss it. The switch and rebuild happen in the background
  // on the server; this doesn't wait for that to finish.
  async function selectActive(path) {
    setError('')
    const res = await fetch('/api/lilypond/active', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { path })),
    })
    if (!res.ok) {
      setError(await res.text())
      return
    }
    setExpanded(false)
  }

  async function addPath(path) {
    if (!path.trim()) {
      setError('Enter a path to a lilypond executable')
      return
    }
    setError('')
    const res = await fetch('/api/lilypond/add', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { path: path.trim() })),
    })
    if (!res.ok) {
      setError(await res.text())
      return
    }
    setAddingPath(null)
    setExpanded(false)
  }

  async function findAnother() {
    setError('')
    // Inside the Wails desktop shell this is a real native dialog; a plain
    // browser tab can't get a path back from one (see OpenFileModal's
    // comment), so it falls back to a typed path instead.
    const selectBinary = window.go?.main?.App?.SelectLilypondBinary
    if (!selectBinary) {
      setAddingPath('')
      return
    }
    try {
      const path = await selectBinary()
      if (path) await addPath(path)
    } catch (err) {
      setError(err.message || String(err))
    }
  }

  const activeLabel = versions.find((v) => v.path === active)?.label || active || '(none)'

  return (
    <>
      <FormatToggle filePath={filePath} />
      {/* A select-style chooser, but not a native <select>: a native one's
          OS-rendered option popup can emit a mousedown that the
          outside-click-closes listener (see DocumentMenu's effect) treats
          as "outside," closing the menu before the selection actually takes
          - the native popup isn't really part of the page's normal DOM
          click path. This closed/expanded box reproduces the same
          interaction (click to open a list, click an option to choose and
          close) entirely in normal DOM elements. */}
      <div className="selectBoxWrap">
        <div className="selectBox" onClick={() => setExpanded((v) => !v)}>
          <span className="selectBoxLabel">{activeLabel}</span>
          <span className="selectBoxArrow">▾</span>
        </div>
        {expanded && (
          <div className="versionList">
            {versions.map((v) => (
              <div
                key={v.path}
                className={'versionOption' + (v.path === active ? ' active' : '')}
                onClick={() => selectActive(v.path)}
                title={v.path}
              >
                {v.label}
              </div>
            ))}
            {addingPath === null && (
              <div className="versionOption" onClick={findAnother}>
                Find another LilyPond version
              </div>
            )}
          </div>
        )}
      </div>
      {addingPath !== null && (
        <div className="modalRow">
          <input
            type="text"
            autoFocus
            value={addingPath}
            onChange={(e) => setAddingPath(e.target.value)}
            placeholder="path/to/lilypond.exe"
          />
          <button type="button" onClick={() => addPath(addingPath)}>
            Add
          </button>
        </div>
      )}
      {error && <div className="modalError">{error}</div>}
      <PublishField filePath={filePath} />
      <ZoomField filePath={filePath} />
      <PagingField filePath={filePath} />
    </>
  )
}

// Where "publish now" (see below) copies this file's most recently
// rendered output - a folder, not a specific filename, since the
// published name is just the source's own base name plus whatever
// extension the current format produces (see score.publish on the Go
// side). filePath present/absent (per-document vs. the Defaults dialog)
// works exactly like the rest of SettingsFields: same fetch/save logic,
// just an optional ?file=/"file" - "publish now" itself only makes sense
// for one specific document, so that button only renders when filePath
// is given.
function PublishField({ filePath }) {
  const [path, setPath] = useState('')
  const [error, setError] = useState('')
  const [justPublished, setJustPublished] = useState(false)

  useEffect(() => {
    fetch('/api/publish' + fileQuery(filePath))
      .then((res) => res.json())
      .then((data) => setPath(data.path || ''))
  }, [filePath])

  async function save(newPath) {
    setError('')
    const res = await fetch('/api/publish', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { path: newPath })),
    })
    if (!res.ok) {
      setError(await res.text())
    }
  }

  async function browse() {
    setError('')
    // Inside the Wails desktop shell this is a real native dialog; a plain
    // browser tab can't get a path back from one (see OpenFileModal's
    // comment) - the field is already a plain text input either way, so
    // there's no separate typed-path fallback needed here like the
    // LilyPond picker has.
    const selectDir = window.go?.main?.App?.SelectPublishDir
    if (!selectDir) return
    try {
      const dir = await selectDir()
      if (dir) {
        setPath(dir)
        await save(dir)
      }
    } catch (err) {
      setError(err.message || String(err))
    }
  }

  async function publishNow() {
    setError('')
    setJustPublished(false)
    beginPublishing()
    let res
    try {
      res = await fetch('/api/publish/run', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ file: filePath }),
      })
    } finally {
      endPublishing()
    }
    if (!res.ok) {
      setError(await res.text())
      return
    }
    setJustPublished(true)
  }

  return (
    <div className="publishField">
      <div className="fieldLabel">Publish to</div>
      <div className="modalRow">
        <input
          type="text"
          value={path}
          onChange={(e) => {
            setPath(e.target.value)
            setJustPublished(false)
          }}
          onBlur={() => save(path)}
          placeholder="path\to\folder"
        />
        <button type="button" onClick={browse} title="Choose a folder">
          Browse...
        </button>
      </div>
      {filePath && (
        <button type="button" onClick={publishNow} disabled={!path}>
          {justPublished ? 'Published' : 'Publish now'}
        </button>
      )}
      {error && <div className="modalError">{error}</div>}
    </div>
  )
}

// Zoom/stretch-to-fit are pure view state - they don't rebuild or touch
// anything on the Go side besides where they're persisted (see
// docSettings.Zoom) - same dual-mode filePath present/absent pattern as
// everything else in SettingsFields. The percentage input is disabled
// (not hidden) while stretch-to-fit is checked, so the last-used zoom
// value stays visible and ready to go back to rather than disappearing.
function ZoomField({ filePath }) {
  const [zoom, setZoom] = useState(100)
  const [stretchToFit, setStretchToFit] = useState(false)

  useEffect(() => {
    fetch('/api/zoom' + fileQuery(filePath))
      .then((res) => res.json())
      .then((data) => {
        setZoom(data.zoom || 100)
        setStretchToFit(!!data.stretchToFit)
      })
  }, [filePath])

  async function save(nextZoom, nextStretch) {
    await fetch('/api/zoom', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { zoom: nextZoom, stretchToFit: nextStretch })),
    })
  }

  function changeZoom(next) {
    const clamped = Math.min(400, Math.max(25, next || 100))
    setZoom(clamped)
    save(clamped, stretchToFit)
  }

  function toggleStretch() {
    const next = !stretchToFit
    setStretchToFit(next)
    save(zoom, next)
  }

  return (
    <div className="zoomField">
      <div className="fieldLabel">Zoom</div>
      <div className="modalRow">
        <input
          type="range"
          min="25"
          max="400"
          step="5"
          value={zoom}
          disabled={stretchToFit}
          onChange={(e) => changeZoom(Number(e.target.value))}
        />
        <input
          type="number"
          className="zoomNumber"
          min="25"
          max="400"
          value={zoom}
          disabled={stretchToFit}
          onChange={(e) => setZoom(Number(e.target.value))}
          onBlur={(e) => changeZoom(Number(e.target.value))}
        />
        <span className="zoomPercent">%</span>
      </div>
      <label className="checkboxRow">
        <input type="checkbox" checked={stretchToFit} onChange={toggleStretch} />
        Stretch to fit
      </label>
    </div>
  )
}

// Vertical/horizontal paging, with the odd/even page-turn setting for
// horizontal (https://github.com/skelterjohn/relily/issues/1) - same
// dual-mode filePath present/absent pattern, pure view state like
// ZoomField right above. The "page turn after" toggle only renders in
// horizontal mode, since it's meaningless (nothing to pair into spreads)
// in vertical mode.
function PagingField({ filePath }) {
  const [paging, setPaging] = useState('vertical')
  const [pageTurnAfter, setPageTurnAfter] = useState('odd')

  useEffect(() => {
    fetch('/api/paging' + fileQuery(filePath))
      .then((res) => res.json())
      .then((data) => {
        setPaging(data.paging || 'vertical')
        setPageTurnAfter(data.pageTurnAfter || 'odd')
      })
  }, [filePath])

  async function save(nextPaging, nextTurnAfter) {
    await fetch('/api/paging', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(withFile(filePath, { paging: nextPaging, pageTurnAfter: nextTurnAfter })),
    })
  }

  function choosePaging(next) {
    if (next === paging) return
    setPaging(next)
    save(next, pageTurnAfter)
  }

  function chooseTurnAfter(next) {
    if (next === pageTurnAfter) return
    setPageTurnAfter(next)
    save(paging, next)
  }

  return (
    <div className="zoomField">
      <div className="fieldLabel">Paging</div>
      <div className="formatToggle">
        <div
          className={'formatOption' + (paging === 'vertical' ? ' active' : '')}
          onClick={() => choosePaging('vertical')}
        >
          Vertical
        </div>
        <div
          className={'formatOption' + (paging === 'horizontal' ? ' active' : '')}
          onClick={() => choosePaging('horizontal')}
        >
          Horizontal
        </div>
      </div>
      {paging === 'horizontal' && (
        <>
          <div className="fieldLabel">Page turn after</div>
          <div className="formatToggle">
            <div
              className={'formatOption' + (pageTurnAfter === 'odd' ? ' active' : '')}
              onClick={() => chooseTurnAfter('odd')}
              title="A lone page 1, then pairs: 2-3, 4-5, ..."
            >
              Odd
            </div>
            <div
              className={'formatOption' + (pageTurnAfter === 'even' ? ' active' : '')}
              onClick={() => chooseTurnAfter('even')}
              title="Pairs from the start: 1-2, 3-4, ..."
            >
              Even
            </div>
          </div>
        </>
      )}
    </div>
  )
}

function VersionMenu({ filePath, onToggle }) {
  return (
    <div className="dropdown">
      <div className="hamburger" onClick={onToggle} title="Document settings">
        ☰
      </div>
      <SettingsFields filePath={filePath} />
    </div>
  )
}

// Opened from the native "File > Defaults..." menu item (see app.go and
// the menu:defaults listener in App). Same SettingsFields as the
// per-document dropdown, just without a filePath - so it reads and writes
// the shared defaults new files start from, rather than one file's own
// setting - plus "apply to all," which isn't meaningful in the
// per-document context at all (a file can't apply its own setting to
// itself).
function DefaultsModal({ onClose }) {
  async function applyToAll() {
    await fetch('/api/defaults/apply-all', { method: 'POST' })
    onClose()
  }

  return (
    <div className="modalOverlay" onClick={onClose}>
      <div className="modal defaultsModal" onClick={(e) => e.stopPropagation()}>
        <div className="modalTitle">Defaults for new files</div>
        <SettingsFields />
        <div className="modalActions">
          <button type="button" onClick={applyToAll}>
            Apply to all open files
          </button>
          <button type="button" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </div>
  )
}

// Opened from "Help > About relily..." (HelpMenu, or the native menu on
// macOS - see app.go's Menu() and the menu:about listener in App).
function AboutModal({ onClose }) {
  return (
    <div className="modalOverlay" onClick={onClose}>
      <div className="modal aboutModal" onClick={(e) => e.stopPropagation()}>
        <div className="modalTitle">
          <img className="aboutLogo" src="/logo.svg" alt="" />
          relily
        </div>
        <p>
          A fast feedback loop for editing LilyPond files: watch one or more .ly files, rebuild
          on change, and live-refresh the sheet music. Not an editor - edit with whatever tool
          you want, and relily just handles the render-and-refresh loop so you don't have to
          switch windows to see the result.
        </p>
        <div className="modalActions">
          <button type="button" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </div>
  )
}

// The app-wide blocking modal for any publish in flight (see
// beginPublishing/endPublishing and App's own publishing state) - no
// onClick on the overlay, unlike every other modal here: there's
// nothing to dismiss or cancel, it's reporting progress on work already
// running, and it closes itself the instant that work finishes.
function PublishingModal() {
  return (
    <div className="modalOverlay">
      <div className="modal publishingModal">
        <span className="tabSpinner publishingSpinner" />
        <div className="modalTitle">Publishing…</div>
      </div>
    </div>
  )
}

function toVSCodeURI(href) {
  const m = href.match(/^textedit:\/\/(.+):(\d+):(\d+):(\d+)$/)
  if (!m) return null
  const [, path, line, col] = m
  return `vscode://file/${path}:${line}:${col}`
}
