// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import AppKit

// Exercise real controls and asynchronous probes with no visible windows,
// saved preferences, or requests to the user's CyberData service.
@main
@MainActor
enum ConnectionChecks {
    static func controls(in view: NSView) -> [NSView] {
        [view] + view.subviews.flatMap { controls(in: $0) }
    }

    static func wait(for button: NSButton) async throws {
        for _ in 0..<100 {
            if button.isEnabled { return }
            try await Task.sleep(for: .milliseconds(100))
        }
        throw URLError(.timedOut)
    }

    static func main() async throws {
        NSApplication.shared.setActivationPolicy(.prohibited)
        let args = CommandLine.arguments
        let dashboard = Dashboard(port: Dashboard.defaultPort)!
        let panel = ConnectionWindow(dashboard: dashboard, locked: false)
        let views = controls(in: panel.window!.contentView!)
        func button(_ key: String) -> NSButton {
            views.first { $0.identifier?.rawValue == key } as! NSButton
        }
        let port = views.first { $0.identifier?.rawValue == "port" } as! NSTextField
        let feedback = views.first { $0.identifier?.rawValue == "feedback" } as! NSTextField
        let save = button("save"), test = button("test"), reset = button("reset")
        func edit(_ input: String) {
            port.stringValue = input
            panel.controlTextDidChange(Notification(name: NSControl.textDidChangeNotification, object: port))
        }

        var saved: [(Int, Bool)] = []
        panel.onSave = { saved.append(($0.port, $1 != nil)) }
        precondition(!reset.isEnabled && !save.isEnabled && test.isEnabled)
        precondition(button("cancel").keyEquivalent == "\u{1b}")
        for invalid in ["0", "65536", "", "-1", "7.5", "+1", "abc", "8 766"] {
            edit(invalid)
            precondition(!save.isEnabled && !test.isEnabled && reset.isEnabled)
        }
        for valid in ["1", "65535"] {
            edit(valid)
            precondition(save.isEnabled && test.isEnabled)
        }
        reset.performClick(nil)
        precondition(port.stringValue == "8766" && !save.isEnabled && saved.isEmpty)

        // An edit while a pending Save is checking the connection invalidates
        // the previous port and prevents that late answer from committing.
        edit(args[1])
        save.performClick(nil)
        precondition(!save.isEnabled && !test.isEnabled)
        try await Task.sleep(for: .milliseconds(50))
        edit(args[2])
        try await Task.sleep(for: .milliseconds(500))
        precondition(saved.isEmpty && save.isEnabled && !feedback.stringValue.contains(args[1]))
        test.performClick(nil)
        try await wait(for: test)
        precondition(!save.isEnabled && saved.isEmpty && feedback.stringValue.contains("status"))

        edit(args[3])
        save.performClick(nil)
        try await wait(for: test)
        precondition(save.isEnabled && save.title == "Save Offline" && save.keyEquivalent.isEmpty && saved.isEmpty)

        edit(args[1])
        test.performClick(nil)
        try await wait(for: test)
        precondition(save.isEnabled && save.keyEquivalent == "\r" && saved.isEmpty)
        precondition(feedback.stringValue.contains("PDF rendering available") && feedback.stringValue.contains("1 folder"))
        save.performClick(nil)
        precondition(saved.count == 1 && saved[0].0 == Int(args[1]) && saved[0].1)

        // The second click is required to apply a port with no running service.
        let offline = ConnectionWindow(dashboard: dashboard, locked: false)
        let offlineViews = controls(in: offline.window!.contentView!)
        let offlinePort = offlineViews.first { $0.identifier?.rawValue == "port" } as! NSTextField
        let offlineSave = offlineViews.first { $0.identifier?.rawValue == "save" } as! NSButton
        offline.onSave = { saved.append(($0.port, $1 != nil)) }
        offlinePort.stringValue = args[3]
        offline.controlTextDidChange(Notification(name: NSControl.textDidChangeNotification, object: offlinePort))
        offlineSave.performClick(nil)
        try await wait(for: offlineSave)
        precondition(saved.count == 1 && offlineSave.title == "Save Offline")
        offlineSave.performClick(nil)
        precondition(saved.count == 2 && saved[1].0 == Int(args[3]) && !saved[1].1)

        let locked = ConnectionWindow(dashboard: dashboard, locked: true)
        let lockedViews = controls(in: locked.window!.contentView!)
        let field = lockedViews.first { $0.identifier?.rawValue == "port" } as! NSTextField
        precondition(!field.isEnabled && lockedViews.first { $0.identifier?.rawValue == "save" }!.isHidden)
        locked.close()
        print("Connection window validation, stale responses, wrong ports, offline and successful tests passed")
    }
}
