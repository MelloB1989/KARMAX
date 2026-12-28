package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.content.Context
import android.util.LruCache
import android.view.GestureDetector
import android.view.MotionEvent
import android.view.View
import java.util.concurrent.Executor

data class Words(private val all: Map<String, String>) {
  operator fun get(name: String): String = all[name] ?: ""

  fun with(name: String, vararg values: Pair<String, String>): String {
    var text = this[name]
    for ((k, v) in values) text = text.replace("{$k}", v)
    return text
  }

  /** For somebody who listens: the word that says what the text is, and the text. */
  fun said(name: String, text: String) = if (this[name].isEmpty()) text else this[name] + ": " + text

  /** "12 s", "2 min", "1 h 5 min". */
  fun time(seconds: Int): String = when {
    seconds < 60 -> with("seconds", "n" to seconds.toString())
    seconds < 3600 -> with("minutes", "n" to (seconds / 60).toString())
    else -> {
      val hours = with("hours", "n" to (seconds / 3600).toString())
      val rest = seconds % 3600 / 60
      if (rest == 0) hours else hours + " " + with("minutes", "n" to rest.toString())
    }
  }
}

/** What a row can ask of the chat. */
interface Host {
  fun link(url: String)
  fun action(item: String, action: String)
  fun answer(question: String, answers: List<Answer>)
  fun retry(id: String)
  fun menu(row: Row, view: View, x: Float, y: Float)
  fun copy(text: String)
  fun open(item: String, file: ChatFile)

  /** Where a picture is on the device. null: it is asked for. Empty: it could not be had. */
  fun picture(file: ChatFile): String?

  /** A row opened or folded: it has another height now. */
  fun resized(key: String)
}

/** What somebody has chosen in a question before it is sent. */
class Picks(count: Int) {
  val choices = List(count) { LinkedHashSet<Int>() }
  val own = MutableList(count) { "" }
}

/** What all rows share. A new look or new words make a new one. */
class Stage(val context: Context, val style: Style, val words: Words, val host: Host) {
  val moon = MoonPainter(style.colors.moon, style.dp(1f), style.theme.moon)
  val mine = MineGround(style.colors)

  /** The width of a page: a tablet does not get lines nobody can follow. */
  fun side(width: Int): Int = maxOf(style.gutter, (width - style.px(720f * style.scale.coerceAtMost(1.3f))) / 2)

  private class Laid(val width: Int, val text: GrowingText)

  private val layouts = LruCache<String, Laid>(500)

  /** The layout of a text row, kept while one scrolls. */
  fun layout(row: Row.Text, width: Int): GrowingText {
    val inner = width - 2 * side(width) - inset(row)
    val kept = layouts.get(row.key)
    if (kept != null && kept.width == inner) return kept.text
    val text = GrowingText(style, look(row), inner.coerceAtLeast(style.px(40f)), moon)
    layouts.put(row.key, Laid(inner, text))
    return text
  }

  /** Lays out what will soon be scrolled into view, before it is. */
  fun prepare(rows: List<Row>, width: Int, on: Executor) {
    if (width <= 0) return
    // From the end, where the reader is; not more than stays in the cache.
    val texts = rows.filterIsInstance<Row.Text>().filter { !it.live && layouts.get(it.key) == null }.takeLast(300)
    if (texts.isEmpty()) return
    on.execute {
      // Its own painter: the one on the screen is in use.
      val own = MoonPainter(style.colors.moon, style.dp(1f), style.theme.moon)
      for (row in texts.asReversed()) {
        if (layouts.get(row.key) != null) continue
        val inner = width - 2 * side(width) - inset(row)
        val text = GrowingText(style, look(row), inner.coerceAtLeast(style.px(40f)), own)
        text.set(row.spans)
        synchronized(layouts) {
          if (layouts.get(row.key) == null) layouts.put(row.key, Laid(inner, text))
        }
      }
    }
  }

  fun look(row: Row.Text) = when (row.look) {
    Look.BODY -> if (row.place.quote > 0) style.quiet else style.body
    Look.TITLE -> style.headings[0]
    Look.HEADING -> style.headings[1]
    Look.SMALL -> style.headings[2]
  }

  fun inset(row: Row.Text) = quoteInset(row.place) + (row.indent * style.body.paint.textSize).toInt()

  fun quoteInset(place: Place) = place.quote * style.px(16f)

  /** The menu that is open. */
  var menu: android.widget.PopupWindow? = null

  // What the reader opened or chose outlives the views that show it.
  val open = HashSet<String>()
  val picks = HashMap<String, Picks>()

  fun takeOver(from: Stage) {
    open.addAll(from.open)
    picks.putAll(from.picks)
  }
}

interface RowView {
  fun bind(row: Row)
}

/** Tap and long press for a view that draws itself. */
@SuppressLint("ClickableViewAccessibility")
class Taps(view: View, private val tap: (Float, Float) -> Boolean, private val hold: (Float, Float) -> Unit) :
  View.OnTouchListener {
  private val detector = GestureDetector(
    view.context,
    object : GestureDetector.SimpleOnGestureListener() {
      override fun onDown(e: MotionEvent) = true
      override fun onSingleTapUp(e: MotionEvent) = tap(e.x, e.y)
      override fun onLongPress(e: MotionEvent) = hold(e.x, e.y)
    }
  )

  init {
    view.setOnTouchListener(this)
  }

  override fun onTouch(v: View, event: MotionEvent) = detector.onTouchEvent(event)
}
