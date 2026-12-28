package expo.modules.karmaxchat

import org.json.JSONArray
import org.json.JSONObject

/*
 * What `src/types.ts` says, in Kotlin. Rows and patches arrive as JSON text and are read
 * away from the main thread; everything here is immutable and compared by value.
 */

enum class Tone { PLAIN, WAITING, BROKEN }

sealed interface Span {
  val length: Int
}

data class TextSpan(
  val text: String,
  val bold: Boolean = false,
  val italic: Boolean = false,
  val code: Boolean = false,
  val strike: Boolean = false,
  val href: String? = null
) : Span {
  override val length get() = text.length

  fun sameStyle(other: TextSpan) =
    bold == other.bold && italic == other.italic && code == other.code &&
      strike == other.strike && href == other.href
}

/** In the text it is one character. */
data class ChipSpan(
  val title: String,
  val progress: Float?,
  val tone: Tone,
  val href: String
) : Span {
  override val length get() = 1
}

data class ListEntry(
  val spans: List<Span>,
  val depth: Int,
  val marker: String,
  val checked: Boolean?
)

enum class Align { LEFT, CENTER, RIGHT }

sealed interface Block {
  data class Heading(val level: Int, val spans: List<Span>) : Block
  data class Text(val spans: List<Span>) : Block
  data class Bullets(val items: List<ListEntry>) : Block
  data class Code(val lang: String?, val text: String) : Block
  data class Quote(val blocks: List<Block>) : Block
  data class Table(
    val align: List<Align>,
    val head: List<List<Span>>,
    val rows: List<List<List<Span>>>
  ) : Block
  data object Rule : Block
}

data class Answer(val choices: List<String>, val text: String?)

data class Option(val label: String, val about: String?)

data class Question(
  val header: String?,
  val text: String,
  val multi: Boolean,
  val options: List<Option>,
  val own: Boolean
)

data class Step(val label: String, val detail: String?, val state: State) {
  enum class State { RUNNING, DONE, FAILED }
}

data class Action(val id: String, val label: String, val main: Boolean)

sealed interface Part {
  data class Text(val text: String) : Part
  data class Before(val label: String?, val text: String) : Part
  data class After(val label: String?, val text: String) : Part
  data class Facts(val facts: List<Pair<String, String>>) : Part
  data class Link(val title: String, val detail: String?, val href: String) : Part
}

sealed interface Item {
  val id: String

  data class Mine(
    override val id: String,
    val text: String,
    val author: String?,
    val state: State,
    val files: List<ChatFile> = emptyList()
  ) : Item {
    enum class State { SENDING, WAITING, SENT, FAILED }
  }

  data class Reply(
    override val id: String,
    val blocks: List<Block>,
    val plain: String,
    val done: Boolean
  ) : Item

  data class Work(
    override val id: String,
    val steps: List<Step>,
    val since: Long,
    val seconds: Int?
  ) : Item

  data class Ask(
    override val id: String,
    val questions: List<Question>,
    val answered: List<Answer>?,
    val state: State
  ) : Item {
    enum class State { OPEN, BUSY, CLOSED }
  }

  data class Card(
    override val id: String,
    val change: Boolean,
    val title: String,
    val detail: String?,
    val parts: List<Part>,
    val actions: List<Action>,
    val state: State,
    val note: String?
  ) : Item {
    enum class State { OPEN, BUSY, DONE, FAILED }
  }

  data class Notice(
    override val id: String,
    val text: String,
    val tone: Tone,
    val action: Action?
  ) : Item

  data class Day(override val id: String, val text: String) : Item
}

/** Reads the JSON of the contract. What it does not know it leaves out: a newer JS side must not end the app. */
object Reader {
  fun item(json: String): Item? = item(JSONObject(json))

  fun blocks(json: String): List<Block> = blocks(JSONArray(json))

  private fun item(o: JSONObject): Item? {
    val id = o.optString("id")
    return when (o.optString("kind")) {
      "mine" -> Item.Mine(
        id,
        o.optString("text"),
        o.text("author"),
        when (o.optString("state")) {
          "sending" -> Item.Mine.State.SENDING
          "waiting" -> Item.Mine.State.WAITING
          "failed" -> Item.Mine.State.FAILED
          else -> Item.Mine.State.SENT
        },
        inOrder(o.list("files", ::file))
      )
      "answer" -> Item.Reply(
        id,
        o.optJSONArray("blocks")?.let(::blocks) ?: emptyList(),
        o.optString("plain"),
        o.optBoolean("done", true)
      )
      "work" -> Item.Work(
        id,
        o.list("steps") { s ->
          Step(
            s.optString("label"),
            s.text("detail"),
            when (s.optString("state")) {
              "running" -> Step.State.RUNNING
              "failed" -> Step.State.FAILED
              else -> Step.State.DONE
            }
          )
        },
        o.optLong("since"),
        if (o.isNull("seconds")) null else o.optDouble("seconds").toInt()
      )
      "question" -> Item.Ask(
        id,
        o.list("questions") { q ->
          Question(
            q.text("header"),
            q.optString("text"),
            q.optBoolean("multi"),
            q.list("options") { Option(it.optString("label"), it.text("about")) },
            q.optBoolean("own")
          )
        },
        if (o.isNull("answered")) null else o.list("answered") { a ->
          Answer(a.strings("choices"), a.text("text"))
        },
        when (o.optString("state")) {
          "busy" -> Item.Ask.State.BUSY
          "closed" -> Item.Ask.State.CLOSED
          else -> Item.Ask.State.OPEN
        }
      )
      "card" -> Item.Card(
        id,
        o.optString("tone") == "change",
        o.optString("title"),
        o.text("detail"),
        o.list("parts", ::part).filterNotNull(),
        o.list("actions", ::action),
        when (o.optString("state")) {
          "busy" -> Item.Card.State.BUSY
          "done" -> Item.Card.State.DONE
          "failed" -> Item.Card.State.FAILED
          else -> Item.Card.State.OPEN
        },
        o.text("note")
      )
      "notice" -> Item.Notice(
        id,
        o.optString("text"),
        tone(o.optString("tone")),
        o.optJSONObject("action")?.let(::action)
      )
      "day" -> Item.Day(id, o.optString("text"))
      else -> null
    }
  }

