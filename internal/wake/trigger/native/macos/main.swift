import AppKit
import CoreGraphics
import Foundation
import Network

struct Request: Decodable {
    let version: Int
    let request: UInt64
    let launch: Bool
    let terminate: Bool
    let snapshot: Bool
    let unlock: Bool?
    let wake: Bool?
    let network: Bool?
}

final class Listener: NSObject {
    private let workspace = NSWorkspace.shared
    private let writer = DispatchQueue(label: "agent-wake.system.output")
    private let slots = DispatchSemaphore(value: 128)
    private var sequence: UInt64 = 0
    private var launchObserver: NSObjectProtocol?
    private var terminateObserver: NSObjectProtocol?
    private var forwardLaunch = false
    private var launchTimes: [pid_t: Date] = [:]
    private var forwardUnlock = false
    private var wakeObserver: NSObjectProtocol?
    private var networkMonitor: NWPathMonitor?
    private var networkOnline: Bool?

    private func networkChanged(_ online: Bool) {
        let restored = networkOnline == false && online
        networkOnline = online
        if restored {
            emit("observation", [
                "event": "network.online",
                "instance": UUID().uuidString,
                "observed_at": Date().timeIntervalSince1970,
            ])
        }
    }

    @objc private func unlocked(_ note: Notification) {
        emit("observation", [
            "event": "session.unlock",
            "session": String(getuid()),
            "instance": UUID().uuidString,
            "observed_at": Date().timeIntervalSince1970,
        ])
    }

    private func emit(_ kind: String, _ fields: [String: Any] = [:]) {
        guard slots.wait(timeout: .now()) == .success else {
            fputs("system listener output queue overflow\n", stderr)
            _exit(1)
        }
        sequence += 1
        var message = fields
        message["version"] = 1
        message["sequence"] = sequence
        message["kind"] = kind
        guard var data = try? JSONSerialization.data(withJSONObject: message), data.count < 64 << 10 else {
            fputs("system listener could not encode output\n", stderr)
            _exit(1)
        }
        data.append(10)
        let line = data
        writer.async {
            defer { self.slots.signal() }
            do {
                try FileHandle.standardOutput.write(contentsOf: line)
            } catch {
                _exit(1)
            }
        }
    }

    private func application(_ note: Notification) -> NSRunningApplication? {
        note.userInfo?[NSWorkspace.applicationUserInfoKey] as? NSRunningApplication
    }

    private func report(_ kind: String, _ event: String, _ app: NSRunningApplication,
                        _ launched: Date?, request: UInt64 = 0) {
        guard let bundleID = app.bundleIdentifier else { return }
        guard let launched = launched else {
            emit("fault", ["reason": "application notification omitted its launch time"])
            return
        }
        emit(kind, [
            "request": request,
            "event": event,
            "bundle_id": bundleID,
            "pid": app.processIdentifier,
            "launched_at": launched.timeIntervalSince1970,
            "observed_at": Date().timeIntervalSince1970,
        ])
    }

    func apply(_ request: Request) {
        guard request.version == 1, request.request > 0 else { _exit(1) }
        guard !(request.launch || request.terminate || request.unlock == true || request.wake == true) ||
                CGSessionCopyCurrentDictionary() != nil else {
            emit("fault", ["reason": "no WindowServer session; run the service as a GUI LaunchAgent"])
            return
        }
        forwardLaunch = request.launch
        let center = workspace.notificationCenter
        // Exit handling tracks launch dates in case AppKit omits them on termination.
        if (request.launch || request.terminate) && launchObserver == nil {
            launchObserver = center.addObserver(forName: NSWorkspace.didLaunchApplicationNotification,
                                                object: nil, queue: .main) { note in
                guard let app = self.application(note), app.bundleIdentifier != nil else { return }
                if self.terminateObserver != nil {
                    self.launchTimes[app.processIdentifier] = app.launchDate
                }
                if self.forwardLaunch {
                    self.report("observation", "application.launch", app, app.launchDate)
                }
            }
        }
        if request.terminate && terminateObserver == nil {
            terminateObserver = center.addObserver(forName: NSWorkspace.didTerminateApplicationNotification,
                                                   object: nil, queue: .main) { note in
                guard let app = self.application(note) else { return }
                let previous = self.launchTimes.removeValue(forKey: app.processIdentifier)
                self.report("observation", "application.terminate", app, app.launchDate ?? previous)
            }
            for app in workspace.runningApplications where app.bundleIdentifier != nil {
                launchTimes[app.processIdentifier] = app.launchDate
            }
        } else if !request.terminate, let observer = terminateObserver {
            center.removeObserver(observer)
            terminateObserver = nil
            launchTimes.removeAll()
        }
        if !request.launch && !request.terminate, let observer = launchObserver {
            center.removeObserver(observer)
            launchObserver = nil
        }
        let distributed = DistributedNotificationCenter.default()
        let unlockName = Notification.Name("com.apple.screenIsUnlocked")
        if request.unlock == true && !forwardUnlock {
            distributed.addObserver(self, selector: #selector(unlocked(_:)), name: unlockName,
                                    object: nil, suspensionBehavior: .deliverImmediately)
        } else if request.unlock != true && forwardUnlock {
            distributed.removeObserver(self, name: unlockName, object: nil)
        }
        forwardUnlock = request.unlock == true
        if request.wake == true && wakeObserver == nil {
            wakeObserver = center.addObserver(forName: NSWorkspace.didWakeNotification,
                                               object: nil, queue: .main) { _ in
                self.emit("observation", [
                    "event": "system.wake",
                    "instance": UUID().uuidString,
                    "observed_at": Date().timeIntervalSince1970,
                ])
            }
        } else if request.wake != true, let observer = wakeObserver {
            center.removeObserver(observer)
            wakeObserver = nil
        }
        if request.network == true && networkMonitor == nil {
            let monitor = NWPathMonitor()
            networkMonitor = monitor
            networkOnline = nil
            monitor.pathUpdateHandler = { [weak self, weak monitor] path in
                guard let self = self, let monitor = monitor, self.networkMonitor === monitor else { return }
                self.networkChanged(path.status == .satisfied)
            }
            monitor.start(queue: .main)
        } else if request.network != true, let monitor = networkMonitor {
            monitor.cancel()
            networkMonitor = nil
            networkOnline = nil
        }
        if request.snapshot {
            for app in workspace.runningApplications {
                guard let launched = app.launchDate else { continue }
                report("snapshot", "application.launch", app, launched, request: request.request)
            }
        }
        emit("ready", ["request": request.request])
    }
}

let listener = Listener()
DispatchQueue.global().async {
    let decoder = JSONDecoder()
    while let line = readLine() {
        guard line.utf8.count < 4096,
              let request = try? decoder.decode(Request.self, from: Data(line.utf8)) else { _exit(1) }
        DispatchQueue.main.sync { listener.apply(request) }
    }
    _exit(0)
}
RunLoop.main.run()
