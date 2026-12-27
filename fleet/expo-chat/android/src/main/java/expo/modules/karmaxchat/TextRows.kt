package expo.modules.karmaxchat

import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.text.TextPaint
import android.text.TextUtils
import android.view.View
import android.view.ViewGroup
import android.widget.HorizontalScrollView
import androidx.core.view.ViewCompat
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.roundToInt

/** Draws the bars of a quote; `top` is where the content begins. */
private fun quoteBars(canvas: Canvas, stage: Stage, place: Place, left: Int, height: Int, paint: Paint) {
  if (place.quote == 0) return
  val style = stage.style
  paint.color = style.colors.line
  val from = if (place.joined) 0f else place.gap.toFloat()
  for (i in 0 until place.quote) {
    val x = left + i * style.px(16f).toFloat()
    canvas.drawRect(x, from, x + style.dp(2f), height.toFloat(), paint)
  }
}

/** A paragraph, a heading, or one entry of a list. */
class TextRowView(private val stage: Stage) : View(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Text? = null
  private var text: GrowingText? = null
  private var laidFor = 0
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val marker = TextPaint(style.quiet.paint)
  private val box = RectF()
  private val tick = Path()
  private val actions = ArrayList<Int>()

  init {
    Taps(this, ::tap) { x, y -> row?.let { stage.host.menu(it, this, x, y) } }
  }

  override fun bind(row: Row) {
    row as Row.Text
    val old = this.row
    this.row = row
    if (width > 0 && old?.key == row.key && old.place == row.place && old.indent == row.indent && laidFor == width) {
      val before = text?.height
      fill(row, width)
      // Most words do not make a new line, and then nothing has to move.
      if (text?.height != before) requestLayout()
    } else {
      text = null
      requestLayout()
    }
    invalidate()
    if (old != row) speak(row)
  }

  private fun fill(row: Row.Text, width: Int) {
    val layout = stage.layout(row, width)
    layout.set(row.spans, row.shown, row.fade)
    row.fade = null
    text = layout
    laidFor = width
  }

  private fun speak(row: Row.Text) {
    for (id in actions) ViewCompat.removeAccessibilityAction(this, id)
    actions.clear()
    if (row.live) {
      importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
      return
    }
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_YES
    contentDescription = if (row.marker != null && row.checked == null) {
      row.marker + " " + plain(row.spans)
    } else {
      plain(row.spans)
    }
    ViewCompat.setAccessibilityHeading(this, row.look != Look.BODY)
    for (span in row.spans) {
      val (name, href) = when (span) {
        is TextSpan -> span.text to (span.href ?: continue)
        is ChipSpan -> span.title to span.href
      }
      actions.add(
        ViewCompat.addAccessibilityAction(this, name) { _, _ ->
          stage.host.link(href)
          true
        }
      )
    }
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    if (text == null || laidFor != width) fill(row, width)
    setMeasuredDimension(width, row.place.gap + (text?.height ?: 0))
  }

  private fun textLeft(row: Row.Text) = stage.side(width) + stage.inset(row)

  override fun onDraw(canvas: Canvas) {
    val row = row ?: return
    val text = text ?: return
    val now = SystemClock.uptimeMillis()
    quoteBars(canvas, stage, row.place, stage.side(width), height, paint)
    val left = textLeft(row).toFloat()
    val top = row.place.gap.toFloat()
    val more = text.draw(canvas, left, top, now, paint)
    if (row.marker != null) mark(canvas, row, left, top + text.firstBaseline)
    if (more) postInvalidateOnAnimation()
  }

  private fun mark(canvas: Canvas, row: Row.Text, left: Float, baseline: Float) {
    val size = style.body.paint.textSize
    val middle = baseline - size * 0.35f
    when {
      row.checked != null -> {
        val s = size * 1.02f
        val x = left - size * 1.35f
        box.set(x, middle - s / 2, x + s, middle + s / 2)
        if (row.checked) {
          paint.color = style.colors.accent
          canvas.drawRoundRect(box, s * 0.3f, s * 0.3f, paint)
          tick(tick, box)
          line(paint, style.colors.onAccent, s * 0.13f)
          canvas.drawPath(tick, paint)
        } else {
          line(paint, style.colors.muted, style.dp(1.5f))
          canvas.drawRoundRect(box, s * 0.3f, s * 0.3f, paint)
        }
        paint.style = Paint.Style.FILL
      }
      row.marker == "•" -> {
        paint.color = style.colors.muted
        val x = left - size * 0.88f
        if (row.indent > 1.5f) {
          line(paint, style.colors.muted, style.dp(1.25f))
          canvas.drawCircle(x, middle, size * 0.14f, paint)
          paint.style = Paint.Style.FILL
        } else {
          canvas.drawCircle(x, middle, size * 0.155f, paint)
        }
      }
      else -> {
        val sign = row.marker ?: return
        marker.fontFeatureSettings = "tnum"
        canvas.drawText(sign, left - size * 0.5f - marker.measureText(sign), baseline, marker)
      }
    }
  }

  private fun tap(x: Float, y: Float): Boolean {
    val row = row ?: return false
    val url = text?.link(x - textLeft(row), y - row.place.gap) ?: return false
    stage.host.link(url)
    return true
  }
}

