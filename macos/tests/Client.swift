// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import Foundation

@main
enum ClientChecks {
    static func main() async throws {
        precondition(Dashboard(port: 0) == nil && Dashboard(port: 65536) == nil)
        let dashboard = Dashboard(port: Int(CommandLine.arguments[1])!)!
        precondition(dashboard.url("#activity").absoluteString == "http://\(dashboard.address)/#activity")
        let status = try await dashboard.status()
        precondition(status.totalFiles == 42 && status.folderCount == 1)
        precondition(status.activeScans == 1 && status.headline == "Scanning folders")
        precondition(status.nextScanAt == 1_900_000_000_000)
        try await dashboard.perform(.pause(true, minutes: 60))
        let paused = try await dashboard.status()
        precondition(paused.indexingPaused && paused.headline == "Indexing paused")
        precondition(paused.schedule.hasPrefix("Resumes"))
        try await dashboard.perform(.pause(false))
        try await dashboard.perform(.scan)
        try await dashboard.perform(.retry)
        try await dashboard.perform(.reconnect("r_docs"))
        let permJSON = Data(#"{"status":"degraded","indexing_paused":false,"total_files":1,"queue":{"queued":0,"leased":0,"dead":0},"roots":[{"root_id":"r_docs","label":"Documents","health":"offline","offline_reason":"root_permission_denied"}]}"#.utf8)
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let permStatus = try decoder.decode(IndexStatus.self, from: permJSON)
        precondition(permStatus.headline == "Folder permission needed" && permStatus.roots?.first?.needsPermission == true)
        let mountJSON = Data(#"{"status":"degraded","indexing_paused":false,"total_files":1,"queue":{"queued":0,"leased":0,"dead":0},"roots":[{"root_id":"r_drive","label":"Drive","health":"offline","offline_reason":"mount_changed"}]}"#.utf8)
        let mountStatus = try decoder.decode(IndexStatus.self, from: mountJSON)
        precondition(mountStatus.headline == "Folder needs reconnect" && mountStatus.roots?.first?.needsReconnect == true)
        do {
            try await dashboard.perform(.retry)
            fatalError("redirect was accepted")
        } catch Dashboard.Failure.rejected(307) {}
        do {
            try await dashboard.perform(.scan)
            fatalError("missing session was accepted")
        } catch Dashboard.Failure.invalidSession {}
    }
}
