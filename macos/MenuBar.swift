// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import AppKit
import ServiceManagement

@main
@MainActor
final class MenuBar: NSObject, NSApplicationDelegate, NSMenuDelegate {
    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        let controller = MenuBar()
        app.delegate = controller
        withExtendedLifetime(controller) { app.run() }
    }

    private let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    private let menu = NSMenu()
    private let headline = NSMenuItem(), counts = NSMenuItem(), jobs = NSMenuItem(), schedule = NSMenuItem()
    private let folderAccess = NSMenuItem()
    private let pause = NSMenuItem(), timed = NSMenuItem(), scan = NSMenuItem(), retry = NSMenuItem()
    private let refresh = NSMenuItem(), connection = NSMenuItem(), login = NSMenuItem()
    private let serviceAction = NSMenuItem(), quitAction = NSMenuItem()
    private let local = LocalService()
    private var settings: ConnectionWindow?
    private var starting = false, quitting = false, userStopped = false, shouldAutoStart = true
    private var openDashboardOnReady = false, recoveringAccess = false
    private var promptedRoots = Set<String>()
    private var links: [NSMenuItem] = []
    private var dashboard = Dashboard(port: UserDefaults.standard.integer(forKey: "DashboardPort"))
        ?? Dashboard(port: Dashboard.defaultPort)!
    private var status: IndexStatus?
    private var polling: Task<Void, Never>?
    private var pending: JobAction?
    private var offline = false

    private func setMark(_ badge: Cube.Badge) {
        let icon = NSImage(size: NSSize(width: 19, height: 19), flipped: false) { rect in
            guard let context = NSGraphicsContext.current?.cgContext else { return false }
            Cube.draw(in: context, size: rect.width, appIcon: false, badge: badge)
            return true
        }
        icon.isTemplate = true
        item.button?.image = icon
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        item.button?.setAccessibilityLabel("CyberData")

        menu.autoenablesItems = false
        menu.delegate = self
        for row in [headline, counts, jobs, schedule] {
            row.isEnabled = false
            menu.addItem(row)
        }
        add(folderAccess, "", "lock.shield", #selector(restoreFolderAccess))
        folderAccess.isHidden = true
        menu.addItem(.separator())
        for (title, symbol, view) in [
            ("Search Documents", "magnifyingglass", "search"), ("Folders", "folder", "folders"),
            ("Activity", "waveform.path.ecg", "activity"), ("Schedules", "calendar", "schedules"),
            ("AI Connect", "link", "connect"), ("Models & System", "slider.horizontal.3", "system")
        ] {
            let row = NSMenuItem()
            add(row, title, symbol, #selector(openDashboard(_:)), view == "search" ? "f" : "")
            row.representedObject = view
            links.append(row)
        }
        menu.addItem(.separator())
        add(pause, "", "pause", #selector(togglePause))
        timed.title = "Pause For"
        timed.image = NSImage(systemSymbolName: "timer", accessibilityDescription: nil)
        timed.submenu = NSMenu(title: timed.title)
        for (title, minutes) in [("15 Minutes", 15), ("1 Hour", 60), ("4 Hours", 240), ("24 Hours", 1440)] {
            let row = NSMenuItem(title: title, action: #selector(pauseFor(_:)), keyEquivalent: "")
            row.target = self
            row.tag = minutes
            timed.submenu?.addItem(row)
        }
        menu.addItem(timed)
        add(scan, "Scan All Folders", "arrow.triangle.2.circlepath", #selector(scanAll))
        add(retry, "", "arrow.clockwise.circle", #selector(retryFailed))
        menu.addItem(.separator())
        add(serviceAction, "", nil, #selector(toggleService))
        add(refresh, "", "arrow.clockwise", #selector(refreshStatus), "r")
        add(connection, "Connection…", "network", #selector(changePort), ",")
        add(login, "", nil, #selector(toggleLogin))
        menu.addItem(.separator())
        add(NSMenuItem(), "About CyberData", "info.circle", #selector(showAbout))
        add(quitAction, "", nil, #selector(quit), "q")
        item.menu = menu
        local.didExit = { [weak self] requested in self?.serviceExited(requested) }

        enableLoginByDefaultIfNeeded()
        updateLogin()
        render()
        refreshStatus()
        let timer = Timer(timeInterval: 30, target: self, selector: #selector(refreshStatus), userInfo: nil, repeats: true)
        timer.tolerance = 5
        RunLoop.main.add(timer, forMode: .common)
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(refreshStatus),
                                                          name: NSWorkspace.didWakeNotification, object: nil)
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if let snapshot = status {
            openView(snapshot.folderCount == 0 ? "folders" : "search")
        }
        return true
    }

    private func add(_ row: NSMenuItem, _ title: String, _ symbol: String?, _ action: Selector, _ key: String = "") {
        row.title = title
        row.action = action
        row.target = self
        row.keyEquivalent = key
        if let symbol { row.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil) }
        menu.addItem(row)
    }

    @objc private func showAbout() {
        NSApp.activate(ignoringOtherApps: true)
        NSApp.orderFrontStandardAboutPanel(options: [
            .credits: NSAttributedString(string: "Licensed under the Apache License, Version 2.0")
        ])
    }

    func menuWillOpen(_ menu: NSMenu) {
        updateLogin()
        refreshStatus()
    }

    // Keep the same menu items while tracking so a poll cannot move keyboard focus.
    private func render() {
        let transition = local.stopping ? "Stopping service…" : (starting ? "Starting service…" : nil)
        let state = transition ?? pending?.progress ?? status?.headline ?? (offline ? "Offline" : "Connecting…")
        headline.title = "CyberData  ·  " + state
        headline.attributedTitle = NSAttributedString(string: headline.title, attributes: [
            .font: NSFont.systemFont(ofSize: NSFont.systemFontSize, weight: .semibold)
        ])
        settings?.update(status: status, offline: offline)
        if let status {
            counts.title = status.inventory
            let q = status.queue
            var summary = [String]()
            if q.leased > 0 { summary.append("\(q.leased.formatted()) running") }
            if q.queued > 0 { summary.append("\(q.queued.formatted()) queued") }
            if q.dead > 0 { summary.append("\(q.dead.formatted()) failed") }
            jobs.title = summary.isEmpty ? "No pending jobs" : summary.joined(separator: " · ")
            schedule.title = status.activeScans == nil ? "Update the running service for new controls." : status.schedule
        } else {
            counts.title = dashboard.address
            jobs.title = offline ? (local.owned ? "Service isn’t responding." : "Start a service or check Connection.")
                                 : "Checking the local service…"
        }
        serviceAction.isHidden = !offline && !local.owned
        serviceAction.title = local.owned ? "Stop Local Service…" : "Start Local Service"
        serviceAction.image = NSImage(systemSymbolName: local.owned ? "stop.circle" : "play.circle",
                                     accessibilityDescription: nil)
        serviceAction.isEnabled = transition == nil && pending == nil && settings == nil
        quitAction.title = local.owned ? "Quit & Stop Local Service" : "Quit CyberData Menu Bar"
        schedule.isHidden = status == nil
        item.button?.toolTip = [headline.title, counts.title, jobs.title].joined(separator: "\n")
        item.button?.setAccessibilityValue(state)
        // An open draft refers to the current service. Keep mutations on that
        // service from racing a switch to a different one.
        let available = status != nil && pending == nil && transition == nil && settings == nil
        let paused = status?.indexingPaused ?? false
        let failed = status?.queue.dead ?? 0
        let offlineRoots = status?.roots?.filter(\.isOffline) ?? []
        let permRoots = offlineRoots.filter(\.needsPermission)
        let reconnectRoots = offlineRoots.filter(\.needsReconnect)
        folderAccess.isHidden = offlineRoots.isEmpty
        if !offlineRoots.isEmpty {
            if !permRoots.isEmpty {
                let first = permRoots.first?.label ?? "Folder"
                folderAccess.title = permRoots.count == 1 ? "Grant Access to \(first)…" : "Grant Folder Access (\(permRoots.count))…"
                folderAccess.image = NSImage(systemSymbolName: "lock.shield", accessibilityDescription: nil)
            } else if !reconnectRoots.isEmpty {
                let first = reconnectRoots.first?.label ?? "Folder"
                folderAccess.title = reconnectRoots.count == 1 ? "Reconnect \(first)…" : "Reconnect Folders (\(reconnectRoots.count))…"
                folderAccess.image = NSImage(systemSymbolName: "arrow.triangle.2.circlepath.circle", accessibilityDescription: nil)
            } else {
                folderAccess.title = offlineRoots.count == 1 ? "Retry Folder Access…" : "Retry Offline Folders (\(offlineRoots.count))…"
                folderAccess.image = NSImage(systemSymbolName: "folder.badge.questionmark", accessibilityDescription: nil)
            }
            folderAccess.isEnabled = available && !recoveringAccess
        }
        let needsAttention = offline || failed > 0 || !offlineRoots.isEmpty
        setMark(paused ? .paused : (needsAttention ? .attention : .none))
        for link in links {
            let legacy = status?.activeScans == nil
            link.isEnabled = status != nil && (!legacy || link.representedObject as? String == "search")
        }
        pause.title = paused ? "Resume Indexing" : "Pause Indexing"
        pause.image = NSImage(systemSymbolName: paused ? "play" : "pause", accessibilityDescription: nil)
        pause.isEnabled = available
        timed.isHidden = paused
        timed.isEnabled = available && status?.activeScans != nil
        scan.isEnabled = available && !paused && (status?.folderCount ?? 0) > 0 && status?.activeScans == 0
        retry.title = paused ? "Queue Failed Jobs for Retry" : "Retry Failed Jobs"
        if failed > 0 { retry.title += " (\(failed.formatted()))" }
        retry.isEnabled = available && failed > 0
        refresh.title = offline ? "Reconnect" : "Refresh Status"
        refresh.isEnabled = pending == nil && transition == nil
        connection.isEnabled = pending == nil && transition == nil
        connection.toolTip = "Check the local service at \(dashboard.address)"
    }

    @objc private func refreshStatus(_ sender: Any? = nil) {
        guard pending == nil, polling == nil, !local.stopping else { return }
        polling = Task {
            var snapshot = try? await dashboard.status()
            if snapshot == nil && shouldAutoStart && !userStopped && !local.owned && !starting {
                shouldAutoStart = false
                do {
                    try local.start(dashboard)
                    starting = true
                    offline = false
                    render()
                } catch {
                    starting = false
                }
            } else if snapshot != nil {
                shouldAutoStart = false
            }
            if starting && snapshot == nil {
                let deadline = ContinuousClock.now + .seconds(10)
                while !Task.isCancelled && ContinuousClock.now < deadline {
                    try? await Task.sleep(for: .milliseconds(250))
                    snapshot = try? await dashboard.status()
                    if snapshot != nil { break }
                }
            }
            guard !Task.isCancelled else { return }
            let open = openDashboardOnReady && starting
            starting = false
            openDashboardOnReady = false
            status = snapshot
            offline = snapshot == nil
            polling = nil
            render()
            if open, let snapshot { openView(snapshot.folderCount == 0 ? "folders" : "search") }
            if let snapshot { checkOfflineFolderAccess(snapshot) }
        }
    }

    @objc private func toggleService() {
        let stopping = local.owned
        if stopping {
            let alert = NSAlert()
            alert.messageText = "Stop the local service?"
            alert.informativeText = "Search, indexing and connected agents will be unavailable until you start it again. Your index and queue are saved."
            alert.addButton(withTitle: "Stop Service")
            alert.addButton(withTitle: "Cancel")
            NSApp.activate(ignoringOtherApps: true)
            guard alert.runModal() == .alertFirstButtonReturn, local.owned else { return }
            polling?.cancel()
            polling = nil
            userStopped = true
            shouldAutoStart = false
            local.stop()
            status = nil
            starting = false
            render()
            return
        }
        guard offline else { return }
        polling?.cancel()
        polling = nil
        do {
            userStopped = false
            shouldAutoStart = false
            openDashboardOnReady = true
            try local.start(dashboard)
            starting = true
            offline = false
            render()
            refreshStatus()
        } catch {
            openDashboardOnReady = false
            showError(error)
        }
    }

    private func serviceExited(_ requested: Bool) {
        if quitting {
            NSApp.terminate(nil)
            return
        }
        polling?.cancel()
        polling = nil
        starting = false
        openDashboardOnReady = false
        shouldAutoStart = false
        status = nil
        offline = true
        render()
        if !requested {
            let alert = NSAlert()
            alert.messageText = "The local service exited"
            alert.informativeText = "Check whether another CyberData service owns this index or port \(dashboard.port). Use Connection to select its port, or check access to \(local.stateDirectory.path)."
            NSApp.activate(ignoringOtherApps: true)
            alert.runModal()
        }
    }

    func applicationWillTerminate(_ notification: Notification) { local.stop() }

    private func perform(_ action: JobAction) {
        guard status != nil, pending == nil else { return }
        polling?.cancel()
        polling = nil
        pending = action
        render()
        Task {
            do {
                try await dashboard.perform(action)
            } catch {
                showError(error)
            }
            pending = nil
            render()
            refreshStatus()
        }
    }

    @objc private func togglePause() {
        if let status { perform(.pause(!status.indexingPaused)) }
    }

    @objc private func pauseFor(_ sender: NSMenuItem) { perform(.pause(true, minutes: sender.tag)) }
    @objc private func scanAll() { perform(.scan) }
    @objc private func retryFailed() { perform(.retry) }
    @objc private func quit() {
        guard local.owned else {
            NSApp.terminate(nil)
            return
        }
        // Finish the child before AppKit enters its modal termination loop.
        quitting = true
        local.stop()
        render()
    }

    @objc private func openDashboard(_ sender: NSMenuItem) {
        guard let view = sender.representedObject as? String else { return }
        openView(view)
    }

    private func openView(_ view: String) {
        if !NSWorkspace.shared.open(dashboard.url("#" + view)) {
            showError(URLError(.cannotOpenFile))
        }
    }

    @objc private func changePort() {
        if let settings {
            settings.present()
            return
        }
        let panel = ConnectionWindow(dashboard: dashboard, locked: local.owned)
        panel.onSave = { [weak self] target, snapshot in
            guard let self, !self.local.owned, self.pending == nil else { return }
            self.polling?.cancel()
            self.polling = nil
            self.dashboard = target
            self.shouldAutoStart = false
            UserDefaults.standard.set(target.port, forKey: "DashboardPort")
            self.status = snapshot
            self.offline = snapshot == nil
            self.refreshStatus()
        }
        panel.onClose = { [weak self] in
            self?.settings = nil
            self?.render()
        }
        settings = panel
        render()
        panel.present()
    }

    private var canAutoRegisterLogin: Bool {
        let path = Bundle.main.bundleURL.standardizedFileURL.path
        return !path.hasPrefix("/Volumes/") &&
            !path.hasPrefix("/private/var/folders/") &&
            !path.hasPrefix("/tmp/") &&
            !path.hasPrefix("/private/tmp/")
    }

    private func enableLoginByDefaultIfNeeded() {
        let defaults = UserDefaults.standard
        guard !defaults.bool(forKey: "LaunchAtLoginConfigured"), canAutoRegisterLogin else { return }
        let service = SMAppService.mainApp
        switch service.status {
        case .notRegistered:
            do {
                try service.register()
                defaults.set(true, forKey: "LaunchAtLoginConfigured")
            } catch {
                // Skip silent failures on unsigned or relocated dev builds.
            }
        case .enabled, .requiresApproval:
            defaults.set(true, forKey: "LaunchAtLoginConfigured")
        case .notFound:
            break
        @unknown default:
            break
        }
    }

    private func updateLogin() {
        let state = SMAppService.mainApp.status
        login.title = state == .requiresApproval ? "Approve Login Item in Settings…" : "Start CyberData at Login"
        login.state = state == .enabled ? .on : .off
    }

    @objc private func toggleLogin() {
        let service = SMAppService.mainApp
        UserDefaults.standard.set(true, forKey: "LaunchAtLoginConfigured")
        if service.status == .requiresApproval {
            SMAppService.openSystemSettingsLoginItems()
            return
        }
        login.isEnabled = false
        Task {
            defer {
                login.isEnabled = true
                updateLogin()
            }
            do {
                if service.status == .enabled {
                    try await service.unregister()
                } else {
                    try service.register()
                }
            } catch {
                showError(error)
            }
        }
    }

    private func checkOfflineFolderAccess(_ snapshot: IndexStatus) {
        let roots = snapshot.roots ?? []
        for root in roots where !root.isOffline {
            if let id = root.rootId { promptedRoots.remove(id) }
        }
        guard !recoveringAccess, settings == nil, !local.stopping, !quitting else { return }
        let actionable = roots.filter { root in
            guard let id = root.rootId, !promptedRoots.contains(id) else { return false }
            return root.needsPermission || root.needsReconnect
        }
        guard !actionable.isEmpty else { return }
        for root in actionable {
            if let id = root.rootId { promptedRoots.insert(id) }
        }
        Task { await recoverFolderAccess(actionable, interactive: false) }
    }

    @objc private func restoreFolderAccess() {
        let targets = status?.roots?.filter(\.isOffline) ?? []
        guard !targets.isEmpty, !recoveringAccess else { return }
        Task { await recoverFolderAccess(targets, interactive: true) }
    }

    nonisolated private static func probeDirectoryRead(_ path: String) async -> Bool {
        await Task.detached {
            (try? FileManager.default.contentsOfDirectory(atPath: path)) != nil
        }.value
    }

    private func recoverFolderAccess(_ roots: [IndexStatus.Root], interactive: Bool) async {
        guard !recoveringAccess, !roots.isEmpty else { return }
        recoveringAccess = true
        render()
        defer {
            recoveringAccess = false
            render()
            refreshStatus()
        }

        // First probe permission-blocked folders from CyberData.app itself so macOS
        // can present its native "Allow access" prompt when TCC is undetermined.
        var stillNeedsPermission: [IndexStatus.Root] = []
        var needsReconnect: [IndexStatus.Root] = []
        var otherOffline: [IndexStatus.Root] = []
        for root in roots {
            if root.needsPermission {
                if let path = root.absolutePath, await Self.probeDirectoryRead(path) {
                    if let id = root.rootId { try? await dashboard.perform(.reconnect(id)) }
                } else {
                    stillNeedsPermission.append(root)
                }
            } else if root.needsReconnect {
                needsReconnect.append(root)
            } else if interactive {
                otherOffline.append(root)
            }
        }

        if !stillNeedsPermission.isEmpty {
            await presentPermissionRecovery(stillNeedsPermission)
        }
        if !needsReconnect.isEmpty {
            await presentMountReconnect(needsReconnect)
        }
        if !otherOffline.isEmpty {
            var failed: [String] = []
            for root in otherOffline {
                guard let id = root.rootId else { continue }
                do {
                    try await dashboard.perform(.reconnect(id))
                } catch {
                    failed.append(root.label ?? root.absolutePath ?? id)
                }
            }
            if !failed.isEmpty {
                let alert = NSAlert()
                alert.alertStyle = .warning
                alert.messageText = failed.count == 1 ? "Couldn’t reach “\(failed[0])”" : "Some folders are still unavailable"
                alert.informativeText = "Make sure the drive or cloud folder is mounted and accessible, then try again in Folders. You don’t need to remove or re-add it."
                alert.addButton(withTitle: "Open Folders")
                alert.addButton(withTitle: "OK")
                NSApp.activate(ignoringOtherApps: true)
                if alert.runModal() == .alertFirstButtonReturn { openView("folders") }
            }
        }
    }

    private func presentPermissionRecovery(_ roots: [IndexStatus.Root]) async {
        let names = roots.map { $0.label ?? ($0.absolutePath.map { URL(fileURLWithPath: $0).lastPathComponent } ?? "Folder") }
        let paths = roots.compactMap(\.absolutePath)
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = names.count == 1
            ? "CyberData needs access to “\(names[0])”"
            : "CyberData needs access to \(names.count) folders"
        let list = paths.isEmpty ? names.joined(separator: "\n") : paths.joined(separator: "\n")
        alert.informativeText = """
        macOS blocked access to:
        \(list)

        This commonly happens after a macOS or app update. You do not need to remove or re-add your folders — allow CyberData in Privacy & Security → Files and Folders (or choose the folder below) to resume indexing and keep your existing index.
        """
        alert.addButton(withTitle: "Open Privacy Settings")
        alert.addButton(withTitle: "Choose Folder to Allow…")
        alert.addButton(withTitle: "Later")
        NSApp.activate(ignoringOtherApps: true)
        switch alert.runModal() {
        case .alertFirstButtonReturn:
            if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_FilesAndFolders") {
                NSWorkspace.shared.open(url)
            }
        case .alertSecondButtonReturn:
            let panel = NSOpenPanel()
            panel.canChooseDirectories = true
            panel.canChooseFiles = false
            panel.allowsMultipleSelection = false
            panel.prompt = "Allow Access"
            panel.message = "Confirm the folder to restore CyberData’s read access."
            if let first = paths.first {
                panel.directoryURL = URL(fileURLWithPath: first)
            }
            NSApp.activate(ignoringOtherApps: true)
            guard panel.runModal() == .OK else { return }
            for root in roots {
                guard let id = root.rootId else { continue }
                if let path = root.absolutePath, await Self.probeDirectoryRead(path) {
                    try? await dashboard.perform(.reconnect(id))
                }
            }
        default:
            break
        }
    }

    private func presentMountReconnect(_ roots: [IndexStatus.Root]) async {
        let names = roots.map { $0.label ?? "Folder" }
        let paths = roots.compactMap(\.absolutePath)
        let alert = NSAlert()
        alert.messageText = names.count == 1 ? "Reconnect “\(names[0])”?" : "Reconnect \(names.count) folders?"
        let list = paths.isEmpty ? names.joined(separator: "\n") : paths.joined(separator: "\n")
        alert.informativeText = """
        The drive or cloud storage mount changed for:
        \(list)

        This commonly happens after a macOS update, reboot or cloud drive restart. Reconnecting resumes indexing while keeping your existing search index, summaries and settings.
        """
        alert.addButton(withTitle: "Reconnect & Scan")
        alert.addButton(withTitle: "Later")
        NSApp.activate(ignoringOtherApps: true)
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        for root in roots {
            guard let id = root.rootId else { continue }
            do {
                try await dashboard.perform(.reconnect(id))
            } catch {
                showError(error)
            }
        }
    }

    private func showError(_ error: Error) {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "CyberData couldn’t complete that action"
        alert.informativeText = error.localizedDescription
        NSApp.activate(ignoringOtherApps: true)
        alert.runModal()
    }
}
