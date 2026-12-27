import ExpoModulesCore

public class ExpoChatModule: Module {
  public func definition() -> ModuleDefinition {
    Name("ExpoChat")

    View(ExpoChatView.self) {
      Prop("text") { (view: ExpoChatView, text: String) in
        view.label.text = text
      }
      Prop("dark") { (view: ExpoChatView, dark: Bool) in
        view.overrideUserInterfaceStyle = dark ? .dark : .light
      }
    }
  }
}
