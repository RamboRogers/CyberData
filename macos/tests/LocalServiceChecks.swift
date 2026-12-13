// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import Foundation

@main
@MainActor
enum LocalServiceChecks {
    static func ready(_ dashboard: Dashboard) async throws -> IndexStatus {
        for _ in 0..<100 {
            if let status = try? await dashboard.status() { return status }
            try await Task.sleep(for: .milliseconds(100))
        }
        throw URLError(.timedOut)
    }

    static func waitForExit(_ service: LocalService) async throws {
        for _ in 0..<150 {
            if !service.owned { return }
            try await Task.sleep(for: .milliseconds(100))
        }
        throw URLError(.timedOut)
    }

    static func main() async throws {
        let args = CommandLine.arguments
        let service = LocalService(executable: URL(fileURLWithPath: args[1]))
        let dashboard = Dashboard(port: Int(args[2])!)!
        let busy = Dashboard(port: Int(args[3])!)!
        let directory = service.stateDirectory
        let database = directory.appendingPathComponent("cyberdata.db").path
        precondition(directory.path == args[4] && !FileManager.default.fileExists(atPath: database))
        precondition(ProcessInfo.processInfo.environment["CYBERDATA_SOCKET"] == directory.path + "/test.sock")

        var exits: [Bool] = []
        service.didExit = { exits.append($0) }
        try service.start(busy)
        try await waitForExit(service)
        precondition(exits == [false] && !FileManager.default.fileExists(atPath: database))

        try service.start(dashboard)
        try service.start(dashboard)
        let first = try await ready(dashboard)
        precondition(first.folderCount == 0 && first.totalFiles == 0 && !first.indexingPaused)
        precondition(FileManager.default.fileExists(atPath: database))
        precondition(FileManager.default.fileExists(atPath: directory.path + "/test.sock"))
        try await dashboard.perform(.pause(true))

        // A second instance cannot take over an index even on a different port.
        let contender = LocalService(executable: URL(fileURLWithPath: args[1]))
        try contender.start(Dashboard(port: Int(args[5])!)!)
        try await waitForExit(contender)
        contender.stop()
        let existing = try await dashboard.status()
        precondition(existing.indexingPaused && service.owned)
        service.stop()
        service.stop()
        try await waitForExit(service)
        precondition(exits == [false, true])

        try service.start(dashboard)
        let restored = try await ready(dashboard)
        precondition(restored.indexingPaused)
        // Return without stop(). The process exit must close the lifetime pipe.
        print("Local service startup, duplicate guards, pause, stop and restart passed")
    }
}
