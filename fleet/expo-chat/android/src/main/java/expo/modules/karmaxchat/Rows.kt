package expo.modules.karmaxchat

/*
 * The list shows rows, not items: every block of an answer is a row of its own, and every
 * entry of a list. A long answer is then only as expensive as what one sees of it, and what
 * grows at its end touches nothing above.
 */

enum class Look { BODY, TITLE, HEADING, SMALL }

/** Where a row stands: what is above it and how deep it is quoted. */
data class Place(val gap: Int, val quote: Int = 0, val joined: Boolean = false)

sealed class Row {
  abstract val key: String
  abstract val item: String
  abstract val place: Place

  /** How many characters it adds to the stream. */
  open val size: Int get() = 0

  /** When what is new in it arrived; null = it was always there. */
  var fade: Long? = null

  data class Text(
    override val key: String,
    override val item: String,
    override val place: Place,
    val spans: List<Span>,
    val look: Look,
    val marker: String? = null,
    val checked: Boolean? = null,
    /** In widths of the body size. */
    val indent: Float = 0f,
    /** How much of the indent belongs to the marker. */
    val column: Float = 0f,
    val shown: Int = Int.MAX_VALUE,
    val live: Boolean = false
  ) : Row() {
    override val size = length(spans)
  }

  data class Code(
    override val key: String,
    override val item: String,
    override val place: Place,
    val lang: String?,
    val text: String,
    val shown: Int = Int.MAX_VALUE,
    val live: Boolean = false
  ) : Row() {
    override val size get() = text.length
  }

  data class Table(
    override val key: String,
    override val item: String,
    override val place: Place,
    val table: Block.Table,
    val shown: Int = Int.MAX_VALUE,
    val live: Boolean = false
  ) : Row() {
    val lines = listOf(table.head) + table.rows
    override val size = lines.sumOf(::width)
    fun width(line: List<List<Span>>) = line.sumOf(::length).coerceAtLeast(1)
  }

  data class Rule(
    override val key: String,
    override val item: String,
    override val place: Place
  ) : Row() {
    override val size get() = 1
  }

  data class Mine(override val place: Place, val mine: Item.Mine, val late: Boolean) : Row() {
    override val key get() = mine.id
    override val item get() = mine.id
  }

  data class Work(override val place: Place, val work: Item.Work) : Row() {
    override val key get() = work.id
    override val item get() = work.id
  }

  data class Ask(override val place: Place, val ask: Item.Ask) : Row() {
    override val key get() = ask.id
    override val item get() = ask.id
  }

  data class Card(override val place: Place, val card: Item.Card) : Row() {
    override val key get() = card.id
    override val item get() = card.id
  }

  data class Notice(override val place: Place, val notice: Item.Notice) : Row() {
    override val key get() = notice.id
    override val item get() = notice.id
  }

  data class Day(override val place: Place, val day: Item.Day) : Row() {
    override val key get() = day.id
    override val item get() = day.id
  }

  /** `work`: what it does now stands beside it, not in a row of its own. */
  data class Figure(override val place: Place, val work: Item.Work?) : Row() {
    override val key get() = "\u0000figure"
    override val item get() = key
  }
}

/** The same row, with another distance to what is above it. */
fun Row.spaced(gap: Int): Row {
  if (place.gap == gap) return this
  val next = place.copy(gap = gap)
  return when (this) {
    is Row.Text -> copy(place = next)
    is Row.Code -> copy(place = next)
    is Row.Table -> copy(place = next)
    is Row.Rule -> copy(place = next)
    is Row.Mine -> copy(place = next)
    is Row.Work -> copy(place = next)
    is Row.Ask -> copy(place = next)
    is Row.Card -> copy(place = next)
    is Row.Notice -> copy(place = next)
    is Row.Day -> copy(place = next)
    is Row.Figure -> copy(place = next)
  }
}

