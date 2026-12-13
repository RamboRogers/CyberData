// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0

import CoreGraphics
import CoreText
import Foundation

// The scan has no text layer. Only its pixels contain the reference number.
let sheet = CGRect(x: 0, y: 0, width: 612, height: 792)
func text(_ line: String, y: CGFloat, in context: CGContext) {
    let font = CTFontCreateWithName("Helvetica" as CFString, 23, nil)
    let attributes = [NSAttributedString.Key(kCTFontAttributeName as String): font]
    let label = NSAttributedString(string: line, attributes: attributes)
    context.textPosition = CGPoint(x: 44, y: y)
    CTLineDraw(CTLineCreateWithAttributedString(label), context)
}

let scan = CGContext(data: nil, width: 1224, height: 1584, bitsPerComponent: 8, bytesPerRow: 0,
                     space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue)!
scan.scaleBy(x: 2, y: 2)
scan.setFillColor(gray: 1, alpha: 1)
scan.fill(sheet)
text("North Harbor Survey", y: 710, in: scan)
text("Reference number 478291", y: 650, in: scan)
text("Inspection date 12 March 2026", y: 590, in: scan)
text("Reported depth 87 meters", y: 530, in: scan)
let raster = scan.makeImage()!

let directory = URL(fileURLWithPath: CommandLine.arguments[1], isDirectory: true)
func document(_ name: String, locked: Bool) {
    var box = sheet
    let options = locked ? [kCGPDFContextOwnerPassword: "owner", kCGPDFContextUserPassword: "test"] : [:]
    let url = directory.appendingPathComponent(name)
    let pdf = CGContext(url as CFURL, mediaBox: &box, options as CFDictionary)!
    pdf.beginPDFPage(nil)
    text("Café Méridien — monthly report", y: 690, in: pdf)
    text("Survey zone Alpine Bay", y: 610, in: pdf)
    pdf.endPDFPage()
    pdf.beginPDFPage(nil)
    pdf.draw(raster, in: sheet)
    pdf.endPDFPage()
    pdf.beginPDFPage(nil)
    pdf.endPDFPage()
    pdf.beginPDFPage(nil)
    text("Later pages contain the amber lighthouse", y: 650, in: pdf)
    pdf.endPDFPage()
    pdf.beginPDFPage(nil)
    pdf.draw(raster, in: sheet)
    text("5", y: 35, in: pdf)
    pdf.endPDFPage()
    pdf.closePDF()
}
document("mixed.pdf", locked: false)
document("locked.pdf", locked: true)