fun line(paint: Paint, color: Int, width: Float) {
  paint.color = color
  paint.style = Paint.Style.STROKE
  paint.strokeWidth = width
  paint.strokeCap = Paint.Cap.ROUND
  paint.strokeJoin = Paint.Join.ROUND
}

fun tick(path: Path, box: RectF) {
  path.rewind()
  path.moveTo(box.left + box.width() * 0.27f, box.top + box.height() * 0.52f)
  path.lineTo(box.left + box.width() * 0.44f, box.top + box.height() * 0.69f)
  path.lineTo(box.left + box.width() * 0.74f, box.top + box.height() * 0.34f)
}

class RuleRowView(private val stage: Stage) : View(stage.context), RowView {
  private val paint = Paint()
  private var place = Place(0)

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  override fun bind(row: Row) {
    place = row.place
    requestLayout()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) =
    setMeasuredDimension(MeasureSpec.getSize(widthMeasureSpec), place.gap + stage.style.hairline + stage.style.px(4f))

  override fun onDraw(canvas: Canvas) {
    val side = stage.side(width).toFloat()
    quoteBars(canvas, stage, place, side.toInt(), height, paint)
    paint.color = stage.style.colors.line
    val y = place.gap + stage.style.dp(4f)
    canvas.drawRect(side + stage.quoteInset(place), y, width - side, y + stage.style.hairline, paint)
  }
}

/** Code on a ground of its own; long lines scroll, the page does not. */
class CodeRowView(private val stage: Stage) : ViewGroup(stage.context), RowView {
  private val style = stage.style
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val box = RectF()
  private var row: Row.Code? = null
  private val body = Body()
  private val scroll = HorizontalScrollView(context).apply {
    isHorizontalScrollBarEnabled = false
    overScrollMode = OVER_SCROLL_NEVER
    clipToPadding = false
    isHorizontalFadingEdgeEnabled = true
    setFadingEdgeLength(style.px(18f))
    addView(body)
  }
  private val copy = CopyButton(stage) { stage.host.copy(row?.text ?: "") }

  init {
    setWillNotDraw(false)
    addView(scroll)
    addView(copy)
    val hold = { v: View, x: Float, y: Float -> row?.let { stage.host.menu(it, v, x, y) } }
    Taps(body, { _, _ -> false }) { x, y -> hold(body, x, y) }
  }

  private inner class Body : View(context) {
    var text: GrowingText? = null
    private val ground = Paint(Paint.ANTI_ALIAS_FLAG)

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) = setMeasuredDimension(
      ceil(text?.used ?: 0f).toInt() + 2 * style.px(14f), text?.height ?: 0
    )

