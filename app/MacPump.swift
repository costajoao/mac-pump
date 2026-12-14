// MacPump, the menu bar app for mac-pump: free space, the cleanup plan, past cleanups, and a
// button to clean now. It holds no cleanup logic: it draws what `mac-pump scan --json`
// reports and runs `mac-pump clean`. The mac-pump binary is argument 1.
import AppKit
import Charts
import Combine
import SwiftUI
import UserNotifications

// MARK: - What `mac-pump scan --json` prints. Sizes are bytes.

struct Report: Decodable {
    struct Row: Decodable, Identifiable {
        let name: String, about: String, size: Int64, run: Bool, note: String
        var id: String { name }
    }
    struct Sized: Decodable, Identifiable {
        let path: String, size: Int64
        var id: String { path }
    }
    struct Day: Decodable, Identifiable {
        let day: String, free: Int64
        var id: String { day }
    }
    struct Cleanup: Decodable, Identifiable {
        let time: Date, before: Int64, after: Int64
        var id: Date { time }
    }
    let version: String
    let free: Int64, total: Int64, low: Int64
    // Go writes an empty list as null.
    let history: [Day]?, plan: [Row]?, consumers: [Sized]?, cleanups: [Cleanup]?, findings: [String]?
    let partial: Bool? // true when nothing was measured: no plan, folders or findings
    let settings: Settings?
    let updateAvailable: String? // a newer version, or empty

    enum CodingKeys: String, CodingKey {
        case version, free, total, low, history, plan, consumers, cleanups, findings, partial, settings
        case updateAvailable = "update_available"
    }
}

// What `mac-pump config set` can change.
struct Settings: Decodable {
    struct Cleaner: Decodable, Identifiable {
        let name: String, about: String, enabled: Bool
        var id: String { name }
    }
    let lowDiskGB: Int, worktrees: Bool
    let autoUpdate: Bool?
    let cleaners: [Cleaner]?
    enum CodingKeys: String, CodingKey {
        case lowDiskGB = "low_disk_gb", worktrees, cleaners
        case autoUpdate = "auto_update"
    }
}

func decodeReport(_ data: Data) -> Report? {
    let decoder = JSONDecoder()
    decoder.dateDecodingStrategy = .iso8601
    return try? decoder.decode(Report.self, from: data)
}

func bytes(_ n: Int64) -> String {
    let f = ByteCountFormatter()
    f.countStyle = .file
    f.allowsNonnumericFormatting = false // "0 KB", not "Zero KB"
    return f.string(fromByteCount: n)
}

// MARK: - State shared by the menu and the window

final class Model: ObservableObject {
    let cli: String
    // Replaced by the self-check, so that it touches no real log, setting or notification.
    var log = NSHomeDirectory() + "/Library/Logs/mac-pump.log"
    var told = UserDefaults.standard.string(forKey: "announced") // the version last announced
    var remember: (String) -> Void = { UserDefaults.standard.set($0, forKey: "announced") }
    var announce: (_ version: String, _ willInstall: Bool) -> Void = Model.notify

    init(cli: String = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "/opt/homebrew/bin/mac-pump") {
        self.cli = cli
    }
    @Published var report: Report?
    @Published var settings: Settings?
    @Published var tab = 0 // 0 is the overview
    // The plan shows its first five rows until asked for more. Kept here and not as @State in
    // the view: @State is a macro in the macOS 27 SDK, and Homebrew's build cannot load it.
    @Published var wholePlan = false
    @Published var update = "" // a newer version that can be installed, or empty
    @Published var updating = false
    var afterUpdate: () -> Void = {}

    // Looks for a new release (the CLI does the network call), then announces it once.
    func checkForUpdate() {
        run(["update", "--check"]) { _, _ in
            self.run(["scan", "--json", "--quick"]) { out, _ in self.noteUpdate(decodeReport(out)) }
        }
    }

    func noteUpdate(_ report: Report?) {
        guard let report else { return }
        update = report.updateAvailable ?? ""
        guard !update.isEmpty, told != update else { return }
        told = update
        remember(update)
        announce(update, report.settings?.autoUpdate == true)
    }

