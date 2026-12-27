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

class Flattener(private val style: Style) {
  fun rows(item: Item, late: Boolean = false): List<Row> = when (item) {
    is Item.Mine -> listOf(Row.Mine(Place(style.itemGap), item, late))
    is Item.Reply -> answer(item.id, item.blocks, !item.done)
    is Item.Work -> listOf(Row.Work(Place(style.itemGap), item))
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
        block is Block.Heading -> (style.blockGap * HEADING).toInt()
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
          val column = if (widest > 1) 0.62f * widest + 0.5f else 1.35f
          block.items.forEachIndexed { j, entry ->
            out.add(
              Row.Text(
                "$key/$j", item,
                if (j == 0) place else Place(style.blockGap * 2 / 5, quote, quote > 0),
                entry.spans, Look.BODY, entry.marker, entry.checked,
                indent = column + entry.depth.coerceAtMost(4) * 1.35f,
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

  companion object {
    private const val HEADING = 1.6f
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

  fun all(rows: List<Row>) {
    position = rows.sumOf { it.size }
    credit = 0f
  }

  /** `closed`: nothing more is coming at the end, for now or for good. true = something new is shown. */
  fun advance(rows: List<Row>, dt: Float, closed: Boolean): Boolean {
    val total = rows.sumOf { it.size }
    if (position >= total) {
      position = total
      credit = 0f
      return false
    }
    // The further behind, the faster; never slower than somebody reads.
    credit += maxOf(SLOWEST, (total - position) * HURRY) * dt
    val next = stop(rows, position + credit.toInt(), closed)
    if (next <= position) {
      credit = credit.coerceAtMost(LONG.toFloat())
      return false
    }
    credit = (credit - (next - position)).coerceIn(-LONG.toFloat(), LONG.toFloat())
    position = next
    return true
  }

  /** The last end of a word that is not after `wanted`. */
  private fun stop(rows: List<Row>, wanted: Int, closed: Boolean): Int {
    var start = 0
    for ((i, row) in rows.withIndex()) {
      val end = start + row.size
      if (wanted < end || i == rows.lastIndex) {
        val text = when (row) {
          is Row.Text -> raw(row.spans)
          is Row.Code -> row.text
          is Row.Table -> return table(row, start, wanted, closed || i < rows.lastIndex)
          else -> return if (wanted >= end) end else start
        }
        if (wanted >= end && (closed || i < rows.lastIndex)) return end
        var at = minOf(wanted - start, text.length)
        while (at > 0 && !breaks(text, at)) at--
        val from = (position - start).coerceAtLeast(0)
        // Scripts without spaces, and very long addresses.
        if (at <= from && wanted - start - from > LONG) {
          at = minOf(wanted - start, text.length)
          if (at < text.length && Character.isLowSurrogate(text[at])) at--
        }
        return start + at
      }
      start = end
    }
    return start
  }

  private fun breaks(text: String, at: Int) =
    text[at - 1].isWhitespace() || text[at - 1] == '\uFFFC' ||
      Character.isIdeographic(text[at - 1].code)

  /** A table comes line by line. */
  private fun table(row: Row.Table, start: Int, wanted: Int, closed: Boolean): Int {
    var at = start
    row.lines.forEachIndexed { i, line ->
      val next = at + row.width(line)
      if (next > wanted || i == row.lines.lastIndex && !closed) return at
      at = next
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
    private const val SLOWEST = 45f
    private const val HURRY = 3.2f
    private const val LONG = 32
  }
}