class Flattener(private val style: Style) {
  /** What belongs together stands closer. */
  fun gap(before: Item?, item: Item): Int = when {
    item is Item.Work -> style.itemGap * 3 / 4
    item is Item.Reply && before is Item.Work -> style.itemGap / 2
    item is Item.Mine && before is Item.Mine -> style.px(6f)
    else -> style.itemGap
  }

  fun rows(item: Item, late: Boolean = false): List<Row> = when (item) {
    is Item.Mine -> listOf(Row.Mine(Place(style.itemGap), item, late))
    is Item.Reply -> answer(item.id, item.blocks, !item.done)
    is Item.Work -> listOf(Row.Work(Place(style.itemGap * 3 / 4), item))
    is Item.Ask -> listOf(Row.Ask(Place(style.itemGap), item))
    is Item.Card -> listOf(Row.Card(Place(style.itemGap), item))
    is Item.Notice -> listOf(Row.Notice(Place(style.itemGap), item))
    is Item.Day -> listOf(Row.Day(Place(style.itemGap), item))
  }

  fun answer(id: String, blocks: List<Block>, live: Boolean): List<Row> {
    val out = ArrayList<Row>()
    walk(id, id, blocks, 0, live, out)
    return out
  }

  private fun walk(
    prefix: String, item: String, blocks: List<Block>, quote: Int, live: Boolean, out: ArrayList<Row>
  ) {
    blocks.forEachIndexed { i, block ->
      val key = "$prefix/$i"
      val first = i == 0
      val gap = when {
        out.isEmpty() -> style.itemGap
        first && quote > 0 -> style.blockGap
        block is Block.Heading -> style.blockGap * 2
        blocks.getOrNull(i - 1) is Block.Heading -> style.blockGap * 3 / 5
        else -> style.blockGap
      }
      // A bar runs on through the space between two rows of the same quote.
      val place = Place(gap, quote, quote > 0 && !first)
      when (block) {
        is Block.Heading -> out.add(
          Row.Text(
            key, item, place, block.spans,
            when (block.level) {
              1 -> Look.TITLE
              2 -> Look.HEADING
              else -> Look.SMALL
            },
            live = live
          )
        )
        is Block.Text -> out.add(Row.Text(key, item, place, block.spans, Look.BODY, live = live))
        is Block.Bullets -> {
          val widest = block.items.filter { it.checked == null }.maxOfOrNull { it.marker.length } ?: 1
          // Bullets and single figures stand in the same column.
          val column = if (widest > 2) 0.6f * widest + 0.4f else 1.375f
          block.items.forEachIndexed { j, entry ->
            out.add(
              Row.Text(
                "$key/$j", item,
                if (j == 0) place else Place(style.px(8f), quote, quote > 0),
                entry.spans, Look.BODY, entry.marker, entry.checked,
                indent = column + entry.depth.coerceAtMost(4) * 1.375f,
                column = column,
                live = live
              )
            )
          }
        }
        is Block.Code -> out.add(Row.Code(key, item, place, block.lang, block.text, live = live))
        is Block.Table -> out.add(Row.Table(key, item, place, block, live = live))
        is Block.Rule -> out.add(Row.Rule(key, item, place))
        is Block.Quote -> walk(key, item, block.blocks, quote + 1, live, out)
      }
    }
  }
}

/**
 * How far an answer that is still being written is shown. Text comes in bursts from the
 * network and leaves here as an even stream of whole words: a word is never shown in part,
 * so it never jumps to the next line while it grows.
 */
class Reveal {
  /** Characters over all rows. */
  var position = 0
    private set
  private var credit = 0f

  /** What was still waiting after the last step, and the even pace of a burst; 0 = none. */
  private var left = 0f
  private var even = 0f

  fun all(rows: List<Row>) {
    position = rows.sumOf { it.size }
    credit = 0f
    left = 0f
    even = 0f
  }