    override fun onDraw(canvas: Canvas) {
      if (text?.draw(canvas, style.dp(14f), 0f, SystemClock.uptimeMillis(), ground) == true) {
        postInvalidateOnAnimation()
      }
    }
  }

  override fun bind(row: Row) {
    row as Row.Code
    val old = this.row
    this.row = row
    if (old?.key != row.key || body.text == null) {
      body.text = GrowingText(style, style.mono, 0, stage.moon, wrap = false)
      scroll.scrollTo(0, 0)
    }
    val text = body.text!!
    val height = text.height
    val wide = text.used
    text.set(words(row.text), row.shown, row.fade)
    row.fade = null
    copy.visibility = if (row.live) INVISIBLE else VISIBLE
    body.importantForAccessibility =
      if (row.live) IMPORTANT_FOR_ACCESSIBILITY_NO else IMPORTANT_FOR_ACCESSIBILITY_YES
    body.contentDescription = if (row.live) null else row.text
    if (old?.key != row.key || old.place != row.place || old.lang != row.lang ||
      text.height != height || text.used > wide
    ) {
      body.requestLayout()
      requestLayout()
    }
    body.invalidate()
    invalidate()
  }

  private val bar get() = max(style.px(40f), style.factMedium.lineHeight + style.px(14f))

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    val inner = width - 2 * stage.side(width) - stage.quoteInset(row.place)
    scroll.measure(exactly(inner), MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED))
    copy.measure(MeasureSpec.makeMeasureSpec(inner, MeasureSpec.AT_MOST), exactly(max(bar, style.target)))
    setMeasuredDimension(width, row.place.gap + bar + scroll.measuredHeight + style.px(14f))
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val row = row ?: return
    val side = stage.side(width)
    val left = side + stage.quoteInset(row.place)
    val top = row.place.gap
    scroll.layout(left, top + bar, width - side, top + bar + scroll.measuredHeight)
    val up = top + (bar - copy.measuredHeight) / 2
    copy.layout(width - side - copy.measuredWidth, up, width - side, up + copy.measuredHeight)
  }

  override fun onDraw(canvas: Canvas) {
    val row = row ?: return
    val side = stage.side(width)
    quoteBars(canvas, stage, row.place, side, height, paint)
    val left = side + stage.quoteInset(row.place).toFloat()
    box.set(left, row.place.gap.toFloat(), (width - side).toFloat(), height.toFloat())
    paint.color = style.colors.surface
    val r = style.dp(style.theme.code)
    canvas.drawRoundRect(box, r, r, paint)
    if (row.lang != null) {
      val p = style.factMedium.paint
      canvas.drawText(row.lang, left + style.dp(14f), row.place.gap + bar / 2f + p.textSize * 0.35f, p)
    }
  }
}

fun exactly(size: Int) = View.MeasureSpec.makeMeasureSpec(size.coerceAtLeast(0), View.MeasureSpec.EXACTLY)

/** "Copy", and for a moment "Copied". */
class CopyButton(private val stage: Stage, private val copy: () -> Unit) : View(stage.context) {
  private val style = stage.style
  private val paint = TextPaint(style.factMedium.paint)
  private var copied = false
  private val back = Runnable {
    copied = false
    requestLayout()
    invalidate()
  }

  init {
    isClickable = true
    contentDescription = stage.words["copy"]
    background = ripple(style, 0, style.dp(style.theme.code))
    setOnClickListener {
      copy()
      copied = true
      requestLayout()
      invalidate()
      removeCallbacks(back)
      postDelayed(back, 1600)
    }
  }

  private val word get() = stage.words[if (copied) "copied" else "copy"]

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) = setMeasuredDimension(
    max(style.target, ceil(paint.measureText(word)).toInt() + style.px(28f)),
    MeasureSpec.getSize(heightMeasureSpec)
  )

  override fun onDraw(canvas: Canvas) {
    paint.color = if (copied) style.colors.text else style.colors.muted
    canvas.drawText(
      word, (width - paint.measureText(word)) / 2, height / 2f + paint.textSize * 0.35f, paint
    )
  }
}