    static func notify(version: String, willInstall: Bool) {
        guard Bundle.main.bundleIdentifier != nil else { return } // notifications need the app bundle
        let center = UNUserNotificationCenter.current()
        center.requestAuthorization(options: [.alert]) { granted, _ in
            guard granted else { return }
            let note = UNMutableNotificationContent()
            note.title = "MacPump \(version) is available"
            note.body = willInstall ? "It will be installed at the next scheduled cleanup."
                                    : "Open MacPump and choose Update Now."
            center.add(UNNotificationRequest(identifier: version, content: note, trigger: nil))
        }
    }

    // The hourly tick: mac-pump itself decides whether a cleanup is due, and installs an
    // update when that is turned on. Output goes to ~/Library/Logs/mac-pump.log.
    func scheduledClean() {
        if cleaning { return }
        run(["clean", "--scheduled"], log: log) { _, _ in
            self.afterUpdate()
            self.run(["scan", "--json", "--quick"]) { out, _ in self.noteUpdate(decodeReport(out)) }
        }
    }

    // Registers the login item again, which stops this copy and starts the installed one.
    // The answer only arrives here when that did not happen.
    func reinstall() {
        run(["app", "install"]) { _, _ in
            self.problem = "MacPump was updated but could not restart. Run `mac-pump app install` in a terminal."
        }
    }

    func installUpdate() {
        if updating { return }
        updating = true
        run(["update"]) { _, status in
            self.updating = false
            self.problem = status == 0 ? nil : "The update did not finish. Run `mac-pump update` in a terminal to see why."
            self.afterUpdate()
        }
    }
    @Published var loading = false
    @Published var cleaning = false
    @Published var problem: String?

    // Measuring takes a minute or two, so what is already known is shown first
    // and the measured parts fill in behind it. A report from before stays up meanwhile.
    func reload() {
        if loading { return }
        loading = true
        if report == nil {
            run(["scan", "--json", "--quick"]) { out, _ in
                if self.report == nil { self.report = decodeReport(out) }
                self.noteUpdate(self.report)
                if self.settings == nil { self.settings = self.report?.settings }
            }
        }
        run(["scan", "--json"]) { out, _ in
            self.loading = false
            if let report = decodeReport(out) {
                self.report = report
                self.settings = report.settings
                self.noteUpdate(report)
                self.problem = nil
            } else {
                self.problem = "MacPump could not read the report. Run `mac-pump scan` in a terminal to see why."
            }
        }
    }

    // Changes one setting through the CLI, which validates it, then reads the settings back.
    func set(_ key: String, _ value: String) {
        run(["config", "set", key, value]) { _, status in
            self.problem = status == 0 ? nil : "Could not change \(key). Run `mac-pump config` in a terminal to check the config file."
            self.run(["scan", "--json", "--quick"]) { out, _ in
                if let settings = decodeReport(out)?.settings { self.settings = settings }
            }
        }
    }

    func clean() {
        if cleaning { return }
        cleaning = true
        run(["clean"]) { _, status in
            self.cleaning = false
            self.problem = status == 0 ? nil : "The cleanup ended with an error. Run `mac-pump clean` in a terminal to see it."
            self.reload()
        }
    }

    // Runs mac-pump off the main thread and returns what it printed on stdout.
    // With a log path, everything it prints is appended to that file instead.
    private func run(_ args: [String], log: String? = nil, done: @escaping (Data, Int32) -> Void) {
        let process = Process()
        let pipe = Pipe()
        process.executableURL = URL(fileURLWithPath: cli)
        process.arguments = args
        process.standardOutput = pipe
        process.standardError = FileHandle.nullDevice
        if let log {
            FileManager.default.createFile(atPath: log, contents: nil) // keeps a file that is already there
            if let file = FileHandle(forWritingAtPath: log) {
                file.seekToEndOfFile()
                process.standardOutput = file
                process.standardError = file
                try? pipe.fileHandleForWriting.close() // nothing will write to it
            }
        }
        DispatchQueue.global().async {
            var out = Data()
            var status: Int32 = -1
            if (try? process.run()) != nil {
                out = pipe.fileHandleForReading.readDataToEndOfFile()
                process.waitUntilExit()
                status = process.terminationStatus
            }
            DispatchQueue.main.async { done(out, status) }
        }
    }
}

// MARK: - The window

struct Card<Content: View>: View {
    let title: String
    @ViewBuilder let content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(title).font(.headline)
            content
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 12).fill(Color(nsColor: .controlBackgroundColor)))
    }
}

