// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import AppKit

// The open lens and its long middle scan line form the same mark in the
// menu, Finder and the browser. Draw a separate optical cut for the menu.
enum Cube {
    enum Badge { case none, paused, attention }

    static func draw(in context: CGContext, size: CGFloat, appIcon: Bool, badge: Badge = .none) {
        context.saveGState()
        defer { context.restoreGState() }
        if appIcon {
            context.scaleBy(x: size / 128, y: size / 128)
            drawApp(in: context, size: size)
        } else {
            context.scaleBy(x: size / 19, y: size / 19)
            drawTemplate(in: context, badge: badge)
        }
    }

    private static func drawTemplate(in c: CGContext, badge: Badge) {
        // Keep both edges of the line on whole pixels at menu bar scale.
        c.setStrokeColor(CGColor(gray: 0, alpha: 1))
        c.setFillColor(CGColor(gray: 0, alpha: 1))
        c.setLineCap(.round)
        c.setLineWidth(2.2)
        c.addArc(center: CGPoint(x: 8, y: 11), radius: 6.5,
                 startAngle: badge == .none ? .pi / 5 : .pi / 3.4,
                 endAngle: 1.8 * .pi, clockwise: false)
        c.strokePath()
        c.setLineWidth(2.8)
        c.move(to: CGPoint(x: 13.1, y: 5.9))
        c.addLine(to: CGPoint(x: 17, y: 2))
        c.strokePath()
        c.setLineWidth(1.6)
        for y: CGFloat in [8, 14] {
            c.move(to: CGPoint(x: 6.5, y: y))
            c.addLine(to: CGPoint(x: 9.5, y: y))
        }
        c.strokePath()
        c.setLineWidth(2)
        c.move(to: CGPoint(x: 6, y: 11))
        c.addLine(to: CGPoint(x: badge == .none ? 17 : 11.5, y: 11))
        c.strokePath()
        switch badge {
        case .none: break
        case .paused:
            c.fill(CGRect(x: 14, y: 10, width: 2, height: 7))
            c.fill(CGRect(x: 17, y: 10, width: 2, height: 7))
        case .attention:
            c.fill(CGRect(x: 15, y: 13, width: 2.5, height: 5))
            c.fillEllipse(in: CGRect(x: 15, y: 9.5, width: 2.5, height: 2.5))
        }
    }

    private static func color(_ rgb: UInt32, alpha: CGFloat = 1) -> CGColor {
        CGColor(srgbRed: CGFloat((rgb >> 16) & 255) / 255,
                green: CGFloat((rgb >> 8) & 255) / 255,
                blue: CGFloat(rgb & 255) / 255, alpha: alpha)
    }