/** A table keeps its columns and scrolls by itself, out over the edge of the page. */
class TableRowView(private val stage: Stage) : HorizontalScrollView(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Table? = null
  private val grid = Grid()
  private val paint = Paint()

  init {
    isHorizontalScrollBarEnabled = false
    overScrollMode = OVER_SCROLL_NEVER
    clipToPadding = false
    isFillViewport = false
    addView(grid)
    Taps(grid, grid::tap) { x, y -> row?.let { stage.host.menu(it, grid, x, y) } }
  }

  override fun bind(row: Row) {
    row as Row.Table
    val old = this.row
    this.row = row
    grid.set(row, old?.takeIf { it.key == row.key })
    if (old?.key != row.key) scrollTo(0, 0)
    grid.importantForAccessibility =
      if (row.live) IMPORTANT_FOR_ACCESSIBILITY_NO else IMPORTANT_FOR_ACCESSIBILITY_YES
    // Line by line, each value with the name of its column.
    grid.contentDescription = if (row.live) null else row.table.rows.joinToString(". ") { line ->
      line.mapIndexed { i, cell ->
        val head = row.table.head.getOrNull(i)?.let(::plain).orEmpty()
        if (head.isEmpty()) plain(cell) else head + ": " + plain(cell)
      }.joinToString(", ")
    }
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val side = stage.side(MeasureSpec.getSize(widthMeasureSpec))
    val place = row?.place ?: Place(0)
    setPadding(side + stage.quoteInset(place), place.gap, side, 0)
    grid.room = MeasureSpec.getSize(widthMeasureSpec) - 2 * side - stage.quoteInset(place)
    super.onMeasure(widthMeasureSpec, heightMeasureSpec)
  }

  override fun dispatchDraw(canvas: Canvas) {
    val row = row ?: return
    super.dispatchDraw(canvas)
    if (row.place.quote > 0) {
      canvas.save()
      canvas.translate(scrollX.toFloat(), 0f)
      quoteBars(canvas, stage, row.place, stage.side(width), height, paint)
      canvas.restore()
    }
  }

  private inner class Grid : View(context) {
    var room = 0
      set(value) {
        if (field != value) {
          field = value
          columns = IntArray(0)
        }
      }
    private var row: Row.Table? = null
    private var cells: List<List<GrowingText>> = emptyList()
    private var columns = IntArray(0)
    private var tops = IntArray(0)
    private val arrivals = HashMap<Int, Long>()
    private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
    private val head = TextStyle(TextPaint(style.factMedium.paint), style.factMedium.lineHeight)
    private val across = style.px(12f)
    private val down = style.px(10f)

    fun set(next: Row.Table, old: Row.Table?) {
      val before = if (old == null) 0 else lines(old)
      val after = lines(next)
      if (old == null) arrivals.clear()
      next.fade?.let { at -> for (i in before until after) arrivals[i] = at }
      next.fade = null
      if (old == null || old.table != next.table) columns = IntArray(0)
      row = next
      if (old == null || before != after || columns.isEmpty() || old.place != next.place) requestLayout()
      invalidate()
    }

    private fun lines(row: Row.Table): Int {
      var left = row.shown
      var n = 0
      for (line in row.lines) {
        if (left <= 0) break
        left -= row.width(line)
        n++
      }
      return n
    }

    private fun lay(row: Row.Table) {
      val count = row.lines.maxOf { it.size }.coerceAtLeast(1)
      val limit = min(room * 0.72f, style.dp(260f) * style.scale).toInt().coerceAtLeast(style.px(80f))
      val wide = IntArray(count)
      row.lines.forEachIndexed { i, line ->
        val base = if (i == 0) head else style.body
        line.forEachIndexed { c, cell ->
          if (wide[c] < limit) {
            val probe = GrowingText(style, base, limit, stage.moon)
            if (length(cell) > 0) {
              probe.set(cell)
              wide[c] = maxOf(wide[c], ceil(probe.used).toInt() + 1)
            }
          }
        }
      }
      for (c in wide.indices) wide[c] = wide[c].coerceIn(style.px(28f), limit)
      // A small table takes the whole width: what is left goes to the columns alike.
      val used = wide.sum() + 2 * across * count
      if (used < room) {
        val share = (room - used) / count
        for (c in wide.indices) wide[c] += share
      }
      columns = wide
      cells = row.lines.mapIndexed { i, line ->
        val base = if (i == 0) head else style.body
        line.mapIndexed { c, cell ->
          GrowingText(
            style, base, wide[c], stage.moon,
            align = when (row.table.align.getOrNull(c)) {
              Align.RIGHT -> android.text.Layout.Alignment.ALIGN_OPPOSITE
              Align.CENTER -> android.text.Layout.Alignment.ALIGN_CENTER
              else -> android.text.Layout.Alignment.ALIGN_NORMAL
            }
          ).also { it.set(cell.ifEmpty { listOf(TextSpan(" ")) }) }
        }
      }
      var y = 0
      tops = IntArray(cells.size + 1)
      cells.forEachIndexed { i, line ->
        tops[i] = y
        y += (line.maxOfOrNull { it.height } ?: 0) + 2 * down
      }
      tops[cells.size] = y
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
      val row = row ?: return setMeasuredDimension(0, 0)
      if (columns.isEmpty()) lay(row)
      setMeasuredDimension(columns.sum() + 2 * across * columns.size, tops[lines(row)])
    }

    override fun onDraw(canvas: Canvas) {
      val row = row ?: return
      if (columns.isEmpty()) return
      val now = SystemClock.uptimeMillis()
      var more = false
      val r = style.dp(style.theme.code)
      for (i in 0 until min(lines(row), cells.size)) {
        val since = arrivals[i]
        val t = if (since == null) 1f else ((now - since) / Fade.TIME).coerceIn(0f, 1f)
        if (t < 1f) more = true
        val y = tops[i].toFloat()
        val layer = if (t < 1f) {
          canvas.saveLayerAlpha(0f, y, width.toFloat(), tops[i + 1].toFloat(), (255 * t).roundToInt())
        } else {
          canvas.save()
        }
        if (i == 0) {
          paint.color = style.colors.surface
          canvas.drawRoundRect(0f, y, width.toFloat(), tops[1].toFloat(), r, r, paint)
        } else if (i > 1) {
          paint.color = style.colors.line
          canvas.drawRect(across.toFloat(), y, (width - across).toFloat(), y + style.hairline, paint)
        }
        var x = 0
        cells[i].forEachIndexed { c, cell ->
          cell.draw(canvas, x + across.toFloat(), y + down, now, paint)
          x += columns[c] + 2 * across
        }
        canvas.restoreToCount(layer)
      }
      if (more) postInvalidateOnAnimation()
    }

    fun tap(x: Float, y: Float): Boolean {
      var left = 0
      val line = tops.indexOfLast { it <= y }
      cells.getOrNull(line)?.forEachIndexed { c, cell ->
        val next = left + columns[c] + 2 * across
        if (x >= left && x < next) {
          val url = cell.link(x - left - across, y - tops[line] - down) ?: return false
          stage.host.link(url)
          return true
        }
        left = next
      }
      return false
    }
  }

  private fun min(a: Float, b: Float) = if (a < b) a else b
  private fun min(a: Int, b: Int) = if (a < b) a else b
}