struct Meter: View {
    let fraction: Double
    let color: Color
    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                Capsule().fill(Color.primary.opacity(0.1))
                Capsule().fill(color).frame(width: max(6, geo.size.width * min(max(fraction, 0), 1)))
            }
        }
    }
}

struct MainView: View {
    @ObservedObject var model: Model
    var body: some View {
        TabView(selection: $model.tab) {
            ReportView(model: model).tabItem { Text("Overview") }.tag(0)
            SettingsView(model: model).tabItem { Text("Settings") }.tag(1)
            AboutView(model: model).tabItem { Text("About") }.tag(2)
        }
        .padding(.top, 8)
        .frame(minWidth: 640, minHeight: 520)
    }
}

struct AboutView: View {
    @ObservedObject var model: Model
    let config = NSHomeDirectory() + "/.config/mac-pump/config.json"
    let site = "https://github.com/costajoao/mac-pump"

    var body: some View {
        ScrollView {
            VStack(spacing: 14) {
                VStack(spacing: 8) {
                    Image(nsImage: NSApp.applicationIconImage)
                        .resizable().frame(width: 112, height: 112)
                        .accessibilityHidden(true)
                    Text("MacPump").font(.system(size: 30, weight: .semibold, design: .rounded)).padding(.top, 6)
                    Text(model.report.map { "Version \($0.version)" } ?? "Version unknown")
                        .font(.callout).monospacedDigit()
                        .padding(.horizontal, 10).padding(.vertical, 3)
                        .background(Capsule().fill(Color.primary.opacity(0.08)))
                    Text("Keeps a developer Mac from filling up.").foregroundStyle(.secondary)
                }
                .padding(.vertical, 22)

                HStack(spacing: 10) {
                    Link("GitHub", destination: URL(string: site)!)
                    Link("Release Notes", destination: URL(string: site + "/releases")!)
                    Link("Report an Issue", destination: URL(string: site + "/issues/new")!)
                }
                .buttonStyle(.bordered)

                Card(title: "On this Mac") {
                    fact("Command line", model.cli)
                    Divider()
                    HStack {
                        fact("Settings file", config.replacingOccurrences(of: NSHomeDirectory(), with: "~"))
                        Button("Show in Finder") {
                            NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: config)])
                        }
                        .disabled(!FileManager.default.fileExists(atPath: config))
                    }
                    Divider()
                    fact("License", "MIT, open source")
                }
            }
            .padding(18)
        }
    }

    func fact(_ name: String, _ value: String) -> some View {
        HStack {
            Text(name)
            Spacer()
            Text(value).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle).textSelection(.enabled)
        }
    }
}

// Built from the same cards as the overview, so both tabs share margins and spacing.
struct SettingsView: View {
    @ObservedObject var model: Model

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                if let problem = model.problem {
                    Label(problem, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                }
                if let s = model.settings {
                    Card(title: "Disk") {
                        Stepper("Run the low-disk cleaners under \(s.lowDiskGB) GB free",
                                value: Binding(get: { s.lowDiskGB }, set: { model.set("low_disk_gb", String($0)) }),
                                in: 5...500, step: 5)
                    }
                    Card(title: "Updates") {
                        row("Install new versions automatically",
                            "You are always told when a new version is out. Automatic installs need Homebrew.",
                            Binding(get: { s.autoUpdate == true }, set: { model.set("auto_update", String($0)) }))
                    }
                    Card(title: "Git") {
                        row("Remove merged, clean, idle git worktrees",
                            "The folders to search are set as worktrees.roots in ~/.config/mac-pump/config.json.",
                            Binding(get: { s.worktrees }, set: { model.set("worktrees.enabled", String($0)) }))
                    }
                    Card(title: "Cleaners") {
                        ForEach(s.cleaners ?? []) { c in
                            row(c.about, c.name,
                                Binding(get: { c.enabled }, set: { model.set("disable." + c.name, String(!$0)) }))
                        }
                    }
                } else {
                    ProgressView().frame(maxWidth: .infinity, minHeight: 200)
                }
            }
            .padding(18)
        }
    }

    func row(_ title: String, _ detail: String, _ isOn: Binding<Bool>) -> some View {
        HStack {
            VStack(alignment: .leading, spacing: 1) {
                Text(title)
                Text(detail).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            Toggle(title, isOn: isOn).labelsHidden().toggleStyle(.switch)
        }
    }
}

