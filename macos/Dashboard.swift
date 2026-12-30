// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import Foundation

struct IndexStatus: Decodable, Sendable {
    struct Root: Decodable, Sendable {
        let rootId: String?
        let label: String?
        let absolutePath: String?
        let health: String
        let offlineReason: String?

        var isOffline: Bool { health == "offline" }
        var needsPermission: Bool { isOffline && offlineReason == "root_permission_denied" }
        var needsReconnect: Bool { isOffline && offlineReason == "mount_changed" }
    }
    struct Queue: Decodable, Sendable { let queued, leased, dead: Int }

    let status: String
    let indexingPaused: Bool
    let totalFiles: Int
    let queue: Queue
    let roots: [Root]?
    let activeScans: Int?
    let nextScanAt: Int64?
    let resumeAt: Int64?
    let pdfReaderAvailable: Bool?

    var inventory: String {
        let files = totalFiles == 1 ? "1 file" : "\(totalFiles.formatted()) files"
        let folders = folderCount == 1 ? "1 folder" : "\(folderCount.formatted()) folders"
        return files + " · " + folders
    }

    var folderCount: Int { roots?.count ?? 0 }

    var headline: String {
        if indexingPaused { return "Indexing paused" }
        if (activeScans ?? 0) > 0 { return "Scanning folders" }
        if queue.leased > 0 { return "Indexing" }
        if queue.dead > 0 { return "Jobs need attention" }
        if roots?.contains(where: { $0.needsPermission }) == true { return "Folder permission needed" }
        if roots?.contains(where: { $0.needsReconnect }) == true { return "Folder needs reconnect" }
        if roots?.contains(where: { $0.isOffline }) == true { return "Folder unavailable" }
        if folderCount == 0 { return "Add a folder to begin" }
        if queue.queued > 0 { return "Waiting to index" }
        if status == "degraded" { return "Limited functionality" }
        return "Ready"
    }

    var schedule: String {
        if indexingPaused, let resumeAt {
            let date = Date(timeIntervalSince1970: Double(resumeAt) / 1000)
            return "Resumes  " + date.formatted(.dateTime.weekday(.abbreviated).hour().minute())
        }
        if indexingPaused { return "Schedules resume with indexing" }
        guard folderCount > 0, let nextScanAt else { return "No upcoming scans" }
        let date = Date(timeIntervalSince1970: Double(nextScanAt) / 1000)
        return "Next scan  " + date.formatted(.dateTime.weekday(.abbreviated).hour().minute())
    }
}

enum JobAction: Sendable {
    case pause(Bool, minutes: Int? = nil), scan, retry, reconnect(String)

    var endpoint: String {
        switch self {
        case .pause: "api/indexing/pause"
        case .scan: "api/indexing/scan"
        case .retry: "api/indexing/retry-dead"
        case .reconnect(let rootId):
            "api/folders/\(rootId.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? rootId)/reconnect"
        }
    }

    var progress: String {
        switch self {
        case .pause(true, _): "Pausing indexing…"
        case .pause(false, _): "Resuming indexing…"
        case .scan: "Requesting scans…"
        case .retry: "Requeuing failed jobs…"
        case .reconnect: "Reconnecting folder…"
        }
    }
}

// Operator requests must stay on the selected loopback origin, including redirects.
private final class LocalOnly: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
                    completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

struct Dashboard: Sendable {
    enum Failure: LocalizedError {
        case invalidSession, rejected(Int)
        var errorDescription: String? {
            switch self {
            case .invalidSession: "Couldn’t get an operator session. Check the dashboard port and try again."
            case .rejected(let code): "The service returned HTTP \(code). Refresh status or check Activity in the dashboard."
            }
        }
    }

    private static let session: URLSession = {
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 5
        config.timeoutIntervalForResource = 8
        config.httpCookieStorage = nil
        config.urlCredentialStorage = nil
        config.urlCache = nil
        return URLSession(configuration: config, delegate: LocalOnly(), delegateQueue: nil)
    }()

    static let defaultPort = 8766
    static let host = "127.0.0.1"
    let port: Int
    var address: String { "\(Self.host):\(port)" }

    init?(port: Int) {
        guard (1...65535).contains(port) else { return nil }
        self.port = port
    }

    func url(_ path: String) -> URL { URL(string: "http://\(address)/\(path)")! }

    private func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let (data, response) = try await Self.session.data(for: request)
        guard let http = response as? HTTPURLResponse else { throw URLError(.badServerResponse) }
        guard (200...299).contains(http.statusCode) else { throw Failure.rejected(http.statusCode) }
        return (data, http)
    }

    func status() async throws -> IndexStatus {
        let (data, _) = try await send(URLRequest(url: url("api/status")))
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(IndexStatus.self, from: data)
    }

    func perform(_ action: JobAction) async throws {
        // A fresh session per action also handles a daemon restart between polls.
        struct Session: Decodable { let csrf_token: String }
        let sessionURL = url("api/session")
        let (data, response) = try await send(URLRequest(url: sessionURL))
        guard let token = try? JSONDecoder().decode(Session.self, from: data).csrf_token,
              !token.isEmpty, let header = response.value(forHTTPHeaderField: "Set-Cookie"),
              let cookie = HTTPCookie.cookies(withResponseHeaderFields: ["Set-Cookie": header], for: sessionURL)
                .first(where: { $0.name == "cyberdata_session" && !$0.value.isEmpty })
        else { throw Failure.invalidSession }

        var request = URLRequest(url: url(action.endpoint))
        request.httpMethod = "POST"
        request.allHTTPHeaderFields = HTTPCookie.requestHeaderFields(with: [cookie])
        request.setValue(token, forHTTPHeaderField: "X-CyberData-CSRF")
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        if case .pause(let paused, let minutes) = action {
            struct Pause: Encodable { let paused: Bool; let minutes: Int? }
            request.httpBody = try JSONEncoder().encode(Pause(paused: paused, minutes: minutes))
        } else {
            request.httpBody = Data("{}".utf8)
        }
        _ = try await send(request)
    }
}
