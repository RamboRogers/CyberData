// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import Foundation

/// Only a process created by this instance is owned. An HTTP connection never
/// grants lifecycle control over another installation or a launchd service.
@MainActor
final class LocalService {
    private let executable: URL
    private var child: Process?
    private var lifetime: Pipe?
    private(set) var stopping = false
    var owned: Bool { child != nil }
    var didExit: ((_ requested: Bool) -> Void)?

    init(executable: URL = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/cyberdata")) {
        self.executable = executable
    }

    var stateDirectory: URL {
        let env = ProcessInfo.processInfo.environment
        if let path = env["CYBERDATA_STATE_DIR"], !path.isEmpty {
            return URL(fileURLWithPath: path, isDirectory: true)
        }
        return URL(fileURLWithPath: env["HOME"] ?? NSHomeDirectory(), isDirectory: true)
            .appendingPathComponent(".local/state/cyberdata", isDirectory: true)
    }

    func start(_ dashboard: Dashboard) throws {
        guard child == nil else { return }
        let process = Process()
        let input = Pipe()
        process.executableURL = executable
        process.arguments = ["serve", "--listen", dashboard.address, "--exit-on-stdin-close"]
        process.standardInput = input
        process.terminationHandler = { [weak self] process in
            Task { @MainActor in
                guard let self, self.child === process else { return }
                let requested = self.stopping
                self.child = nil
                self.lifetime = nil
                self.stopping = false
                self.didExit?(requested)
            }
        }
        try process.run()
        child = process
        lifetime = input
    }

    func stop() {
        guard let child, let lifetime, !stopping else { return }
        stopping = true
        // The OS closes the same pipe if the menu process is force-quit.
        do {
            try lifetime.fileHandleForWriting.close()
        } catch {
            if child.isRunning { child.terminate() }
        }
    }
}
