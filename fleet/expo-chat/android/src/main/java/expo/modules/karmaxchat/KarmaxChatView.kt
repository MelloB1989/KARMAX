package expo.modules.karmaxchat

import android.content.Context
import expo.modules.kotlin.AppContext
import expo.modules.kotlin.viewevent.EventDispatcher
import expo.modules.kotlin.views.ExpoView

/** Shows nothing yet. */
class KarmaxChatView(context: Context, appContext: AppContext) : ExpoView(context, appContext) {
  var rows: List<List<String>> = emptyList()
  var presence: Map<String, Any?> = emptyMap()
  var theme: Map<String, Any?> = emptyMap()
  var words: Map<String, String> = emptyMap()
  var composer: Map<String, Any?> = emptyMap()
  var greeting: String? = null
  var starters: List<Map<String, String>> = emptyList()
  var hasOlder = false
  var insets: Map<String, Double> = emptyMap()

  val onSend by EventDispatcher()
  val onStop by EventDispatcher()
  val onAttach by EventDispatcher()
  val onAnswer by EventDispatcher()
  val onAction by EventDispatcher()
  val onLink by EventDispatcher()
  val onDraft by EventDispatcher()
  val onOlder by EventDispatcher()
  val onRetry by EventDispatcher()

  fun update() {}
  fun patch(id: String, from: Int, blocks: String, done: Boolean) {}
  fun scrollToEnd(animated: Boolean) {}
  fun focusField() {}
  fun setDraft(text: String) {}
}