/** What the reader wrote: a compact bubble on the right. */
class MineRowView(private val stage: Stage) : View(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Mine? = null
  private var laidFor = 0
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val caption = TextPaint(style.fact.paint)

  var text: GrowingText? = null
    private set

  /** The bubble in this view. */
  val bubble = RectF()
  val padX = style.dp(15f)
  val padY = style.dp(10f)

  /** While the bubble is still flying in, something else draws it. */
  var hidden = false
    set(value) {
      field = value
      invalidate()
    }

  init {
    Taps(
      this,
      { _, y ->
        val mine = row?.mine
        if (mine?.state == Item.Mine.State.FAILED && y > bubble.top) {
          stage.host.retry(mine.id)
          true
        } else {
          false
        }
      }
    ) { x, y -> row?.let { stage.host.menu(it, this, x, y) } }
  }

  override fun bind(row: Row) {
    row as Row.Mine
    val old = this.row
    this.row = row
    if (old?.mine?.text != row.mine.text) text = null
    contentDescription = listOfNotNull(
      (row.mine.author ?: stage.words["you"]).ifEmpty { null }, row.mine.text, state(row)
    ).joinToString(". ")
    requestLayout()
    invalidate()
  }

  private fun state(row: Row.Mine): String? = when (row.mine.state) {
    Item.Mine.State.SENDING -> if (row.late) stage.words["sending"] else null
    Item.Mine.State.WAITING -> stage.words["waiting"]
    Item.Mine.State.FAILED -> stage.words["failed"] + "  " + stage.words["retry"]
    Item.Mine.State.SENT -> null
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    val side = stage.side(width)
    if (text == null || laidFor != width) {
      val most = ((width - 2 * side) * 0.8f - 2 * padX).toInt()
      text = GrowingText(style, style.mine, most, stage.moon).also { it.set(words(row.mine.text.ifEmpty { " " })) }
      laidFor = width
    }
    val text = text!!
    var top = row.place.gap.toFloat()
    if (row.mine.author != null) top += style.fact.lineHeight + style.dp(4f)
    val right = (width - side).toFloat()
    bubble.set(right - ceil(text.used) - 2 * padX, top, right, top + text.height + 2 * padY)
    var bottom = bubble.bottom
    if (state(row) != null) bottom += style.fact.lineHeight + style.dp(4f)
    setMeasuredDimension(width, bottom.toInt())
  }

  override fun onDraw(canvas: Canvas) {
    val row = row ?: return
    val text = text ?: return
    row.mine.author?.let { author ->
      caption.color = style.colors.muted
      val name = TextUtils.ellipsize(author, caption, width * 0.8f, TextUtils.TruncateAt.END).toString()
      canvas.drawText(
        name, bubble.right - caption.measureText(name) - style.dp(4f),
        row.place.gap - caption.ascent(), caption
      )
    }
    if (!hidden) {
      paint.color = style.colors.mine
      val r = minOf(style.dp(style.theme.bubble), bubble.height() / 2)
      canvas.drawRoundRect(bubble, r, r, paint)
      text.draw(canvas, bubble.left + padX, bubble.top + padY, 0, paint)
    }
    state(row)?.let { words ->
      caption.color = when (row.mine.state) {
        Item.Mine.State.WAITING -> style.colors.waiting
        Item.Mine.State.FAILED -> style.colors.broken
        else -> style.colors.muted
      }
      canvas.drawText(
        words, bubble.right - caption.measureText(words) - style.dp(4f),
        bubble.bottom + style.dp(4f) - caption.ascent(), caption
      )
    }
  }
}

