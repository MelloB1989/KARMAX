import ExpoModulesCore

/// The contract is src/types.ts: NativeChatProps, NativeChatRef and the events.
public class KarmaxChatModule: Module {
  public func definition() -> ModuleDefinition {
    Name("KarmaxChat")

    View(KarmaxChatView.self) {
      Events(
        "onSend", "onStop", "onAttach", "onAnswer", "onAction", "onLink", "onDraft", "onOlder", "onRetry"
      )

      Prop("rows") { (view: KarmaxChatView, rows: [[String]]) in
        view.rows = rows
      }
      Prop("presence") { (view: KarmaxChatView, value: [String: Any]) in
        view.presence = value
      }
      Prop("theme") { (view: KarmaxChatView, value: [String: Any]) in
        view.theme = value
      }
      Prop("words") { (view: KarmaxChatView, value: [String: Any]) in
        view.words = value
      }
      Prop("composer") { (view: KarmaxChatView, value: [String: Any]) in
        view.composer = value
      }
      Prop("greeting") { (view: KarmaxChatView, value: String?) in
        view.greeting = value
      }
      Prop("starters") { (view: KarmaxChatView, value: [[String: String]]) in
        view.starters = value
      }
      Prop("hasOlder") { (view: KarmaxChatView, value: Bool) in
        view.hasOlder = value
      }
      Prop("insets") { (view: KarmaxChatView, value: [String: Double]) in
        view.insets = value
      }

      // All props of one commit are in: the moment to draw, once.
      OnViewDidUpdateProps { (view: KarmaxChatView) in
        view.update()
      }

      // Functions of a view run on the main queue; the compiler is not told so.
      AsyncFunction("patch") {
        (view: KarmaxChatView, id: String, from: Int, blocks: String, done: Bool) in
        MainActor.assumeIsolated { view.patch(id: id, from: from, blocks: blocks, done: done) }
      }
      AsyncFunction("scrollToEnd") { (view: KarmaxChatView, animated: Bool) in
        MainActor.assumeIsolated { view.scrollToEnd(animated: animated) }
      }
      AsyncFunction("focus") { (view: KarmaxChatView) in
        MainActor.assumeIsolated { view.focusField() }
      }
      AsyncFunction("setDraft") { (view: KarmaxChatView, text: String) in
        MainActor.assumeIsolated { view.setDraft(text) }
      }
    }
  }
}