    private static func shade(_ c: CGContext, _ shape: CGPath, _ colors: [UInt32],
                              from: CGPoint, to: CGPoint) {
        let ramp = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB),
                              colors: colors.map { color($0) } as CFArray, locations: nil)!
        c.saveGState()
        c.addPath(shape)
        c.clip()
        c.drawLinearGradient(ramp, start: from, end: to,
                             options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
        c.restoreGState()
    }

    private static func capsule(_ from: CGPoint, _ to: CGPoint, width: CGFloat) -> CGPath {
        let shape = CGMutablePath()
        shape.move(to: from)
        shape.addLine(to: to)
        return shape.copy(strokingWithWidth: width, lineCap: .round, lineJoin: .round, miterLimit: 1)
    }

    private static func drawApp(in c: CGContext, size: CGFloat) {
        let scale = size / 128
        let plate = CGPath(roundedRect: CGRect(x: 12, y: 12, width: 104, height: 104),
                           cornerWidth: 24, cornerHeight: 24, transform: nil)
        c.saveGState()
        c.setShadow(offset: CGSize(width: 0, height: -2 * scale), blur: 3 * scale, color: color(0x000000, alpha: 0.36))
        c.addPath(plate)
        c.setFillColor(color(0x061A17))
        c.fillPath()
        c.restoreGState()
        shade(c, plate, [0x2F544C, 0x122A23, 0x061614, 0x071310],
              from: CGPoint(x: 28, y: 118), to: CGPoint(x: 87, y: 12))
        if size >= 48 {
            shade(c, plate.copy(strokingWithWidth: 0.85, lineCap: .butt, lineJoin: .round, miterLimit: 1),
                  [0x709282, 0x1C352C, 0x08221B], from: CGPoint(x: 56, y: 116), to: CGPoint(x: 80, y: 24))
        }

        let center = CGPoint(x: 56, y: 71)
        let arc = CGMutablePath()
        arc.addArc(center: center, radius: 29, startAngle: .pi / 5, endAngle: 1.8 * .pi, clockwise: false)
        let lens = arc.copy(strokingWithWidth: size < 48 ? 13 : 11, lineCap: .round, lineJoin: .round, miterLimit: 1)
        let handle = capsule(CGPoint(x: 79, y: 48), CGPoint(x: 96, y: 31), width: 13)
        let glass = CGPath(ellipseIn: CGRect(x: 27, y: 42, width: 58, height: 58), transform: nil)
        shade(c, glass, [0x00261F, 0x0B4736, 0x098962],
              from: CGPoint(x: 42, y: 93), to: CGPoint(x: 74, y: 43))
        if size >= 48 {
            // The shallow diagonal reflection follows the curve of the lens.
            c.saveGState()
            c.addPath(glass)
            c.clip()
            c.setFillColor(color(0xBCFFE9, alpha: 0.10))
            c.move(to: CGPoint(x: 23, y: 63))
            c.addCurve(to: CGPoint(x: 85, y: 84), control1: CGPoint(x: 47, y: 63),
                       control2: CGPoint(x: 74, y: 72))
            c.addLine(to: CGPoint(x: 85, y: 102))
            c.addLine(to: CGPoint(x: 23, y: 102))
            c.fillPath()
            c.restoreGState()

            // A slight drop beneath the raised lens keeps the rim crisp on dark desktops.
            c.saveGState()
            c.setShadow(offset: CGSize(width: 0, height: -2.5 * scale), blur: 3.4 * scale, color: color(0x010E08, alpha: 0.8))
            c.translateBy(x: 0, y: -2.2)
            c.setFillColor(color(0x057943))
            for part in [lens, handle] {
                c.addPath(part)
                c.fillPath()
            }
            c.restoreGState()
        }
        shade(c, handle, [0x09965C, 0x42E676, 0x89FA96, 0xD2FFC3, 0x4AEF7C],
              from: CGPoint(x: 81.5, y: 40.5), to: CGPoint(x: 90.5, y: 49.5))
        shade(c, lens, [0xD6FFBA, 0x92FF81, 0x4EF278, 0x23D980],
              from: CGPoint(x: 47, y: 105), to: CGPoint(x: 67, y: 36))

        if size >= 48 {
            // A tapered glint across the upper bevel.
            c.setFillColor(color(0xFFFFFF, alpha: 0.65))
            c.move(to: CGPoint(x: 23, y: 77))
            c.addCurve(to: CGPoint(x: 67, y: 102.7), control1: CGPoint(x: 26.6, y: 98),
                       control2: CGPoint(x: 47.5, y: 110))
            c.addCurve(to: CGPoint(x: 23, y: 77), control1: CGPoint(x: 47.2, y: 108.2),
                       control2: CGPoint(x: 28.3, y: 96.5))
            c.fillPath()
        }
        let lineWidth: CGFloat = size < 48 ? 7.4 : 5.6
        for y: CGFloat in [60, 82] {
            let line = capsule(CGPoint(x: 47, y: y), CGPoint(x: 65, y: y), width: lineWidth)
            if size >= 48 {
                c.saveGState()
                c.translateBy(x: 0, y: -1.2)
                c.setFillColor(color(0x00341E, alpha: 0.65))
                c.addPath(line)
                c.fillPath()
                c.restoreGState()
            }
            shade(c, line, [0xF1FFF6, 0x90FAC2], from: CGPoint(x: 53, y: y+3), to: CGPoint(x: 54, y: y-3))
        }
        let scan = capsule(CGPoint(x: 47, y: 71), CGPoint(x: size < 48 ? 98 : 89, y: 71), width: lineWidth + 1)
        shade(c, scan, [0xD8FF90, 0x9DF96F, 0x3FFE87], from: CGPoint(x: 44, y: 71), to: CGPoint(x: 95, y: 71))
        if size >= 48 {
            c.setFillColor(color(0x49FF99))
            c.fillEllipse(in: CGRect(x: 96, y: 67, width: 8, height: 8))
        }
    }
}

#if RENDER_ICON
@main
enum IconTool {
    static func main() throws {
        let output = URL(fileURLWithPath: CommandLine.arguments[1], isDirectory: true)
        for side in [16, 32, 128, 256, 512] {
            for scale in [1, 2] {
                let length = side * scale
                let context = CGContext(data: nil, width: length, height: length, bitsPerComponent: 8,
                                        bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(),
                                        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
                Cube.draw(in: context, size: CGFloat(length), appIcon: true)
                let image = NSBitmapImageRep(cgImage: context.makeImage()!)
                let filename = "icon_\(side)x\(side)" + (scale == 2 ? "@2x" : "") + ".png"
                try image.representation(using: .png, properties: [:])!.write(to: output.appendingPathComponent(filename))
            }
        }
    }
}
#endif