class DayRowView(private val stage: Stage) : View(stage.context), RowView {
  private var row: Row.Day? = null

  override fun bind(row: Row) {
    this.row = row as Row.Day
    contentDescription = row.day.text
    ViewCompat.setAccessibilityHeading(this, true)
    requestLayout()
    invalidate()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) = setMeasuredDimension(
    MeasureSpec.getSize(widthMeasureSpec), (row?.place?.gap ?: 0) + stage.style.fact.lineHeight
  )

  override fun onDraw(canvas: Canvas) {
    val row = row ?: return
    val p = stage.style.factMedium.paint
    canvas.drawText(
      row.day.text, (width - p.measureText(row.day.text)) / 2, row.place.gap - p.ascent(), p
    )
  }
}

/** The figure at the end of the conversation, with its one word, or with what it does now. */
class FigureRowView(private val stage: Stage) : ViewGroup(stage.context), RowView {
  private val style = stage.style
  val figure = FigureView(context)
  private val work = WorkRowView(stage, style.px(SIZE + 12f))
  private var row = Row.Figure(Place(0), null)
  private var label = ""
  private var speaking = false
  private var shown = 0f
  private var last = 0L
  private val paint = TextPaint(style.quiet.paint)

  init {
    setWillNotDraw(false)
    clipChildren = false
    addView(work)
    addView(figure)
  }

  override fun bind(row: Row) {
    row as Row.Figure
    this.row = row
    work.visibility = if (row.work != null) VISIBLE else GONE
    if (row.work != null) work.bind(Row.Work(Place(0), row.work))
    speak()
    requestLayout()
    invalidate()
  }

  fun set(presence: Presence) {
    figure.set(style, presence, SIZE)
    speaking = presence.state != Presence.State.IDLE && presence.label != null
    if (speaking) label = presence.label ?: ""
    speak()
    invalidate()
  }

  private fun speak() {
    val alone = speaking && row.work == null
    contentDescription = if (alone) label else null
    importantForAccessibility =
      if (alone) IMPORTANT_FOR_ACCESSIBILITY_YES else IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  private val tall get() = max(style.px(SIZE * 1.7f), style.quiet.lineHeight)

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    figure.measure(0, 0)
    var height = tall
    if (row.work != null) {
      work.measure(exactly(width), 0)
      height = max(height, work.measuredHeight)
    }
    setMeasuredDimension(width, row.place.gap + height)
  }

  override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
    val x = stage.side(width) + style.px(SIZE / 2) - figure.measuredWidth / 2
    val y = row.place.gap + tall / 2 - figure.measuredHeight / 2
    figure.layout(x, y, x + figure.measuredWidth, y + figure.measuredHeight)
    if (row.work != null) work.layout(0, row.place.gap, width, row.place.gap + work.measuredHeight)
  }

  override fun onDraw(canvas: Canvas) {
    val now = SystemClock.uptimeMillis()
    val goal = if (speaking && row.work == null) 1f else 0f
    if (!motionAllowed() || row.work != null) shown = goal
    val step = if (last == 0L) 0.1f else (now - last) / 200f
    shown = if (shown < goal) minOf(goal, shown + step) else maxOf(goal, shown - step)
    last = if (shown == goal) 0L else now
    if (shown > 0f && label.isNotEmpty()) {
      paint.color = style.colors.muted.faded(shown)
      canvas.drawText(
        label, stage.side(width) + style.dp(SIZE + 12f),
        row.place.gap + tall / 2f + paint.textSize * 0.35f, paint
      )
    }
    if (shown != goal) postInvalidateOnAnimation()
  }

  companion object {
    const val SIZE = 26f
  }
}

