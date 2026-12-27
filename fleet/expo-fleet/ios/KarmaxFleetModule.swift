import ExpoModulesCore

/// The contract is src/files/device.ts.
public class KarmaxFleetModule: Module {
  public func definition() -> ModuleDefinition {
    Name("KarmaxFleet")

    AsyncFunction("sha256") { (uri: URL) -> String in
      try FileWork.sha256(uri)
    }

    AsyncFunction("shrink") { (from: URL, to: URL, side: Int, quality: Double) -> Bool in
      try FileWork.shrink(from, to: to, side: side, quality: quality)
    }
  }
}
