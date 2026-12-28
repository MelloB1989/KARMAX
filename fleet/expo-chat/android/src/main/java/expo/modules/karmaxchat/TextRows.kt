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
import androidx.core.view.accessibility.AccessibilityViewCommand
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
  private val marker = TextPaint(style.quiet.paint).apply { fontFeatureSettings = "tnum" }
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
    val x = left - row.column * size
    when {
      row.checked != null -> {
        box.set(x, middle - size / 2, x + size, middle + size / 2)
        val r = size * 0.3125f
        if (row.checked) {
          paint.color = style.colors.accent
          canvas.drawRoundRect(box, r, r, paint)
          tick(tick, box)
          line(paint, style.colors.onAccent, size * 0.12f)
          canvas.drawPath(tick, paint)
        } else {
          line(paint, style.colors.muted, style.dp(1.5f))
          box.inset(style.dp(0.75f), style.dp(0.75f))
          canvas.drawRoundRect(box, r, r, paint)
        }
        paint.style = Paint.Style.FILL
      }
      row.marker == "•" -> {
        paint.color = style.colors.muted
        canvas.drawCircle(x + size * 0.28f, middle + size * 0.03f, size * 0.155f, paint)
      }
      else -> canvas.drawText(row.marker ?: return, x, baseline, marker)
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
      ceil(text?.used ?: 0f).toInt() + 2 * style.px(16f), text?.height ?: 0
    )

    override fun onDraw(canvas: Canvas) {
      if (text?.draw(canvas, style.dp(16f), 0f, SystemClock.uptimeMillis(), ground) == true) {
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
    setMeasuredDimension(width, row.place.gap + bar + scroll.measuredHeight + style.px(16f))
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
      val p = style.fact.paint
      canvas.drawText(row.lang, left + style.dp(16f), row.place.gap + bar / 2f + p.textSize * 0.35f, p)
    }
  }
}

fun exactly(size: Int) = View.MeasureSpec.makeMeasureSpec(size.coerceAtLeast(0), View.MeasureSpec.EXACTLY)

/** "Copy"; after a tap the word rolls away and a tick is written. */
class CopyButton(private val stage: Stage, private val copy: () -> Unit) : View(stage.context) {
  private val style = stage.style
  private val paint = TextPaint(style.fact.paint)
  private val stroke = Paint(Paint.ANTI_ALIAS_FLAG)
  private val word = stage.words["copy"]
  private val mark = TickMark()
  private val box = RectF()
  private var copied = false
  private var since = 0L
  private val back = Runnable { turn(false) }

  init {
    isClickable = true
    contentDescription = word
    ViewCompat.setAccessibilityLiveRegion(this, ViewCompat.ACCESSIBILITY_LIVE_REGION_POLITE)
    background = ripple(style, 0, style.dp(style.theme.code))
    setOnClickListener {
      copy()
      if (!copied) turn(true)
      removeCallbacks(back)
      postDelayed(back, 1600)
    }
  }

  private fun turn(to: Boolean) {
    copied = to
    since = SystemClock.uptimeMillis()
    contentDescription = if (to) stage.words["copied"] else word
    invalidate()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) = setMeasuredDimension(
    max(style.target, ceil(paint.measureText(word)).toInt() + style.px(32f)),
    MeasureSpec.getSize(heightMeasureSpec)
  )

  override fun onDraw(canvas: Canvas) {
    val now = SystemClock.uptimeMillis()
    val t = spring(since, now, 0, 340)
    val gone = if (copied) t else 1 - t
    val line = style.fact.lineHeight
    paint.color = style.colors.muted.faded(1 - gone)
    canvas.drawText(
      word, (width - paint.measureText(word)) / 2,
      height / 2f + paint.textSize * 0.35f - (if (copied) 0.7f else -0.8f) * line * gone, paint
    )
    if (gone > 0f) {
      val s = paint.textSize * 0.65f
      box.set(width / 2f - s, height / 2f - s, width / 2f + s, height / 2f + s)
      line(stroke, style.colors.text.faded(if (copied) 1f else gone), style.dp(1.75f))
      mark.draw(canvas, box, stroke, if (copied) part(since, now, 80, 240) else 1f)
    }
    if (since != 0L && now - since < 360) postInvalidateOnAnimation()
  }
}

