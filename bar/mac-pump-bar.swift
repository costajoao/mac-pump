// Menu bar item for mac-pump: free space, the last cleanup, and shortcuts to the CLI.
// It holds no logic of its own; every action runs the mac-pump binary given as argument 1.
import AppKit

final class Bar: NSObject, NSMenuDelegate {
    let cli = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "/opt/homebrew/bin/mac-pump"
    let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)

    override init() {
        super.init()
        // A template image: macOS draws it black or white to suit the menu bar.
        item.button?.image = NSImage(systemSymbolName: "internaldrive", accessibilityDescription: "mac-pump")
        let menu = NSMenu()
        menu.delegate = self
        item.menu = menu
    }

    // Rebuilt on every open, so the numbers are never stale and nothing polls.
    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        menu.addItem(withTitle: freeSpace(), action: nil, keyEquivalent: "")
        menu.addItem(withTitle: lastCleanup(), action: nil, keyEquivalent: "")
        menu.addItem(.separator())
        add(menu, "Open Report", #selector(report))
        add(menu, "Preview Cleanup", #selector(preview))
        add(menu, "Clean Now", #selector(clean))
        menu.addItem(.separator())
        menu.addItem(withTitle: "Quit", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
    }

    func add(_ menu: NSMenu, _ title: String, _ action: Selector) {
        menu.addItem(withTitle: title, action: action, keyEquivalent: "").target = self
    }

    func freeSpace() -> String {
        let keys: Set<URLResourceKey> = [.volumeAvailableCapacityKey, .volumeTotalCapacityKey]
        guard let v = try? URL(fileURLWithPath: NSHomeDirectory()).resourceValues(forKeys: keys),
              let free = v.volumeAvailableCapacity, let total = v.volumeTotalCapacity
        else { return "Free space unknown" }
        let f = ByteCountFormatter()
        return "\(f.string(fromByteCount: Int64(free))) free of \(f.string(fromByteCount: Int64(total)))"
    }

    func lastCleanup() -> String {
        let stamp = NSHomeDirectory() + "/.config/mac-pump/last-run"
        guard let date = (try? FileManager.default.attributesOfItem(atPath: stamp))?[.modificationDate] as? Date
        else { return "No cleanup yet" }
        return "Last cleanup " + RelativeDateTimeFormatter().localizedString(for: date, relativeTo: Date())
    }

    @objc func report() { run("scan") }
    @objc func preview() { run("clean --dry-run") }
    @objc func clean() { run("clean") }

    // Opens a Terminal window through a .command file, which needs no Automation permission.
    func run(_ args: String) {
        let script = FileManager.default.temporaryDirectory.appendingPathComponent("mac-pump.command")
        let quoted = "'" + cli.replacingOccurrences(of: "'", with: "'\\''") + "'"
        do {
            try "#!/bin/sh\n\(quoted) \(args)\n".write(to: script, atomically: true, encoding: .utf8)
            try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: script.path)
            NSWorkspace.shared.open(script)
        } catch {
            NSLog("mac-pump-bar: %@", error.localizedDescription)
        }
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory) // no Dock icon
let bar = Bar()
app.run()
