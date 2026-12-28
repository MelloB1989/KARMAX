import ExpoModulesCore

/// The contract is src/files/device.ts, src/on-mac.ts and src/keys.tsx.
public class KarmaxFleetModule: Module {
  public func definition() -> ModuleDefinition {
    Name("KarmaxFleet")

    Constant("onMac") { ProcessInfo.processInfo.isiOSAppOnMac }
    Constant("hasKeys") { true }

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
