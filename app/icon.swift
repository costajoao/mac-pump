// Draws the MacPump app icon and writes MacPump.iconset into the folder given as argument 1.
// Run by hand when the icon changes:
//   swift app/icon.swift /tmp/i && iconutil -c icns /tmp/i/MacPump.iconset -o app/MacPump.icns
import AppKit

func draw(_ px: Int) -> Data {
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px, bitsPerSample: 8,
                               samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                               colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    let s = CGFloat(px) / 1024 // every measure below is on a 1024 grid
    func rect(_ x: CGFloat, _ y: CGFloat, _ w: CGFloat, _ h: CGFloat) -> NSRect {
        NSRect(x: x * s, y: y * s, width: w * s, height: h * s)
    }
    // The tile: the macOS icon shape, 824 wide inside a 1024 canvas.
    let tile = NSBezierPath(roundedRect: rect(100, 100, 824, 824), xRadius: 185 * s, yRadius: 185 * s)
    NSGradient(colors: [NSColor(srgbRed: 0.27, green: 0.56, blue: 1, alpha: 1),
                        NSColor(srgbRed: 0.33, green: 0.30, blue: 0.86, alpha: 1)])!.draw(in: tile, angle: -90)
    // A disk drive: a slanted top over a front panel with five vents and a light.
    NSColor.white.setFill()
    let top = NSBezierPath()
    top.move(to: NSPoint(x: 300 * s, y: 520 * s))
    top.line(to: NSPoint(x: 724 * s, y: 520 * s))
    top.line(to: NSPoint(x: 650 * s, y: 690 * s))
    top.line(to: NSPoint(x: 374 * s, y: 690 * s))
    top.close()
    top.lineJoinStyle = .round
    top.lineWidth = 36 * s
    NSColor.white.setStroke()
    top.stroke()
    top.fill()
    NSBezierPath(roundedRect: rect(282, 330, 460, 160), xRadius: 44 * s, yRadius: 44 * s).fill()
    NSColor(srgbRed: 0.30, green: 0.40, blue: 0.92, alpha: 1).setFill()
    for i in 0..<5 {
        NSBezierPath(roundedRect: rect(340 + CGFloat(i) * 44, 380, 20, 60), xRadius: 10 * s, yRadius: 10 * s).fill()
    }
    NSBezierPath(ovalIn: rect(636, 388, 44, 44)).fill()
    NSGraphicsContext.restoreGraphicsState()
    return rep.representation(using: .png, properties: [:])!
}

let out = URL(fileURLWithPath: CommandLine.arguments[1]).appendingPathComponent("MacPump.iconset")
try FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
for size in [16, 32, 128, 256, 512] {
    try draw(size).write(to: out.appendingPathComponent("icon_\(size)x\(size).png"))
    try draw(size * 2).write(to: out.appendingPathComponent("icon_\(size)x\(size)@2x.png"))
}