/** What it does, in one quiet line; when it is over, how long it took. Opens to the steps. */
class WorkRowView(private val stage: Stage, private val lead: Int = 0) : View(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Work? = null
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val words = TextPaint(style.quiet.paint)
  private val figures = TextPaint(style.quiet.paint).apply { fontFeatureSettings = "tnum" }
  private val chevron = Path()
  private var opened = 0f
  private var last = 0L
  private var before: String? = null
  private var line = ""
  private var changed = 0L
  private var steps: List<GrowingText> = emptyList()
  private var laidFor = 0
  private val clock = Handler(Looper.getMainLooper())
  private val second = object : Runnable {
    override fun run() {
      invalidate()
      clock.postDelayed(this, 1000)
    }
  }

  init {
    isClickable = true
    setOnClickListener { toggle() }
    setOnLongClickListener {
      row?.let { stage.host.menu(it, this, stage.side(width).toFloat(), it.place.gap + head / 2f) }
      true
    }
  }

  private fun toggle() {
    val row = row ?: return
    if (row.work.steps.isEmpty()) return
    if (!stage.open.add(row.key)) stage.open.remove(row.key)
    describe(row)
    if (!motionAllowed()) opened = if (row.key in stage.open) 1f else 0f
    last = 0L
    requestLayout()
    invalidate()
    stage.host.resized(row.key)
  }

  override fun bind(row: Row) {
    row as Row.Work
    val old = this.row
    this.row = row
    val next = title(row.work)
    if (old?.key == row.key) {
      if (next != line) {
        before = line
        changed = SystemClock.uptimeMillis()
      }
    } else {
      before = null
      opened = if (row.key in stage.open) 1f else 0f
    }
    line = next
    if (old?.key != row.key || old.work.steps != row.work.steps) {
      steps = emptyList()
      laidFor = 0
    }
    describe(row)
    ticking()
    requestLayout()
    invalidate()
  }

  private fun title(work: Item.Work): String {
    val seconds = work.seconds
    if (seconds == null) {
      return (work.steps.lastOrNull { it.state == Step.State.RUNNING } ?: work.steps.lastOrNull())?.label ?: ""
    }
    val n = work.steps.size
    return stage.words.with(
      if (n == 1) "workedOne" else "worked", "time" to stage.words.time(seconds), "n" to n.toString()
    )
  }

  private fun describe(row: Row.Work) {
    val open = row.key in stage.open
    contentDescription = buildString {
      append(title(row.work))
      if (open) for (step in row.work.steps) append(". ").append(step.label)
    }
    ViewCompat.replaceAccessibilityAction(
      this,
      androidx.core.view.accessibility.AccessibilityNodeInfoCompat.AccessibilityActionCompat.ACTION_CLICK,
      stage.words[if (open) "hideSteps" else "showSteps"], null
    )
  }

  override fun onAttachedToWindow() {
    super.onAttachedToWindow()
    ticking()
  }

  override fun onDetachedFromWindow() {
    super.onDetachedFromWindow()
    clock.removeCallbacks(second)
  }

  private fun ticking() {
    clock.removeCallbacks(second)
    if (isAttachedToWindow && row?.work?.seconds == null) clock.postDelayed(second, 1000)
  }

  private val head get() = max(style.px(if (lead > 0) FigureRowView.SIZE * 1.7f else 28f), style.quiet.lineHeight)
  private val rail get() = style.dp(20f)

  private fun lay(width: Int) {
    val row = row ?: return
    if (laidFor == width) return
    laidFor = width
    val room = width - 2 * stage.side(width) - lead - rail.toInt()
    steps = row.work.steps.map { step ->
      GrowingText(style, style.quiet, room, stage.moon).also { it.set(words(step.label.ifEmpty { " " })) }
    }
  }

  private fun stepHeight(i: Int): Int {
    val detail = row?.work?.steps?.getOrNull(i)?.detail
    return steps[i].height + (if (detail != null) style.monoFact.lineHeight else 0) + style.px(8f)
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    var full = 0f
    if (opened > 0f || row.key in stage.open) {
      lay(width)
      full = steps.indices.sumOf(::stepHeight) + style.dp(6f)
    }
    setMeasuredDimension(width, (row.place.gap + head + full * ease(opened)).roundToInt())
  }

  private fun ease(t: Float) = t * t * (3 - 2 * t)

  override fun onDraw(canvas: Canvas) {
    val row = row ?: return
    val now = SystemClock.uptimeMillis()
    val left = stage.side(width).toFloat() + lead
    val room = width - left - stage.side(width)
    val baseline = row.place.gap + head / 2f + words.textSize * 0.35f
    var again = false

    val seconds = row.work.seconds
    val time = if (seconds == null) {
      stage.words.time(((System.currentTimeMillis() - row.work.since) / 1000).toInt().coerceAtLeast(0))
    } else {
      ""
    }
    val beside = if (time.isEmpty()) 0f else figures.measureText(time) + style.dp(10f)
    val space = room - beside - rail
    val title = TextUtils.ellipsize(line, words, space, TextUtils.TruncateAt.END).toString()

    // The old line leaves upwards, the new one comes from below.
    val t = if (before == null || !motionAllowed()) 1f else ((now - changed) / 260f).coerceIn(0f, 1f)
    val k = ease(t)
    val shift = words.textSize * 0.55f
    val base = style.colors.muted
    if (t < 1f) {
      again = true
      words.color = base.faded(1 - k)
      val old = TextUtils.ellipsize(before, words, space, TextUtils.TruncateAt.END).toString()
      canvas.drawText(old, left, baseline - shift * k, words)
    } else {
      before = null
    }
    words.color = base.faded(k)
    canvas.drawText(title, left, baseline + shift * (1 - k), words)
    var x = left + words.measureText(title)
    if (time.isNotEmpty()) {
      figures.color = base.faded(0.75f)
      canvas.drawText(time, x + style.dp(10f), baseline, figures)
      x += beside
    }

    val goal = if (row.key in stage.open) 1f else 0f
    if (opened != goal) {
      val step = if (last == 0L) 0.06f else (now - last) / 240f
      last = now
      opened = if (opened < goal) minOf(goal, opened + step) else maxOf(goal, opened - step)
      postOnAnimation(::requestLayout)
      again = true
    }
    if (row.work.steps.isNotEmpty()) {
      val s = words.textSize * 0.2f
      canvas.save()
      canvas.translate(x + style.dp(10f), baseline - words.textSize * 0.33f)
      canvas.rotate(90f * ease(opened))
      chevron.rewind()
      chevron.moveTo(-s * 0.55f, -s)
      chevron.lineTo(s * 0.55f, 0f)
      chevron.lineTo(-s * 0.55f, s)
      line(paint, base.faded(0.8f), style.dp(1.5f))
      canvas.drawPath(chevron, paint)
      paint.style = Paint.Style.FILL
      canvas.restore()
    }

    if (opened > 0f && steps.size == row.work.steps.size) steps(canvas, row, left, room, now)
    if (again) postInvalidateOnAnimation()
  }

  private fun steps(canvas: Canvas, row: Row.Work, left: Float, room: Float, now: Long) {
    canvas.save()
    canvas.clipRect(0, 0, width, height)
    val layer = if (opened < 1f) {
      canvas.saveLayerAlpha(0f, 0f, width.toFloat(), height.toFloat(), (255 * ease(opened)).roundToInt())
    } else {
      canvas.save()
    }
    var y = row.place.gap + head + style.dp(6f)
    val dot = left + style.dp(4f)
    row.work.steps.forEachIndexed { i, step ->
      val high = stepHeight(i)
      if (!canvas.quickReject(0f, y, width.toFloat(), y + high)) {
        val middle = y + style.quiet.lineHeight / 2f
        if (i < row.work.steps.lastIndex) {
          paint.color = style.colors.line
          canvas.drawRect(
            dot - style.dp(0.5f), middle + style.dp(7f), dot + style.dp(0.5f),
            middle + high - style.dp(7f), paint
          )
        }
        paint.color = when (step.state) {
          Step.State.RUNNING -> style.colors.accent
          Step.State.FAILED -> style.colors.broken
          Step.State.DONE -> style.colors.muted.faded(0.6f)
        }
        canvas.drawCircle(dot, middle, style.dp(3f), paint)
        steps[i].draw(canvas, left + rail, y, now, paint)
        if (step.detail != null) {
          val p = style.monoFact.paint
          val detail = TextUtils.ellipsize(step.detail, p, room - rail, TextUtils.TruncateAt.MIDDLE).toString()
          canvas.drawText(detail, left + rail, y + steps[i].height + style.monoFact.lineHeight * 0.72f, p)
        }
      }
      y += high
    }
    canvas.restoreToCount(layer)
    canvas.restore()
  }
}