  /**
   * Lets out what is due. `closed`: nothing more is coming at the end.
   */
  fun advance(rows: List<Row>, dt: Float, closed: Boolean): Boolean {
    val before = position
    // What waits, in beats; an estimate is enough, it only sets the pace.
    val waiting = (rows.sumOf { it.size } - position) / 5.5f
    if (waiting <= 0f) {
      credit = 0f
      left = 0f
      even = 0f
      return false
    }
    // Small pieces are caught up with at once. A burst flows at one even pace until it is out,
    // and what comes meanwhile flows with it: the end arriving does not hurry the beginning.
    if (waiting - left >= BURST) even = maxOf(even, waiting / minOf(LONGEST, 0.6f + waiting * 0.005f))
    credit += (if (even > 0f) maxOf(even, waiting / LONGEST) else maxOf(CALM, waiting / BEHIND)) * dt
    while (credit > 0f) {
      val step = next(rows, closed)
      if (step == 0L) {
        credit = 0f
        break
      }
      position = (step ushr 8).toInt()
      credit -= (step and 0xFF).toFloat()
    }
    left = (rows.sumOf { it.size } - position) / 5.5f
    return position != before
  }

  /** The end of the next word, line or row of a table, and its beats in the lowest byte; 0 = none yet. */
  private fun next(rows: List<Row>, closed: Boolean): Long {
    var start = 0
    for ((i, row) in rows.withIndex()) {
      val end = start + row.size
      if (position >= end && end > start || row.size == 0) {
        start = end
        continue
      }
      val whole = closed || i < rows.lastIndex
      return when (row) {
        is Row.Text -> step(start + word(raw(row.spans), position - start, whole), 1)
        is Row.Code -> step(start + line(row.text, position - start, whole), 2)
        is Row.Table -> step(start + line(row, position - start, whole), 3)
        else -> step(end, 1)
      }
    }
    return 0L
  }

  private fun step(at: Int, beats: Int): Long = if (at <= position) 0L else (at.toLong() shl 8) or beats.toLong()

  private fun word(text: String, from: Int, whole: Boolean): Int {
    var at = from
    while (at < text.length && text[at].isWhitespace()) at++
    val begin = at
    while (at < text.length && !text[at].isWhitespace()) {
      at++
      // Scripts without spaces, and very long addresses.
      if (Character.isIdeographic(text.codePointAt(at - 1)) || at - begin >= LONG) {
        if (at < text.length && Character.isLowSurrogate(text[at])) at++
        return at
      }
    }
    if (at == text.length && !whole) return from
    while (at < text.length && text[at].isWhitespace()) at++
    return at
  }

  private fun line(text: String, from: Int, whole: Boolean): Int {
    val end = text.indexOf('\n', from)
    return if (end >= 0) end + 1 else if (whole) text.length else from
  }

  private fun line(row: Row.Table, from: Int, whole: Boolean): Int {
    var at = 0
    row.lines.forEachIndexed { i, line ->
      val end = at + row.width(line)
      if (end > from) return if (whole || i < row.lines.lastIndex) end else from
      at = end
    }
    return at
  }

  /** The rows as far as they are shown. */
  fun cut(rows: List<Row>): List<Row> {
    val out = ArrayList<Row>(rows.size)
    var start = 0
    for (row in rows) {
      if (start >= position) break
      val left = position - start
      out.add(
        if (left >= row.size) {
          row
        } else when (row) {
          is Row.Text -> row.copy(shown = left)
          is Row.Code -> row.copy(shown = left)
          is Row.Table -> row.copy(shown = left)
          else -> row
        }
      )
      start += row.size
    }
    return out
  }

  companion object {
    /** Words in a second while little waits, and never further behind than this. */
    private const val CALM = 22f
    private const val BEHIND = 0.45f

    /** So many words at once are not a gust any more, and the longest time a burst is written in. */
    private const val BURST = 60f
    private const val LONGEST = 3.5f
    private const val LONG = 32
  }
}
