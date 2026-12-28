package expo.modules.karmaxchat

import expo.modules.kotlin.functions.Queues
import expo.modules.kotlin.modules.Module
import expo.modules.kotlin.modules.ModuleDefinition

/** The contract is src/types.ts: NativeChatProps, NativeChatRef and the events. */
class KarmaxChatModule : Module() {
  override fun definition() = ModuleDefinition {
    Name("KarmaxChat")

    View(KarmaxChatView::class) {
      Events(
        "onSend", "onStop", "onAttach", "onChoice", "onAnswer", "onAction", "onLink", "onDraft", "onOlder", "onRetry",
        "onPaste", "onFile", "onFileRemove", "onFileRetry", "onPictures"
      )

      Prop("rows") { view: KarmaxChatView, value: List<List<String>> -> view.rows = value }
      Prop("presence") { view: KarmaxChatView, value: Map<String, Any?> -> view.presence = value }
      Prop("theme") { view: KarmaxChatView, value: Map<String, Any?> -> view.theme = value }
      Prop("words") { view: KarmaxChatView, value: Map<String, String> -> view.words = value }
      Prop("composer") { view: KarmaxChatView, value: Map<String, Any?> -> view.composer = value }
      Prop("greeting") { view: KarmaxChatView, value: String? -> view.greeting = value }
      Prop("starters") { view: KarmaxChatView, value: List<Map<String, String>> ->
        view.starters = value
      }
      Prop("hasOlder") { view: KarmaxChatView, value: Boolean -> view.hasOlder = value }
      Prop("pictures") { view: KarmaxChatView, value: Map<String, String> -> view.pictures = value }
      Prop("insets") { view: KarmaxChatView, value: Map<String, Double> -> view.insets = value }

      // All props of one commit are in: the moment to draw, once.
      OnViewDidUpdateProps { view: KarmaxChatView -> view.update() }

      AsyncFunction("patch") {
          view: KarmaxChatView, id: String, from: Int, blocks: String, done: Boolean ->
        view.patch(id, from, blocks, done)
      }.runOnQueue(Queues.MAIN)
      AsyncFunction("scrollToEnd") { view: KarmaxChatView, animated: Boolean ->
        view.scrollToEnd(animated)
      }.runOnQueue(Queues.MAIN)
      AsyncFunction("focus") { view: KarmaxChatView -> view.focusField() }.runOnQueue(Queues.MAIN)
      AsyncFunction("setDraft") { view: KarmaxChatView, text: String, notSent: String ->
        view.setDraft(text, notSent)
      }
        .runOnQueue(Queues.MAIN)
      AsyncFunction("openFile") {
          view: KarmaxChatView, uri: String, name: String, _: String, type: String ->
        openFile(view.context, uri, name, type)
      }.runOnQueue(Queues.MAIN)
    }
  }
}