/** A table keeps its columns and scrolls by itself; where there is more it fades at the edge. */
class TableRowView(private val stage: Stage) : HorizontalScrollView(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Table? = null
  private val grid = Grid()
  private val paint = Paint()

  init {
    isHorizontalScrollBarEnabled = false
    overScrollMode = OVER_SCROLL_NEVER
    clipToPadding = true
    isFillViewport = false
    isHorizontalFadingEdgeEnabled = true
    setFadingEdgeLength(style.px(32f))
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
    private val head = style.fact
    private val base = style.text(Weight.REGULAR, style.theme.body, 1.4f, style.colors.text, figures = true)
    private val apart = style.px(20f)
    private val down = style.px(10f)

    private fun top(line: Int) = if (line == 0) 0 else down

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
      val limit = min(room * 0.72f, style.dp(288f) * style.scale).toInt().coerceAtLeast(style.px(80f))
      val wide = IntArray(count)
      row.lines.forEachIndexed { i, line ->
        val base = if (i == 0) head else base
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
      // A small table takes the whole width: what is left goes to the columns as they need it.
      val sum = wide.sum()
      val free = room - sum - apart * (count - 1)
      if (free > 0) for (c in wide.indices) wide[c] += (free.toLong() * wide[c] / sum).toInt()
      columns = wide
      cells = row.lines.mapIndexed { i, line ->
        val base = if (i == 0) head else base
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
        y += (line.maxOfOrNull { it.height } ?: 0) + top(i) + if (i == 0) style.px(8f) else down
      }
      tops[cells.size] = y
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
      val row = row ?: return setMeasuredDimension(0, 0)
      if (columns.isEmpty()) lay(row)
      setMeasuredDimension(columns.sum() + apart * (columns.size - 1), tops[lines(row)])
    }

    override fun onDraw(canvas: Canvas) {
      val row = row ?: return
      if (columns.isEmpty()) return
      val now = SystemClock.uptimeMillis()
      var more = false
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
        if (i > 0) {
          paint.color = style.colors.line
          canvas.drawRect(0f, y, width.toFloat(), y + style.hairline, paint)
        }
        var x = 0
        cells[i].forEachIndexed { c, cell ->
          cell.draw(canvas, x.toFloat(), y + top(i), now, paint)
          x += columns[c] + apart
        }
        canvas.restoreToCount(layer)
      }
      if (more) postInvalidateOnAnimation()
    }

    fun tap(x: Float, y: Float): Boolean {
      var left = 0
      val line = tops.indexOfLast { it <= y }
      cells.getOrNull(line)?.forEachIndexed { c, cell ->
        val next = left + columns[c] + apart
        if (x >= left && x < next) {
          val url = cell.link(x - left, y - tops[line] - top(line)) ?: return false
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

  /** What stands above the text: the files. */
  var lead = 0f
    private set
  private var shelf: FilesBox? = null
  private var thumbs: List<Thumb> = emptyList()
  private val inset = style.dp(6f)
  private val frame = RectF()
  private val opens = ArrayList<Int>()
  val padX = style.dp(16f)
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
      { x, y ->
        val mine = row?.mine
        val file = thumbs.getOrNull(
          shelf?.frames?.indexOfFirst { it.contains(x - bubble.left - inset, y - bubble.top - inset) } ?: -1
        )
        if (mine != null && file != null) {
          stage.host.open(mine.id, file.file)
          true
        } else if (mine?.state == Item.Mine.State.FAILED && y > bubble.top) {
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
    if (old?.mine?.files != row.mine.files) files(row.mine)
    contentDescription = listOfNotNull(
      (row.mine.author ?: stage.words["you"]).ifEmpty { null }, row.mine.text.ifEmpty { null },
      row.mine.files.joinToString(", ") { it.name + " " + stage.words.size(it.size) }.ifEmpty { null }, state(row)
    ).joinToString(". ")
    // A double tap of TalkBack touches the middle, and there may be a picture.
    ViewCompat.replaceAccessibilityAction(
      this,
      androidx.core.view.accessibility.AccessibilityNodeInfoCompat.AccessibilityActionCompat.ACTION_CLICK,
      null,
      if (row.mine.state != Item.Mine.State.FAILED) {
        null
      } else {
        AccessibilityViewCommand { _, _ ->
          stage.host.retry(row.mine.id)
          true
        }
      }
    )
    requestLayout()
    invalidate()
  }

  private fun files(mine: Item.Mine) {
    // The host's item has the same files as the bubble that was sent: their pictures stay.
    val before = thumbs.associateBy { it.file.id }
    thumbs = mine.files.map { file ->
      before[file.id]?.also { it.file = file } ?: Thumb(stage, file) { postInvalidateOnAnimation() }
    }
    laidFor = 0
    for (id in opens) ViewCompat.removeAccessibilityAction(this, id)
    opens.clear()
    for (file in mine.files) {
      opens.add(
        ViewCompat.addAccessibilityAction(this, stage.words.named("openFile", file)) { _, _ ->
          stage.host.open(mine.id, file)
          true
        }
      )
    }
  }

  /** Draws the files of a bubble whose upper left corner is there. */
  fun files(canvas: Canvas, x: Float, y: Float) {
    val shelf = shelf ?: return
    val radius = (style.dp(style.theme.bubble) - inset).coerceAtLeast(style.dp(8f))
    thumbs.forEachIndexed { i, thumb ->
      frame.set(shelf.frames[i])
      frame.offset(x + inset, y + inset)
      val uri = if (thumb.file.picture) stage.host.picture(thumb.file) else null
      thumb.draw(canvas, frame, radius, style.colors.onMine, uri)
    }
  }

  private fun state(row: Row.Mine): String? = when (row.mine.state) {
    Item.Mine.State.SENDING -> if (row.late) stage.words["sending"] else null
    Item.Mine.State.WAITING -> stage.words["waiting"]
    Item.Mine.State.FAILED -> stage.words["failed"]
    Item.Mine.State.SENT -> null
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    val side = stage.side(width)
    if (text == null || laidFor != width) {
      val most = ((width - 2 * side) * 0.82f - 2 * padX).toInt()
      text = GrowingText(style, style.mine, most, stage.moon).also { it.set(words(row.mine.text.ifEmpty { " " })) }
      shelf = if (row.mine.files.isEmpty()) null
        else FilesBox(row.mine.files, (width - 2 * side) * 0.82f - 2 * inset, style)
      lead = shelf?.let { it.height + inset } ?: 0f
      laidFor = width
    }
    val text = text!!
    var top = row.place.gap.toFloat()
    if (row.mine.author != null) top += style.fact.lineHeight + style.dp(4f)
    val right = (width - side).toFloat()
    val shelf = shelf
    val wide = maxOf(ceil(text.used) + 2 * padX, if (shelf == null) 0f else shelf.width + 2 * inset)
    val high = if (shelf != null && row.mine.text.isEmpty()) inset else text.height + 2 * padY
    bubble.set(right - wide, top, right, top + lead + high)
    var bottom = bubble.bottom
    if (state(row) != null) bottom += style.fact.lineHeight + style.dp(6f)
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
      stage.mine.draw(canvas, bubble, minOf(style.dp(style.theme.bubble), bubble.height() / 2))
      files(canvas, bubble.left, bubble.top)
      text.draw(canvas, bubble.left + padX, bubble.top + lead + padY, 0, paint)
    }
    val words = state(row) ?: return
    val baseline = bubble.bottom + style.dp(6f) - caption.ascent()
    var x = bubble.right - style.dp(6f)
    caption.color = style.colors.muted
    if (row.mine.state == Item.Mine.State.FAILED) {
      val again = stage.words["retry"]
      val strong = style.factMedium.paint
      x -= strong.measureText(again)
      strong.color = style.colors.text
      canvas.drawText(again, x, baseline, strong)
      strong.color = style.colors.muted
      x -= style.dp(12f)
    }
    x -= caption.measureText(words)
    canvas.drawText(words, x, baseline, caption)
    if (row.mine.state == Item.Mine.State.FAILED) {
      val size = caption.textSize
      alert(canvas, x - size, baseline - size * 0.35f, size * 0.54f, paint, style.colors.broken)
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
    val p = stage.style.fact.paint
    canvas.drawText(
      row.day.text, (width - p.measureText(row.day.text)) / 2, row.place.gap - p.ascent(), p
    )
  }
}

/** The figure at the end of the conversation, with its one word, or with what it does now. */
class FigureRowView(private val stage: Stage) : ViewGroup(stage.context), RowView {
  private val style = stage.style
  val figure = FigureView(context)
  private val work = WorkRowView(stage, style.px(SIZE + BESIDE))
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
    if (row.work != null) {
      val step = row.work.steps.lastOrNull { it.state == Step.State.RUNNING }?.label
      if (step != null && step != at) figure.orbit()
      at = step
      work.bind(Row.Work(Place(0), row.work))
    } else {
      at = null
    }
    speak()
    requestLayout()
    invalidate()
  }

  private var at: String? = null
  private var origin: FloatArray? = null

  /** It was large a moment ago, with its middle there, and comes from there to its place. */
  fun from(x: Float, y: Float, diameter: Float) {
    origin = floatArrayOf(x, y, diameter)
    requestLayout()
  }

  private fun land() {
    val from = origin ?: return
    origin = null
    val scale = from[2] / style.dp(SIZE)
    figure.scaleX = scale
    figure.scaleY = scale
    figure.translationX = from[0] - (left + figure.left + figure.width / 2f)
    figure.translationY = from[1] - (top + figure.top + figure.height / 2f)
    figure.animate().scaleX(1f).scaleY(1f).translationX(0f).translationY(0f)
      .setDuration(480).setInterpolator(Spring).start()
  }

  private val rest = Runnable {
    figure.animate().alpha(0f).setDuration(900).withEndAction { figure.visibility = INVISIBLE }.start()
  }
  private var resting = false

  /** Some time after the last answer the figure goes, until there is something again. */
  private fun rest(idle: Boolean) {
    if (idle && resting) return
    resting = idle
    removeCallbacks(rest)
    if (idle) {
      postDelayed(rest, REST)
    } else if (figure.visibility != VISIBLE || figure.alpha < 1f) {
      figure.visibility = VISIBLE
      figure.animate().alpha(1f).setDuration(220).withEndAction(null).start()
    }
  }

  fun set(presence: Presence) {
    figure.set(style, presence, SIZE)
    rest(presence.state == Presence.State.IDLE)
    work.think(presence.label.takeIf { presence.state == Presence.State.THINKING })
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

  private val tall get() = max(style.px(TALL), style.quiet.lineHeight)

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
    val x = stage.side(width) + style.px(SIZE / 2 + 2f) - figure.measuredWidth / 2
    val y = row.place.gap + tall / 2 - figure.measuredHeight / 2
    figure.layout(x, y, x + figure.measuredWidth, y + figure.measuredHeight)
    if (row.work != null) work.layout(0, row.place.gap, width, row.place.gap + work.measuredHeight)
    land()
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
        label, stage.side(width) + style.dp(SIZE + BESIDE),
        row.place.gap + tall / 2f + paint.textSize * 0.35f, paint
      )
    }
    if (shown != goal) postInvalidateOnAnimation()
  }

  companion object {
    const val SIZE = 26f
    const val TALL = 28f
    private const val BESIDE = 16f
    private const val REST = 7000L
  }
}

/** What it does, in one quiet line; when it is over, how long it took. Opens to the steps. */
class WorkRowView(private val stage: Stage, private val lead: Int = 0) : View(stage.context), RowView {
  private val style = stage.style
  private var row: Row.Work? = null
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val look = if (lead > 0) style.quiet else style.fact
  private val words = TextPaint(look.paint)
  private val figures = TextPaint(style.fact.paint)
  private val chevron = Path()
  private val tick = Path()
  private val box = RectF()
  private var opened = 0f
  private var last = 0L
  private val roll = Roll()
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
    if (old?.key != row.key) opened = if (row.key in stage.open) 1f else 0f
    roll.set(title(row.work), old?.key == row.key)
    if (old?.key != row.key || old.work.steps != row.work.steps) {
      steps = emptyList()
      laidFor = 0
    }
    describe(row)
    ticking()
    requestLayout()
    invalidate()
  }

  /** Said between two steps, while no tool runs: "Thinks". */
  private var thinks: String? = null

  fun think(label: String?) {
    if (label == thinks) return
    thinks = label
    val row = row ?: return
    roll.set(title(row.work), true)
    describe(row)
    invalidate()
  }

  private fun title(work: Item.Work): String {
    val seconds = work.seconds
    if (seconds == null) {
      return work.steps.lastOrNull { it.state == Step.State.RUNNING }?.label
        ?: thinks ?: work.steps.lastOrNull()?.label ?: ""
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

  private val head get() = max(style.px(if (lead > 0) FigureRowView.TALL else 28f), look.lineHeight)
  private val rail get() = style.dp(26f)
  private val step = style.text(Weight.REGULAR, style.theme.body, 1.35f, style.colors.text)

  private fun lay(width: Int) {
    val row = row ?: return
    if (laidFor == width) return
    laidFor = width
    val room = width - 2 * stage.side(width) - lead - rail.toInt()
    steps = row.work.steps.map { step ->
      GrowingText(style, this.step, room, stage.moon).also { it.set(words(step.label.ifEmpty { " " })) }
    }
  }

  private fun stepHeight(i: Int): Int {
    val detail = row?.work?.steps?.getOrNull(i)?.detail
    return steps[i].height + (if (detail != null) style.monoFact.lineHeight + style.px(2f) else 0) + style.px(12f)
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val width = MeasureSpec.getSize(widthMeasureSpec)
    val row = row ?: return setMeasuredDimension(width, 0)
    var full = 0f
    if (opened > 0f || row.key in stage.open) {
      lay(width)
      full = steps.indices.sumOf(::stepHeight) + style.dp(4f)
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
    val passed = ((System.currentTimeMillis() - row.work.since) / 1000).toInt()
    val time = if (seconds == null && passed >= 2) stage.words.time(passed) else ""
    val beside = if (time.isEmpty()) 0f else figures.measureText(time) + style.dp(10f)
    val space = room - beside - rail
    words.color = style.colors.muted
    val base = style.colors.muted
    val (reach, seen) = roll.behind(words, space)
    if (roll.draw(canvas, words, left, baseline, look.lineHeight.toFloat(), space)) again = true
    var x = left + reach
    if (time.isNotEmpty()) {
      figures.color = style.colors.live.faded(seen)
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
      val s = style.fact.paint.textSize * 0.27f
      canvas.save()
      canvas.translate(x + style.dp(11f), baseline - words.textSize * 0.33f)
      canvas.rotate(90f * ease(opened))
      chevron.rewind()
      chevron.moveTo(-s * 0.55f, -s)
      chevron.lineTo(s * 0.55f, 0f)
      chevron.lineTo(-s * 0.55f, s)
      line(paint, base.faded(seen), style.dp(1.5f))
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
    var y = row.place.gap + head + style.dp(12f)
    val size = style.body.paint.textSize
    row.work.steps.forEachIndexed { i, step ->
      val high = stepHeight(i)
      if (!canvas.isOutside(0f, y, width.toFloat(), y + high)) {
        val middle = y + this.step.lineHeight / 2f
        box.set(left, middle - size / 2, left + size, middle + size / 2)
        if (step.state == Step.State.FAILED) {
          val s = size * 0.24f
          line(paint, style.colors.broken, style.dp(1.5f))
          canvas.drawLine(box.centerX() - s, middle - s, box.centerX() + s, middle + s, paint)
          canvas.drawLine(box.centerX() - s, middle + s, box.centerX() + s, middle - s, paint)
        } else if (step.state == Step.State.DONE) {
          tick(tick, box)
          line(paint, style.colors.muted, style.dp(1.5f))
          canvas.drawPath(tick, paint)
        } else {
          paint.color = style.colors.live
          canvas.drawCircle(box.centerX(), middle, style.dp(3f), paint)
        }
        paint.style = Paint.Style.FILL
        steps[i].draw(canvas, left + rail, y, now, paint)
        if (step.detail != null) {
          val p = style.monoFact.paint
          val detail = TextUtils.ellipsize(step.detail, p, room - rail, TextUtils.TruncateAt.MIDDLE).toString()
          canvas.drawText(detail, left + rail, y + steps[i].height + style.dp(2f) + style.monoFact.lineHeight * 0.72f, p)
        }
      }
      y += high
    }
    canvas.restoreToCount(layer)
    canvas.restore()
  }
}
