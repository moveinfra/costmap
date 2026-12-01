// CostMap.app: a native window around the local CostMap page.
//
// The app starts the bundled `costmap` program ("costmap ui --port 0 --no-open --app"), waits for the one-time sign-in link
// it prints, and shows that page in a WKWebView. Links to other sites open in the default browser. Downloads (CSV and
// JSON exports) go to the Downloads folder. Quitting the app stops the program.
import Cocoa
import WebKit

final class AppDelegate: NSObject, NSApplicationDelegate, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate {
    private var window: NSWindow!
    private var web: WKWebView!
    private var server: Process?
    private var origin: String = ""
    private var buffer = Data()
    private var loaded = false

    func applicationDidFinishLaunching(_ notification: Notification) {
        buildMenu()
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent() // the session cookie lives only as long as this run
        web = WKWebView(frame: .zero, configuration: config)
        web.navigationDelegate = self
        web.uiDelegate = self
        web.allowsBackForwardNavigationGestures = true

        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1440, height: 900),
                          styleMask: [.titled, .closable, .miniaturizable, .resizable],
                          backing: .buffered, defer: false)
        window.title = "CostMap"
        window.minSize = NSSize(width: 760, height: 520)
        window.contentView = web
        window.center()
        window.setFrameAutosaveName("CostMapMainWindow")
        window.makeKeyAndOrderFront(nil)
        web.loadHTMLString(Self.page("Starting CostMap…"), baseURL: nil)
        startServer()
        NSApp.activate(ignoringOtherApps: true)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }

    func applicationWillTerminate(_ notification: Notification) {
        if let p = server, p.isRunning {
            p.interrupt() // SIGINT: the program shuts down cleanly and cancels a running scan
            let deadline = Date().addingTimeInterval(3)
            while p.isRunning && Date() < deadline { usleep(50_000) }
            if p.isRunning { p.terminate() }
        }
    }

    // MARK: the bundled program

    private func startServer() {
        guard let exe = Bundle.main.url(forAuxiliaryExecutable: "costmap-cli") else {
            fail("The CostMap program is missing from the app.")
            return
        }
        let p = Process()
        p.executableURL = exe
        p.arguments = ["ui", "--port", "0", "--no-open", "--app"]
        var env = ProcessInfo.processInfo.environment
        env["NO_COLOR"] = "1"
        // Apps started from the Finder get a short PATH. Add the usual places of command-line tools, so the AI
        // advisor finds the Claude Code CLI (~/.local/bin, Homebrew) as it does in a terminal.
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        let extra = ["\(home)/.local/bin", "/opt/homebrew/bin", "/usr/local/bin", "\(home)/.claude/local"]
        let current = (env["PATH"] ?? "/usr/bin:/bin:/usr/sbin:/sbin").split(separator: ":").map(String.init)
        env["PATH"] = (current + extra.filter { !current.contains($0) }).joined(separator: ":")
        p.environment = env
        let out = Pipe()
        p.standardOutput = out
        p.standardError = FileHandle.nullDevice
        out.fileHandleForReading.readabilityHandler = { [weak self] h in
            let chunk = h.availableData
            if chunk.isEmpty { h.readabilityHandler = nil; return }
            DispatchQueue.main.async { self?.consume(chunk) }
        }
        p.terminationHandler = { [weak self] proc in
            DispatchQueue.main.async {
                guard let self = self else { return }
                if !self.loaded || proc.terminationStatus != 0 {
                    self.fail("CostMap stopped (exit code \(proc.terminationStatus)). Quit and open the app again.")
                }
            }
        }
        do {
            try p.run()
            server = p
        } catch {
            fail("Could not start CostMap: \(error.localizedDescription)")
        }
    }

    // consume reads the program's output until the one-time link appears, then opens it.
    private func consume(_ chunk: Data) {
        guard !loaded else { return }
        buffer.append(chunk)
        guard let text = String(data: buffer, encoding: .utf8) else { return }
        for raw in text.split(separator: "\n") {
            let line = raw.trimmingCharacters(in: .whitespaces)
            guard line.hasPrefix("http://127.0.0.1:"), line.contains("/auth?code="),
                  let url = URL(string: line), let port = url.port else { continue }
            origin = "http://127.0.0.1:\(port)"
            loaded = true
            buffer = Data()
            web.load(URLRequest(url: url))
            return
        }
    }

    private func fail(_ message: String) {
        web.loadHTMLString(Self.page(message), baseURL: nil)
    }

    private static func page(_ message: String) -> String {
        let safe = message.replacingOccurrences(of: "&", with: "&amp;").replacingOccurrences(of: "<", with: "&lt;")
        return """
        <!doctype html><meta charset="utf-8"><style>
        body{font:15px -apple-system,system-ui,sans-serif;display:grid;place-items:center;height:100vh;margin:0;
        color:#4D5654;background:#FAFAFB}@media(prefers-color-scheme:dark){body{background:#111514;color:#B9C2BF}}
        </style><p>\(safe)</p>
        """
    }

    // MARK: navigation: the local page stays here, everything else opens in the browser

    private func isLocal(_ url: URL?) -> Bool {
        guard let u = url, let scheme = u.scheme else { return true }
        if scheme == "about" || scheme == "data" || scheme == "blob" { return true }
        guard let host = u.host, let port = u.port else { return false }
        return "\(scheme)://\(host):\(port)" == origin
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let url = navigationAction.request.url
        if navigationAction.shouldPerformDownload { decisionHandler(.download); return }
        if origin.isEmpty || isLocal(url) { decisionHandler(.allow); return }
        if let u = url, ["http", "https", "mailto"].contains(u.scheme ?? "") { NSWorkspace.shared.open(u) }
        decisionHandler(.cancel)
    }

    func webView(_ webView: WKWebView, decidePolicyFor navigationResponse: WKNavigationResponse,
                 decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        let disposition = (navigationResponse.response as? HTTPURLResponse)?
            .value(forHTTPHeaderField: "Content-Disposition") ?? ""
        if disposition.lowercased().hasPrefix("attachment") || !navigationResponse.canShowMIMEType {
            decisionHandler(.download)
        } else {
            decisionHandler(.allow)
        }
    }

    // target="_blank" links: open outside links in the browser, local ones in this window.
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for navigationAction: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let u = navigationAction.request.url {
            if isLocal(u) { webView.load(navigationAction.request) } else { NSWorkspace.shared.open(u) }
        }
        return nil
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        download.delegate = self
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        download.delegate = self
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String,
                  completionHandler: @escaping (URL?) -> Void) {
        let dir = FileManager.default.urls(for: .downloadsDirectory, in: .userDomainMask).first!
        let name = suggestedFilename.isEmpty ? "costmap-export" : suggestedFilename
        var target = dir.appendingPathComponent(name)
        let base = target.deletingPathExtension().lastPathComponent, ext = target.pathExtension
        var i = 1
        while FileManager.default.fileExists(atPath: target.path) {
            target = dir.appendingPathComponent(ext.isEmpty ? "\(base) \(i)" : "\(base) \(i).\(ext)")
            i += 1
        }
        completionHandler(target)
    }

    // JavaScript dialogs are not used by the page, but answer them natively if they ever appear.
    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        let a = NSAlert(); a.messageText = message; a.runModal(); completionHandler()
    }

    // MARK: menu (Edit gives copy and paste in text fields, e.g. the UpCloud token field)

    private func buildMenu() {
        let main = NSMenu()
        let appItem = NSMenuItem(); main.addItem(appItem)
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: "About CostMap", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Hide CostMap", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(withTitle: "Quit CostMap", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        appItem.submenu = appMenu

        let editItem = NSMenuItem(); main.addItem(editItem)
        let edit = NSMenu(title: "Edit")
        edit.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        edit.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        edit.addItem(.separator())
        edit.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        edit.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        edit.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editItem.submenu = edit

        let viewItem = NSMenuItem(); main.addItem(viewItem)
        let view = NSMenu(title: "View")
        view.addItem(withTitle: "Reload", action: #selector(reload), keyEquivalent: "r")
        view.addItem(withTitle: "Back", action: #selector(goBack), keyEquivalent: "[")
        view.addItem(withTitle: "Forward", action: #selector(goForward), keyEquivalent: "]")
        viewItem.submenu = view

        let winItem = NSMenuItem(); main.addItem(winItem)
        let win = NSMenu(title: "Window")
        win.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        win.addItem(withTitle: "Close", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        winItem.submenu = win
        NSApp.mainMenu = main
        NSApp.windowsMenu = win
    }

    @objc private func reload() { web.reload() }
    @objc private func goBack() { web.goBack() }
    @objc private func goForward() { web.goForward() }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