  private fun action(o: JSONObject) =
    Action(o.optString("id"), o.optString("label"), o.optBoolean("main"))

  private fun part(o: JSONObject): Part? = when (o.optString("as")) {
    "text" -> Part.Text(o.optString("text"))
    "before" -> Part.Before(o.text("label"), o.optString("text"))
    "after" -> Part.After(o.text("label"), o.optString("text"))
    "facts" -> Part.Facts(o.list("facts") { it.optString("label") to it.optString("value") })
    "link" -> Part.Link(o.optString("title"), o.text("detail"), o.optString("href"))
    else -> null
  }

  private fun blocks(array: JSONArray): List<Block> =
    (0 until array.length()).mapNotNull { i -> array.optJSONObject(i)?.let(::block) }

  private fun block(o: JSONObject): Block? = when (o.optString("type")) {
    "heading" -> Block.Heading(o.optInt("level", 1).coerceIn(1, 3), spans(o.optJSONArray("spans")))
    "text" -> Block.Text(spans(o.optJSONArray("spans")))
    "list" -> Block.Bullets(
      o.list("items") { e ->
        ListEntry(
          spans(e.optJSONArray("spans")),
          e.optInt("depth"),
          e.optString("marker", "•"),
          if (e.isNull("checked")) null else e.optBoolean("checked")
        )
      }
    )
    "code" -> Block.Code(o.text("lang"), o.optString("text"))
    "quote" -> Block.Quote(o.optJSONArray("blocks")?.let(::blocks) ?: emptyList())
    "table" -> Block.Table(
      o.strings("align").map {
        when (it) {
          "center" -> Align.CENTER
          "right" -> Align.RIGHT
          else -> Align.LEFT
        }
      },
      cells(o.optJSONArray("head")),
      o.optJSONArray("rows")?.let { rows ->
        (0 until rows.length()).map { cells(rows.optJSONArray(it)) }
      } ?: emptyList()
    )
    "rule" -> Block.Rule
    else -> null
  }

  private fun cells(array: JSONArray?): List<List<Span>> =
    if (array == null) emptyList() else (0 until array.length()).map { spans(array.optJSONArray(it)) }

  private fun spans(array: JSONArray?): List<Span> {
    if (array == null) return emptyList()
    return (0 until array.length()).mapNotNull { i ->
      val o = array.optJSONObject(i) ?: return@mapNotNull null
      val chip = o.optJSONObject("chip")
      if (chip != null) {
        ChipSpan(
          chip.optString("title"),
          if (chip.isNull("progress")) null else chip.optDouble("progress").toFloat(),
          tone(chip.optString("tone")),
          o.optString("href")
        )
      } else {
        TextSpan(
          o.optString("text"),
          o.optBoolean("bold"),
          o.optBoolean("italic"),
          o.optBoolean("code"),
          o.optBoolean("strike"),
          o.text("href")
        )
      }
    }
  }

  private fun file(o: JSONObject) = ChatFile(
    o.optString("id"),
    o.optString("name"),
    if (o.isNull("size")) null else o.optDouble("size"),
    o.text("type"),
    o.text("uri")
  )

  private fun tone(name: String) = when (name) {
    "waiting" -> Tone.WAITING
    "broken" -> Tone.BROKEN
    else -> Tone.PLAIN
  }

  /** `optString` gives "null" for a JSON null. */
  private fun JSONObject.text(name: String): String? =
    if (isNull(name)) null else optString(name).ifEmpty { null }

  private fun <T> JSONObject.list(name: String, read: (JSONObject) -> T): List<T> {
    val array = optJSONArray(name) ?: return emptyList()
    return (0 until array.length()).mapNotNull { array.optJSONObject(it) }.map(read)
  }

  private fun JSONObject.strings(name: String): List<String> {
    val array = optJSONArray(name) ?: return emptyList()
    return (0 until array.length()).map { array.optString(it) }
  }
}
