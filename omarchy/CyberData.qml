// Copyright 2026 Matthew Rogers
// SPDX-License-Identifier: Apache-2.0
import QtQuick
import Quickshell
import Quickshell.Io
import qs.Commons
import qs.Commons as Commons
import qs.Ui

BarWidget {
  id: root
  moduleName: "io.github.ramborogers.cyberdata"
  implicitWidth: button.implicitWidth
  implicitHeight: button.implicitHeight

  property bool popupOpen: false
  property var report: ({})
  property string operation: ""
  readonly property bool online: report.online === true
  readonly property bool paused: report.paused === true
  readonly property bool attention: report.online === false || report.attention === true || !!report.error
  readonly property int port: {
    const p = Number(setting("port", 8766))
    return Number.isInteger(p) && p > 0 && p <= 65535 ? p : 8766
  }
  readonly property string helper: decodeURIComponent(Qt.resolvedUrl("cyberdata.py").toString().replace(/^file:\/\//, ""))
  readonly property string headline: operation === "start" ? strings.t("starting") : report.headline || strings.t("checking")
  Commons.Translations { id: strings; directory: Qt.resolvedUrl("i18n") }

  function close() { popupOpen = false }
  function dashboard(view) {
    close()
    Qt.openUrlExternally("http://127.0.0.1:" + port + "/#" + view)
  }
  function refresh() { runAction("status") }
  function runAction(action) {
    if (worker.running) return
    operation = action
    worker.requestPort = port
    worker.command = ["python3", "-I", helper, action, String(port)]
    worker.running = true
  }

  Process {
    id: worker
    property int requestPort
    stdout: StdioCollector { id: result }
    onExited: function(code) {
      root.operation = ""
      if (requestPort !== root.port) {
        Qt.callLater(root.refresh)
        return
      }
      try {
        const data = JSON.parse(result.text)
        if (code !== 0 || typeof data.online !== "boolean") throw new Error()
        root.report = data
      } catch (_) {
        root.report = { online: false, headline: "CyberData", error: strings.t("failed") }
      }
    }
  }

  Component.onCompleted: refresh()
  onPortChanged: {
    report = ({})
    Qt.callLater(refresh)
  }
  onPopupOpenChanged: if (popupOpen) refresh()
  Timer {
    interval: root.popupOpen ? 5000 : 30000
    running: root.popupOpen || root.setting("poll", true) === true
    repeat: true
    onTriggered: root.refresh()
  }

  WidgetButton {
    id: button
    anchors.fill: parent
    bar: root.bar
    hasVisualContent: true
    fixedWidth: root.vertical ? root.barSize : Style.bar.iconSlot
    fixedHeight: root.vertical ? Style.bar.iconSlot : root.barSize
    tooltipText: "CyberData · " + root.headline.replace(/[<>]/g, "")
    onPressed: function(mouseButton) {
      if (mouseButton === Qt.RightButton && root.online) root.dashboard("search")
      else root.popupOpen = !root.popupOpen
    }
    Mark {
      anchors.centerIn: parent
      width: Math.min(parent.width, parent.height, Style.space(19))
      height: width
      paused: root.paused
      attention: root.attention
      ink: attention && !paused ? button.activeColor : button.foreground
    }
  }

  component Label: Text {
    width: parent.width
    textFormat: Text.PlainText
    wrapMode: Text.Wrap
    color: Commons.Color.popups.text
    font.family: Style.font.family
    font.pixelSize: Style.font.body
  }
  component Action: Button {
    width: parent.width
    foreground: Commons.Color.popups.text
    enabled: !worker.running
    opacity: enabled ? 1 : 0.55
    bordered: true
    horizontalPadding: Style.space(4)
  }

  PopupCard {
    id: popup
    anchorItem: root
    bar: root.bar
    owner: root
    open: root.popupOpen
    contentWidth: popup.fittedContentWidth(Style.space(374))
    contentHeight: popup.fittedContentHeight(column.implicitHeight)

    Flickable {
      anchors.fill: parent
      contentHeight: column.implicitHeight
      clip: true
      boundsBehavior: Flickable.StopAtBounds
      Column {
        id: column
        width: parent.width
        spacing: Style.space(6)

        Row {
          width: parent.width
          spacing: Style.space(8)
          Mark {
            width: Style.space(23)
            height: width
            anchors.verticalCenter: parent.verticalCenter
            paused: root.paused
            attention: root.attention
            ink: Commons.Color.popups.text
          }
          Label {
            width: parent.width - Style.space(31)
            text: "CyberData"
            font.pixelSize: Style.font.subtitle
            font.bold: true
          }
        }
        Label {
          text: root.headline
          color: root.attention ? Commons.Color.urgent : Commons.Color.accent
          font.bold: true
        }
        Repeater {
          model: [root.report.inventory, root.report.jobs, root.report.schedule, root.report.error]
          Label {
            required property var modelData
            text: modelData || ""
            visible: text.length > 0
          }
        }
        Action {
          visible: root.report.online === false
          text: strings.t("start")
          onClicked: root.runAction("start")
        }
        Grid {
          visible: root.online
          width: parent.width
          columns: 2
          spacing: column.spacing
          Repeater {
            model: ["search", "folders", "activity", "schedules", "connect", "system"]
            Action {
              required property string modelData
              width: (parent.width - column.spacing) / 2
              text: strings.t(modelData)
              enabled: true
              onClicked: root.dashboard(modelData)
            }
          }
        }
        Action {
          visible: root.online
          text: strings.t(root.paused ? "resume" : "pause")
          onClicked: root.runAction(root.paused ? "resume" : "pause")
        }
        Row {
          visible: root.online
          enabled: !root.paused
          width: parent.width
          spacing: column.spacing
          Repeater {
            model: ["pause-15", "pause-60", "pause-240", "pause-1440"]
            Action {
              required property string modelData
              width: (parent.width - 3 * column.spacing) / 4
              text: strings.t(modelData)
              onClicked: root.runAction(modelData)
            }
          }
        }
        Action {
          visible: root.online && root.report.folders > 0
          enabled: !worker.running && !root.paused && !root.report.scanning
          text: strings.t("scan")
          onClicked: root.runAction("scan")
        }
        Action {
          visible: root.online && root.report.failures > 0
          text: strings.t("retry")
          onClicked: root.runAction("retry")
        }
        Action {
          text: strings.t("refresh")
          bordered: false
          onClicked: root.refresh()
        }
      }
    }
  }
}
