// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import AppKit

/// The saved address remains in effect until Save. A probe only requests the
/// public status endpoint and can never start a service or change its settings.
@MainActor
final class ConnectionWindow: NSWindowController, NSWindowDelegate, NSTextFieldDelegate {
    private let current: Dashboard
    private let locked: Bool
    private let connection = NSTextField(labelWithString: "")
    private let indicator = NSImageView()
    private let spinner = NSProgressIndicator()
    private let symbol = NSImageView()
    private let message = NSTextField(wrappingLabelWithString: "")
    private let port = NSTextField()
    private lazy var reset = NSButton(title: "Reset to \(Dashboard.defaultPort)", target: self,
                                      action: #selector(useDefault))
    private lazy var test = NSButton(title: "Test Connection", target: self, action: #selector(testConnection))
    private lazy var save = NSButton(title: "Save", target: self, action: #selector(apply))
    private var probe: Task<Void, Never>?
    private enum ProbeResult { case untested, connected(IndexStatus), offline, incompatible }
    private var result = ProbeResult.untested
    var onSave: ((Dashboard, IndexStatus?) -> Void)?
    var onClose: (() -> Void)?

    init(dashboard: Dashboard, locked: Bool) {
        current = dashboard
        self.locked = locked
        let panel = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 456, height: 316),
                             styleMask: [.titled, .closable, .fullSizeContentView],
                             backing: .buffered, defer: false)
        panel.title = "CyberData Connection"
        panel.titleVisibility = .hidden
        panel.titlebarAppearsTransparent = true
        panel.isReleasedWhenClosed = false
        super.init(window: panel)
        panel.delegate = self
        assemble(in: panel.contentView!)
        panel.initialFirstResponder = locked ? test : port
        panel.center()
        update(status: nil, offline: false)
        render()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError() }

    func present() {
        NSApp.activate(ignoringOtherApps: true)
        showWindow(nil)
        if !locked { port.selectText(nil) }
    }

    func update(status: IndexStatus?, offline: Bool) {
        let ready = status != nil
        let label = ready ? "Connected" : (offline ? "Offline" : "Checking")
        connection.stringValue = "\(label)  ·  \(current.address)"
        indicator.image = NSImage(systemSymbolName: ready ? "checkmark.circle.fill" :
            (offline ? "exclamationmark.circle.fill" : "clock"), accessibilityDescription: nil)
        indicator.contentTintColor = ready ? .systemGreen : (offline ? .systemOrange : .secondaryLabelColor)
    }

    private func assemble(in content: NSView) {
        let title = NSTextField(labelWithString: "Local connection")
        title.font = .systemFont(ofSize: 20, weight: .semibold)
        let icon = NSImageView(image: NSApp.applicationIconImage)
        icon.setAccessibilityElement(false)
        icon.imageScaling = .scaleProportionallyUpOrDown
        connection.textColor = .secondaryLabelColor
        connection.font = .monospacedDigitSystemFont(ofSize: 13, weight: .regular)
        let status = NSStackView(views: [indicator, connection])
        status.spacing = 5
        let identity = NSStackView(views: [title, status])
        identity.orientation = .vertical
        identity.alignment = .leading
        identity.spacing = 4
        let header = NSStackView(views: [icon, identity])
        header.spacing = 10

        let group = NSBox()
        group.boxType = .custom
        group.titlePosition = .noTitle
        group.contentViewMargins = .zero
        group.cornerRadius = 10
        group.fillColor = .controlBackgroundColor
        group.borderColor = .separatorColor
        group.borderWidth = 1
        let host = NSTextField(labelWithString: "This Mac")
        let address = NSTextField(labelWithString: Dashboard.host)
        address.font = .monospacedSystemFont(ofSize: 13, weight: .regular)
        address.textColor = .secondaryLabelColor
        let divider = NSBox()
        divider.boxType = .separator
        let label = NSTextField(labelWithString: "Dashboard port")
        port.stringValue = String(current.port)
        port.identifier = .init("port")
        port.alignment = .right
        port.font = .monospacedSystemFont(ofSize: 14, weight: .regular)
        port.controlSize = .large
        port.delegate = self
        port.isEnabled = !locked
        port.setAccessibilityLabel(label.stringValue)
        port.setAccessibilityHelp("Enter a number from 1 to 65535.")
        reset.identifier = .init("reset")
        reset.controlSize = .small
        reset.toolTip = "Restore port \(Dashboard.defaultPort)"
        reset.isHidden = locked
        let fields = group.contentView!
        for view in [host, address, divider, label, port, reset] {
            view.translatesAutoresizingMaskIntoConstraints = false
            fields.addSubview(view)
        }

        spinner.style = .spinning
        spinner.controlSize = .small
        spinner.isDisplayedWhenStopped = false
        message.font = .systemFont(ofSize: 12)
        message.identifier = .init("feedback")
        message.textColor = .secondaryLabelColor
        message.setAccessibilityLabel("Connection details")
        let cancel = NSButton(title: locked ? "Done" : "Cancel", target: self, action: #selector(dismiss))
        cancel.identifier = .init("cancel")
        cancel.keyEquivalent = "\u{1b}"
        if locked { test.keyEquivalent = "\r" }
        save.isHidden = locked
        save.identifier = .init("save")
        test.identifier = .init("test")
        let actions = NSStackView(views: [test, NSView(), cancel, save])
        actions.spacing = 8
        for view in [header, group, spinner, symbol, message, actions] {
            view.translatesAutoresizingMaskIntoConstraints = false
            content.addSubview(view)
        }
        NSLayoutConstraint.activate([
            icon.widthAnchor.constraint(equalToConstant: 56), icon.heightAnchor.constraint(equalToConstant: 56),
            header.topAnchor.constraint(equalTo: content.topAnchor, constant: 30),
            header.leadingAnchor.constraint(equalTo: content.leadingAnchor, constant: 20),
            group.topAnchor.constraint(equalTo: header.bottomAnchor, constant: 18),
            group.leadingAnchor.constraint(equalTo: content.leadingAnchor, constant: 24),
            group.trailingAnchor.constraint(equalTo: content.trailingAnchor, constant: -24),
            group.heightAnchor.constraint(equalToConstant: 100),
            host.leadingAnchor.constraint(equalTo: fields.leadingAnchor, constant: 16),
            host.topAnchor.constraint(equalTo: fields.topAnchor, constant: 14),
            address.centerYAnchor.constraint(equalTo: host.centerYAnchor),
            address.trailingAnchor.constraint(equalTo: fields.trailingAnchor, constant: -16),
            divider.leadingAnchor.constraint(equalTo: host.leadingAnchor),
            divider.trailingAnchor.constraint(equalTo: address.trailingAnchor),
            divider.topAnchor.constraint(equalTo: fields.topAnchor, constant: 45),
            label.leadingAnchor.constraint(equalTo: host.leadingAnchor),
            label.centerYAnchor.constraint(equalTo: port.centerYAnchor),
            port.centerYAnchor.constraint(equalTo: fields.bottomAnchor, constant: -27),
            port.trailingAnchor.constraint(equalTo: address.trailingAnchor),
            port.widthAnchor.constraint(equalToConstant: 89),
            reset.centerYAnchor.constraint(equalTo: port.centerYAnchor),
            reset.trailingAnchor.constraint(equalTo: port.leadingAnchor, constant: -10),
            symbol.leadingAnchor.constraint(equalTo: group.leadingAnchor),
            symbol.widthAnchor.constraint(equalToConstant: 16),
            symbol.heightAnchor.constraint(equalToConstant: 16),
            symbol.topAnchor.constraint(equalTo: group.bottomAnchor, constant: 12),
            spinner.centerXAnchor.constraint(equalTo: symbol.centerXAnchor),
            spinner.centerYAnchor.constraint(equalTo: symbol.centerYAnchor),
            message.topAnchor.constraint(equalTo: symbol.topAnchor),
            message.leadingAnchor.constraint(equalTo: symbol.trailingAnchor, constant: 6),
            message.trailingAnchor.constraint(equalTo: group.trailingAnchor),
            actions.leadingAnchor.constraint(equalTo: group.leadingAnchor),
            actions.trailingAnchor.constraint(equalTo: group.trailingAnchor),
            actions.bottomAnchor.constraint(equalTo: content.bottomAnchor, constant: -20),
            save.widthAnchor.constraint(greaterThanOrEqualToConstant: 78)
        ])
    }

    private var candidate: Dashboard? {
        let text = port.stringValue
        guard (1...5).contains(text.count), text.allSatisfy({ $0.isASCII && $0.isNumber }),
              let value = Int(text) else { return nil }
        return Dashboard(port: value)
    }

    private func render() {
        reset.isEnabled = candidate?.port != Dashboard.defaultPort
        test.isEnabled = candidate != nil && probe == nil
        save.isEnabled = test.isEnabled && candidate?.port != current.port && !locked
        save.title = "Save"
        save.keyEquivalent = locked ? "" : "\r"
        symbol.isHidden = probe != nil
        if probe != nil {
            spinner.startAnimation(nil)
            message.stringValue = "Checking CyberData on port \(port.stringValue)…"
            return
        }
        spinner.stopAnimation(nil)
        guard let candidate else {
            feedback("Enter a port number from 1 to 65535.", "exclamationmark.circle.fill", .systemRed)
            return
        }
        switch result {
        case .untested:
            let hint = locked ? "To change ports, close this window and stop the local service."
                : "CyberData connects only to services on this Mac."
            feedback(hint, "info.circle", .secondaryLabelColor)
        case .connected(let service):
            let pdf = service.pdfReaderAvailable.map { $0 ? " · PDF rendering available" : " · PDF text only" } ?? ""
            feedback("CyberData responded on port \(candidate.port).\n\(service.inventory)\(pdf)",
                     "checkmark.circle.fill", .systemGreen)
        case .offline:
            if save.isEnabled {
                save.title = "Save Offline"
                // A failed check must not turn a second Return into implicit consent.
                save.keyEquivalent = ""
            }
            let hint = save.isEnabled ? "Save offline to start a local service here later." : "Check the service and try again."
            feedback("No response on port \(candidate.port). \(hint)", "exclamationmark.triangle.fill", .systemOrange)
        case .incompatible:
            save.isEnabled = false
            feedback("Port \(candidate.port) did not return CyberData status. Check the service or choose another port.",
                     "exclamationmark.triangle.fill", .systemOrange)
        }
    }

    private func feedback(_ text: String, _ name: String, _ color: NSColor) {
        symbol.image = NSImage(systemSymbolName: name, accessibilityDescription: nil)
        symbol.contentTintColor = color
        message.stringValue = text
    }

    func controlTextDidChange(_ notification: Notification) { edited() }

    private func edited() {
        probe?.cancel()
        probe = nil
        result = .untested
        render()
    }

    @objc private func dismiss() { close() }
    @objc private func useDefault() {
        port.stringValue = String(Dashboard.defaultPort)
        edited()
        port.selectText(nil)
    }

    @objc private func testConnection() { check(saveWhenConnected: false) }
    @objc private func apply() {
        guard let candidate, save.isEnabled else { return }
        switch result {
        case .untested: check(saveWhenConnected: true)
        case .connected(let status): commit(candidate, status)
        case .offline: commit(candidate, nil)
        case .incompatible: break
        }
    }

    private func check(saveWhenConnected: Bool) {
        guard let draft = candidate, probe == nil else { return }
        probe = Task { [weak self] in
            let response: ProbeResult
            do {
                response = .connected(try await draft.status())
            } catch is URLError {
                response = .offline
            } catch {
                response = .incompatible
            }
            guard let self, !Task.isCancelled, self.candidate?.port == draft.port else { return }
            self.probe = nil
            self.result = response
            self.render()
            if saveWhenConnected, case .connected(let status) = response { self.commit(draft, status) }
        }
        render()
    }

    private func commit(_ target: Dashboard, _ status: IndexStatus?) {
        onSave?(target, status)
        close()
    }

    func windowWillClose(_ notification: Notification) {
        probe?.cancel()
        onClose?()
    }
}
