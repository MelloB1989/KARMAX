import ExpoModulesCore
import GameController
import UIKit

/// The contract is src/files/device.ts, src/on-mac.ts, src/keys.tsx, src/corner.tsx, src/press.ts and
/// src/tint.ts.
public class KarmaxFleetModule: Module {
  public func definition() -> ModuleDefinition {
    Name("KarmaxFleet")

    Constant("onMac") { ProcessInfo.processInfo.isiOSAppOnMac }
    Constant("hasKeys") { true }
    Constant("hasCorner") { true }

    // The first question is what makes the system look for keyboards; its answer may come too early.
    OnCreate { _ = GCKeyboard.coalesced }

    // Both are on the main queue, which is the main actor's.
    AsyncFunction("ways") { () -> [String: Bool] in
      MainActor.assumeIsolated {
        [
          "voiceOver": UIAccessibility.isVoiceOverRunning,
          "switchControl": UIAccessibility.isSwitchControlRunning,
          "keyboard": GCKeyboard.coalesced != nil,
        ]
      }
    }.runOnQueue(.main)

    AsyncFunction("tintWindows") { (colour: UIColor) in
      MainActor.assumeIsolated {
        for case let scene as UIWindowScene in UIApplication.shared.connectedScenes {
          for window in scene.windows { window.tintColor = colour }
        }
      }
    }.runOnQueue(.main)

    View(CornerView.self) {
      ViewName("Corner")
      Events("onCorner")
    }

    View(KeysView.self) {
      ViewName("Keys")
      Events("onKey")
      Prop("keys") { (view: KeysView, keys: [Key]) in view.keys = keys }
      OnViewDidUpdateProps { (view: KeysView) in view.hold() }
    }
    View(ActsView.self) {
      ViewName("Acts")
      Events("onAct")
      Prop("acts") { (view: ActsView, acts: [String]) in view.acts = acts }
    }

    AsyncFunction("sha256") { (uri: URL) -> String in
      try FileWork.sha256(uri)
    }

    AsyncFunction("shrink") { (from: URL, to: URL, side: Int, quality: Double) -> Bool in
      try FileWork.shrink(from, to: to, side: side, quality: quality)
    }
  }
}