// What the next cleanup removes comes first, then what it keeps; the largest first in each.
func planOrder(_ rows: [Report.Row]) -> [Report.Row] {
    rows.sorted { $0.run != $1.run ? $0.run : $0.size > $1.size }
}

struct ReportView: View {
    @ObservedObject var model: Model
    @State private var probe = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                if let problem = model.problem {
                    Label(problem, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                }
                if !model.update.isEmpty {
                    HStack {
                        Label("MacPump \(model.update) is available", systemImage: "arrow.down.circle.fill")
                        Spacer()
                        if model.updating { ProgressView().controlSize(.small) }
                        Button(model.updating ? "Updating…" : "Update Now") { model.installUpdate() }
                            .disabled(model.updating)
                    }
                    .padding(12)
                    .background(RoundedRectangle(cornerRadius: 12).fill(Color.accentColor.opacity(0.18)))
                }
                if let r = model.report {
                    disk(r)
                    if let history = r.history, history.count > 1 { timeline(history, low: r.low) }
                    cleanups(r.cleanups ?? [])
                    if r.partial == true {
                        Card(title: "Next cleanup") {
                            HStack { ProgressView().controlSize(.small); Text("Measuring folders…").foregroundStyle(.secondary) }
                        }
                    } else {
                        plan(r.plan ?? [])
                        consumers(r.consumers ?? [])
                        if let findings = r.findings, !findings.isEmpty { worthALook(findings) }
                    }
                }
            }
            .padding(18)
        }
    }

    func disk(_ r: Report) -> some View {
        let color: Color = r.free < r.low ? .red : (r.free < 2 * r.low ? .orange : .green)
        let used = Double(r.total - r.free) / Double(max(r.total, 1))
        return Card(title: "Disk") {
            HStack(alignment: .firstTextBaseline) {
                Text(bytes(r.free)).font(.system(size: 34, weight: .semibold, design: .rounded))
                Text("free of \(bytes(r.total))").foregroundStyle(.secondary)
                Spacer()
                if model.loading { ProgressView().controlSize(.small) }
                Button("Refresh") { model.reload() }.disabled(model.loading)
                Button(model.cleaning ? "Cleaning…" : "Clean Now") { model.clean() }
                    .buttonStyle(.borderedProminent)
                    .disabled(model.cleaning)
            }
            Meter(fraction: used, color: color).frame(height: 12)
                .accessibilityLabel("Disk \(Int(used * 100 + 0.5)) percent used")
            Text("\(Int(used * 100 + 0.5))% used · low-disk cleaners start under \(bytes(r.low)) free")
                .font(.caption).foregroundStyle(.secondary)
        }
    }

    func timeline(_ history: [Report.Day], low: Int64) -> some View {
        Card(title: "Free space, last \(history.count) days") {
            Chart {
                ForEach(history) { d in
                    AreaMark(x: .value("Day", d.day), y: .value("Free GB", Double(d.free) / 1e9))
                        .foregroundStyle(Color.accentColor.opacity(0.2))
                    LineMark(x: .value("Day", d.day), y: .value("Free GB", Double(d.free) / 1e9))
                    PointMark(x: .value("Day", d.day), y: .value("Free GB", Double(d.free) / 1e9))
                }
                RuleMark(y: .value("Low", Double(low) / 1e9))
                    .foregroundStyle(.red.opacity(0.6))
                    .lineStyle(StrokeStyle(lineWidth: 1, dash: [4, 4]))
            }
            .chartYAxisLabel("GB free")
            .chartXAxis { AxisMarks(values: .automatic(desiredCount: 6)) }
            .frame(height: 140)
        }
    }

    func plan(_ rows: [Report.Row]) -> some View {
        let ordered = planOrder(rows)
        return Card(title: "Next cleanup") {
            ForEach(model.wholePlan ? ordered : Array(ordered.prefix(5))) { row in
                HStack(spacing: 10) {
                    Image(systemName: row.run ? "checkmark.circle.fill" : "pause.circle")
                        .foregroundStyle(row.run ? Color.green : Color.secondary)
                        .accessibilityLabel(row.run ? "Will be cleaned" : "Kept")
                    VStack(alignment: .leading, spacing: 1) {
                        Text(row.about)
                        Text((row.run ? "" : "Kept: ") + row.note).font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Text(row.size >= 0 ? bytes(row.size) : "").monospacedDigit().foregroundStyle(.secondary)
                }
            }
            if rows.count > 5 {
                Button(model.wholePlan ? "Show fewer" : "Show \(rows.count - 5) more") { model.wholePlan.toggle(); probe.toggle() }
                    .buttonStyle(.link)
            }
        }
    }

    func cleanups(_ list: [Report.Cleanup]) -> some View {
        Card(title: "Past cleanups") {
            if list.isEmpty {
                Text("None recorded yet.").foregroundStyle(.secondary)
            }
            ForEach(list.prefix(10)) { c in
                HStack {
                    Text(c.time.formatted(date: .abbreviated, time: .shortened))
                    Spacer()
                    Text("freed \(bytes(max(c.after - c.before, 0)))").monospacedDigit()
                    Text("\(bytes(c.after)) free after").monospacedDigit().foregroundStyle(.secondary)
                        .frame(width: 150, alignment: .trailing)
                }
            }
            if !list.isEmpty {
                Text("Space held by a Time Machine snapshot shows up as freed only a day later.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    func consumers(_ list: [Report.Sized]) -> some View {
        let largest = Double(max(list.first?.size ?? 1, 1))
        return Card(title: "Largest known folders") {
            ForEach(list) { c in
                HStack(spacing: 10) {
                    Text(c.path).lineLimit(1).truncationMode(.middle).frame(width: 260, alignment: .leading)
                    Meter(fraction: Double(c.size) / largest, color: .accentColor).frame(height: 8)
                    Text(bytes(c.size)).monospacedDigit().foregroundStyle(.secondary)
                        .frame(width: 80, alignment: .trailing)
                }
            }
        }
    }

    func worthALook(_ findings: [String]) -> some View {
        Card(title: "Worth a look") {
            ForEach(findings, id: \.self) { f in
                Label(f, systemImage: "exclamationmark.circle").textSelection(.enabled)
            }
        }
    }
}

// MARK: - The menu bar item

final class Bar: NSObject, NSMenuDelegate {
    let model = Model()
    let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    let launched = Bar.binary()
    var window: NSWindow?
    var measuring: AnyCancellable?
    var checks: Timer?
    var hourly: Timer?
    var restarting = false

    override init() {
        super.init()
        // A template image: macOS draws it black or white to suit the menu bar.
        item.button?.image = NSImage(systemSymbolName: "internaldrive.fill", accessibilityDescription: "MacPump")
        let menu = NSMenu()
        menu.delegate = self
        item.menu = menu
        model.afterUpdate = { [weak self] in self?.restartIfReplaced() }
        // Shortly after launch and then four times a day: look for a new release, pick up one
        // that an automatic update already installed, and measure, so that the window opens
        // with numbers instead of waiting a minute or two for them.
        checks = Timer.scheduledTimer(withTimeInterval: 6 * 3600, repeats: true) { [weak self] _ in
            self?.restartIfReplaced()
            self?.model.checkForUpdate()
            self?.model.reload()
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + 30) { [weak self] in
            self?.model.checkForUpdate()
            self?.model.reload()
        }
        hourly = Timer.scheduledTimer(withTimeInterval: 3600, repeats: true) { [weak self] _ in
            self?.model.scheduledClean()
        }
    }

    // Where this program's file really is, and when it was written.
    static func binary() -> (path: String, written: Date?) {
        let path = URL(fileURLWithPath: CommandLine.arguments[0]).resolvingSymlinksInPath().path
        return (path, (try? FileManager.default.attributesOfItem(atPath: path))?[.modificationDate] as? Date)
    }

    // An upgrade replaced the file: exit with an error so launchd starts the new one.
    // macOS ties a login item to the binary it had at login and refuses to start a replaced
    // one, so exiting to be restarted would lose the icon. mac-pump registers the item again.
    func restartIfReplaced() {
        let now = Bar.binary()
        guard !restarting, now.written != nil, now.path != launched.path || now.written != launched.written else { return }
        guard ProcessInfo.processInfo.environment["XPC_SERVICE_NAME"] == "com.github.costajoao.mac-pump.app" else { exit(1) } // not the login item: just stop
        restarting = true
        model.reinstall()
    }

    // Rebuilt on every open, so the numbers are never stale and nothing polls.
    func menuNeedsUpdate(_ menu: NSMenu) {
        restartIfReplaced()
        menu.removeAllItems()
        menu.addItem(withTitle: freeSpace(), action: nil, keyEquivalent: "")
        menu.addItem(withTitle: lastCleanup(), action: nil, keyEquivalent: "")
        menu.addItem(.separator())
        menu.addItem(withTitle: "Open MacPump", action: #selector(open), keyEquivalent: "").target = self
        if model.cleaning {
            menu.addItem(withTitle: "Cleaning…", action: nil, keyEquivalent: "")
        } else {
            menu.addItem(withTitle: "Clean Now", action: #selector(clean), keyEquivalent: "").target = self
        }
        if !model.update.isEmpty {
            menu.addItem(withTitle: model.updating ? "Updating…" : "Update to \(model.update)",
                         action: model.updating ? nil : #selector(installUpdate), keyEquivalent: "").target = self
        }
        menu.addItem(.separator())
        menu.addItem(withTitle: "Quit", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
    }

    func freeSpace() -> String {
        let keys: Set<URLResourceKey> = [.volumeAvailableCapacityKey, .volumeTotalCapacityKey]
        guard let v = try? URL(fileURLWithPath: NSHomeDirectory()).resourceValues(forKeys: keys),
              let free = v.volumeAvailableCapacity, let total = v.volumeTotalCapacity
        else { return "Free space unknown" }
        return "\(bytes(Int64(free))) free of \(bytes(Int64(total)))"
    }

    func lastCleanup() -> String {
        let stamp = NSHomeDirectory() + "/.config/mac-pump/last-run"
        guard let date = (try? FileManager.default.attributesOfItem(atPath: stamp))?[.modificationDate] as? Date
        else { return "No cleanup yet" }
        return "Last cleanup " + RelativeDateTimeFormatter().localizedString(for: date, relativeTo: Date())
    }

    @objc func clean() { model.clean() }
    @objc func installUpdate() { model.installUpdate() }

    @objc func open() {
        if window == nil {
            let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 720, height: 760),
                             styleMask: [.titled, .closable, .miniaturizable, .resizable],
                             backing: .buffered, defer: false)
            w.title = "MacPump"
            w.isReleasedWhenClosed = false
            w.contentViewController = NSHostingController(rootView: MainView(model: model))
            w.setContentSize(NSSize(width: 720, height: 760))
            w.center()
            window = w
            // macOS permission prompts during measuring push the window behind other apps,
            // so it floats while measuring and comes back to the front when that ends.
            measuring = model.$loading.sink { [weak self] loading in
                guard let w = self?.window else { return }
                w.level = loading ? .floating : .normal
                if !loading, w.isVisible { w.orderFrontRegardless() }
            }
        }
        if window?.isVisible != true { model.tab = 0 } // a reopened window starts on the overview
        model.reload()
        NSApp.activate(ignoringOtherApps: true)
        window?.makeKeyAndOrderFront(nil)
    }
}

// Drives the model against a stand-in for mac-pump that records how it was called, and
// returns what went wrong. Covers what no one sees happen: the hourly cleanup, the
// announcement of a new version, and Update Now.
func checkModel() -> [String] {
    let dir = NSTemporaryDirectory() + "mac-pump-check-\(getpid())"
    let stub = dir + "/mac-pump"
    try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
    defer { try? FileManager.default.removeItem(atPath: dir) }
    let script = """
        #!/bin/sh
        echo "$*" >> "$0.calls"
        case "$1" in
        scan) cat "$0.json" ;;
        clean) echo cleaned ;;
        update) [ "$2" = --check ] || exit "$(cat "$0.status")" ;;
        app) exit 1 ;;
        esac
        """
    func put(_ text: String, _ suffix: String) { try? text.write(toFile: stub + suffix, atomically: true, encoding: .utf8) }
    func report(_ update: String) -> String {
        #"{"version":"1.0.0","free":1,"total":2,"low":1,"update_available":"\#(update)","#
            + #""settings":{"low_disk_gb":40,"worktrees":true,"auto_update":true}}"#
    }
    put(script, "")
    put(report("9.9.9"), ".json")
    put("0", ".status")
    try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stub)

    let model = Model(cli: stub)
    model.log = dir + "/log"
    model.told = nil
    model.remember = { _ in }
    var notes: [String] = []
    var restarts = 0
    model.announce = { version, willInstall in notes.append("\(version) \(willInstall)") }
    model.afterUpdate = { restarts += 1 }

    var failed: [String] = []
    let rows = #"[{"name":"kept-big","about":"","size":9,"run":false,"note":""},{"name":"small","about":"","size":1,"run":true,"note":""},"#
        + #"{"name":"big","about":"","size":5,"run":true,"note":""}]"#
    let order = planOrder((try? JSONDecoder().decode([Report.Row].self, from: Data(rows.utf8))) ?? []).map(\.name)
    if order != ["big", "small", "kept-big"] { failed.append("the plan lists what will be cleaned first, largest first: got \(order)") }
    func calls() -> [String] {
        ((try? String(contentsOfFile: stub + ".calls", encoding: .utf8)) ?? "").split(separator: "\n").map(String.init)
    }
    // The model answers on the main queue, so the run loop turns until the calls are in.
    func expect(_ what: String, calls want: [String], anyOrder: Bool = false, _ rest: () -> Bool = { true }) {
        let end = Date().addingTimeInterval(10)
        func same() -> Bool { anyOrder ? calls().sorted() == want.sorted() : calls() == want }
        while (!same() || !rest()) && Date() < end { RunLoop.main.run(until: Date().addingTimeInterval(0.02)) }
        if !same() { failed.append("\(what): mac-pump was called with \(calls()), want \(want)") } else if !rest() { failed.append(what) }
    }

    var want = ["clean --scheduled", "scan --json --quick"]
    model.scheduledClean()
    expect("the hourly cleanup logs, then announces the new version once", calls: want) {
        (try? String(contentsOfFile: model.log, encoding: .utf8)) == "cleaned\n"
            && restarts == 1 && model.update == "9.9.9" && notes == ["9.9.9 true"]
    }
    model.cleaning = true
    model.scheduledClean()
    model.cleaning = false
    expect("no hourly cleanup while a cleanup is running", calls: want)

    want += ["update --check", "scan --json --quick"]
    model.checkForUpdate()
    expect("a version already announced is not announced again", calls: want) { notes.count == 1 }
    put(report("9.9.10"), ".json")
    want += ["update --check", "scan --json --quick"]
    model.checkForUpdate()
    expect("a newer version is announced", calls: want) { notes.last == "9.9.10 true" && notes.count == 2 }

    want.append("update")
    model.installUpdate()
    expect("Update Now runs the update and picks up the new binary", calls: want) {
        !model.updating && model.problem == nil && restarts == 2
    }
    put("1", ".status")
    want.append("update")
    model.installUpdate()
    expect("a failed update is reported", calls: want) { !model.updating && model.problem != nil }

    // The two measurements run side by side, so either may be recorded first.
    want += ["scan --json --quick", "scan --json"]
    model.reload()
    expect("measuring in the background fills the report", calls: want, anyOrder: true) {
        !model.loading && model.report?.version == "1.0.0" && model.settings?.lowDiskGB == 40
    }
    want = calls()

    model.problem = nil
    want.append("app install")
    model.reinstall()
    expect("a restart that did not happen is reported", calls: want) { model.problem?.contains("app install") == true }
    return failed
}

// Self-check for CI: `MacPump --check <mac-pump>` exits 0 when the report that mac-pump
// prints decodes here, so the two programs cannot drift apart unnoticed, and when the
// model calls mac-pump as expected.
if CommandLine.arguments.count > 2, CommandLine.arguments[1] == "--check" {
    let process = Process()
    let pipe = Pipe()
    process.executableURL = URL(fileURLWithPath: CommandLine.arguments[2])
    process.arguments = ["scan", "--json", "--quick"]
    process.standardOutput = pipe
    var ok = false
    if (try? process.run()) != nil {
        let report = decodeReport(pipe.fileHandleForReading.readDataToEndOfFile())
        ok = report?.partial == true && !(report?.settings?.cleaners ?? []).isEmpty
    }
    print(ok ? "ok: the report decodes" : "FAILED: the report does not decode")
    let failed = checkModel()
    for line in failed { print("FAILED: " + line) }
    if failed.isEmpty { print("ok: the hourly cleanup, the update notice, Update Now, the restart and background measuring") }
    exit(ok && failed.isEmpty ? 0 : 1)
}

// One icon only: a new copy asks any older one to quit. A clean quit is not restarted by launchd.
for other in NSWorkspace.shared.runningApplications
where other.processIdentifier != getpid() && ["MacPump", "mac-pump-bar"].contains(other.executableURL?.lastPathComponent ?? "") { // the second is the name before 0.7
    other.terminate()
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory) // no Dock icon
let bar = Bar()
app.run()
