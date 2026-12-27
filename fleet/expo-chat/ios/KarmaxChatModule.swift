import ExpoModulesCore

/// The contract is src/types.ts: NativeChatProps, NativeChatRef and the events.
public class KarmaxChatModule: Module {
  public func definition() -> ModuleDefinition {
    Name("KarmaxChat")

    View(KarmaxChatView.self) {
      Events(
        "onSend", "onStop", "onAttach", "onAnswer", "onAction", "onLink", "onDraft", "onOlder", "onRetry", "onChoice",
        "onPaste", "onFile", "onFileRemove", "onFileRetry", "onPictures"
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
      Prop("promptLines") { (view: KarmaxChatView, value: Int) in
        view.promptLines = value
      }
      Prop("pictures") { (view: KarmaxChatView, value: [String: String]) in
        view.pictures = value
      }
      Prop("insets") { (view: KarmaxChatView, value: [String: Double]) in
        view.insets = value
      }

      // All props of one commit are in: the moment to draw, once.
      OnViewDidUpdateProps { (view: KarmaxChatView) in
        view.update()
      }

      // On the main queue, said out loud: the default is a queue of the module.
      AsyncFunction("patch") {
        (view: KarmaxChatView, id: String, from: Int, blocks: String, done: Bool) in
        MainActor.assumeIsolated { view.patch(id: id, from: from, blocks: blocks, done: done) }
      }.runOnQueue(.main)
      AsyncFunction("scrollToEnd") { (view: KarmaxChatView, animated: Bool) in
        MainActor.assumeIsolated { view.scrollToEnd(animated: animated) }
      }.runOnQueue(.main)
      AsyncFunction("focus") { (view: KarmaxChatView) in
        MainActor.assumeIsolated { view.focusField() }
      }.runOnQueue(.main)
      AsyncFunction("setDraft") { (view: KarmaxChatView, text: String, notSent: String) in
        MainActor.assumeIsolated { view.setDraft(text, notSent: notSent) }
      }.runOnQueue(.main)
      AsyncFunction("openFile") { (view: KarmaxChatView, uri: String, name: String, file: String, type: String) in
        MainActor.assumeIsolated { view.openFile(uri: uri, name: name, file: file) }
      }.runOnQueue(.main)
    }
  }
}
