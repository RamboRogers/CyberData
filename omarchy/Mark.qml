// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0
import QtQuick

// CyberData's macOS menu mark in 19-point coordinates, with the Y axis flipped.
Canvas {
  required property color ink
  required property bool paused
  required property bool attention
  onInkChanged: requestPaint()
  onPausedChanged: requestPaint()
  onAttentionChanged: requestPaint()
  onPaint: {
    const c = getContext("2d")
    c.reset()
    c.scale(width / 19, height / 19)
    c.strokeStyle = ink
    c.fillStyle = ink
    c.lineCap = "round"
    c.lineWidth = 2.2
    c.beginPath()
    c.arc(8, 8, 6.5, Math.PI / 5, 2 * Math.PI - Math.PI / (paused || attention ? 3.4 : 5))
    c.stroke()
    function line(x, y, endX, endY, weight) {
      c.lineWidth = weight
      c.beginPath()
      c.moveTo(x, y)
      c.lineTo(endX, endY)
      c.stroke()
    }
    line(13.1, 13.1, 17, 17, 2.8)
    line(6.5, 5, 9.5, 5, 1.6)
    line(6.5, 11, 9.5, 11, 1.6)
    line(6, 8, paused || attention ? 11.5 : 17, 8, 2)
    if (paused) {
      c.fillRect(14, 2, 2, 7)
      c.fillRect(17, 2, 2, 7)
    } else if (attention) {
      c.fillRect(15, 1, 2.5, 5)
      c.beginPath()
      c.arc(16.25, 8.25, 1.25, 0, 2 * Math.PI)
      c.fill()
    }
  }
}
