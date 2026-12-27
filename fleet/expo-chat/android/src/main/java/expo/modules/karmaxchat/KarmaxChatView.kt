package expo.modules.karmaxchat

import android.content.Context
import android.graphics.Typeface
import android.view.ViewGroup
import com.facebook.react.common.assets.ReactFontManager
import expo.modules.kotlin.AppContext
import expo.modules.kotlin.viewevent.EventDispatcher
import expo.modules.kotlin.views.ExpoView

/** Between React and the chat: props in, events out. */
class KarmaxChatView(context: Context, appContext: AppContext) : ExpoView(context, appContext), ChatView.Out {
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
  val onChoice by EventDispatcher()
  val onAnswer by EventDispatcher()
  val onAction by EventDispatcher()
  val onLink by EventDispatcher()
  val onDraft by EventDispatcher()
  val onOlder by EventDispatcher()
  val onRetry by EventDispatcher()

  private val chat = ChatView(context, this, ::font)
  private var shown: List<List<String>>? = null

  init {
    addView(chat, LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
  }

  /** Fonts of the bundle and those loaded while the app runs, by the name they have in React. */
  private fun font(name: String): Typeface? =
    ReactFontManager.getInstance().getTypeface(name, Typeface.NORMAL, context.assets)

  fun update() {
    chat.set(
      Setup(
        Props.theme(theme), Words(words), Props.composer(composer), Props.presence(presence), greeting,
        Props.starters(starters), hasOlder, Props.insets(insets)
      )
    )
    if (rows !== shown) {
      shown = rows
      chat.rows(rows)
    }
  }

  fun patch(id: String, from: Int, blocks: String, done: Boolean) = chat.patch(id, from, Reader.blocks(blocks), done)
  fun scrollToEnd(animated: Boolean) = chat.scrollToEnd(animated)
  fun focusField() = chat.focusField()
  fun setDraft(text: String) = chat.setDraft(text)

  override fun send(id: String, text: String) = onSend(mapOf("id" to id, "text" to text))
  override fun stop() = onStop(emptyMap())
  override fun attach() = onAttach(emptyMap())
  override fun choice(id: String, value: String) = onChoice(mapOf("id" to id, "value" to value))
  override fun answer(question: String, answers: List<Answer>) = onAnswer(
    mapOf(
      "question" to question,
      "answers" to answers.map { answer ->
        if (answer.text == null) {
          mapOf("choices" to answer.choices)
        } else {
          mapOf("choices" to answer.choices, "text" to answer.text)
        }
      }
    )
  )
  override fun action(item: String, action: String) = onAction(mapOf("item" to item, "action" to action))
  override fun link(url: String) = onLink(mapOf("url" to url))
  override fun draft(text: String) = onDraft(mapOf("text" to text))
  override fun older() = onOlder(emptyMap())
  override fun retry(id: String) = onRetry(mapOf("id" to id))
}
