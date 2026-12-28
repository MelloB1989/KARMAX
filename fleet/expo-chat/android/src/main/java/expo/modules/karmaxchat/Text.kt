package expo.modules.karmaxchat

import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.RectF
import android.graphics.text.LineBreaker
import android.os.Build
import android.text.Layout
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.StaticLayout
import android.text.TextDirectionHeuristics
import android.text.TextPaint
import android.text.TextUtils
import android.text.style.CharacterStyle
import android.text.style.LineHeightSpan
import android.text.style.MetricAffectingSpan
import android.text.style.ReplacementSpan
import android.text.style.UpdateAppearance
import kotlin.math.ceil
import kotlin.math.roundToInt

/** Every line exactly this high, whatever font a character had to come from. */
private class Lines(private val height: Int) : LineHeightSpan {
  override fun chooseHeight(
    text: CharSequence, start: Int, end: Int, spanstartv: Int, lineHeight: Int, fm: Paint.FontMetricsInt
  ) {
    val natural = fm.descent - fm.ascent
    if (natural <= 0) return
    val extra = height - natural
    val above = Math.floorDiv(extra, 2)
    fm.ascent -= above
    fm.descent = fm.ascent + height
    fm.top = fm.ascent
    fm.bottom = fm.descent
  }
}

/** One word on its way in. The layout stays as it is; only the paint changes. */
class Fade(private val start: Long, private val accent: Int) : CharacterStyle(), UpdateAppearance {
  var alpha = 0f
    private set

  /** false: it is all there. */
  fun step(now: Long): Boolean {
    val t = ((now - start) / TIME).coerceIn(0f, 1f)
    alpha = t * (2 - t)
    return t < 1f
  }

  override fun updateDrawState(paint: TextPaint) {
    paint.color = tint(paint.color)
  }

  /** It comes in the colour of the light and settles into the ink. */
  fun tint(ink: Int) = mix(accent, ink, alpha).faded(alpha)

  companion object {
    const val TIME = 240f
  }
}

private class Face(
  private val style: Style,
  private val span: TextSpan,
  private val base: TextStyle
) : MetricAffectingSpan() {
  val code get() = span.code
  val link get() = span.href != null

  override fun updateMeasureState(paint: TextPaint) = apply(paint)

  override fun updateDrawState(paint: TextPaint) {
    apply(paint)
    if (span.strike) {
      paint.isStrikeThruText = true
      paint.color = style.colors.muted
    }
  }

  private fun apply(paint: TextPaint) {
    when {
      span.code -> {
        paint.typeface = style.typeface(Weight.MONO)
        paint.textSize = base.paint.textSize * style.monoRatio
        paint.letterSpacing = 0f
      }
      span.bold -> {
        paint.typeface = style.typeface(Weight.SEMIBOLD)
        if (span.italic) paint.textSkewX = LEAN
      }
      span.italic -> {
        paint.typeface = style.typeface(Weight.ITALIC)
        if (style.leaning) paint.textSkewX = LEAN
      }
    }
  }

  companion object {
    private const val LEAN = -0.2f
  }
}

/** A live link: its moon and its title on a small ground of their own, in the line. */
class Chip(
  private val style: Style,
  val span: ChipSpan,
  private val base: TextStyle,
  private val limit: Int,
  private val moon: MoonPainter
) : ReplacementSpan() {
  var fade: Fade? = null
  private val paint = TextPaint(base.paint).also { it.typeface = style.typeface(Weight.MEDIUM)
    it.textSize *= 0.9375f
  }
  private val figure = if (span.progress != null) base.paint.textSize else 0f
  private val side = base.paint.textSize * 0.69f
  private val first = if (figure > 0) base.paint.textSize * 0.375f else side
  private val between = if (figure > 0) base.paint.textSize * 0.44f else 0f
  private val title: CharSequence =
    TextUtils.ellipsize(span.title, paint, limit - figure - between - first - side, TextUtils.TruncateAt.END)
  private val wide = paint.measureText(title, 0, title.length)
  private val ground = Paint(Paint.ANTI_ALIAS_FLAG)
  private val box = RectF()

  override fun getSize(
    paint: Paint, text: CharSequence?, start: Int, end: Int, fm: Paint.FontMetricsInt?
  ): Int {
    if (fm != null) base.paint.getFontMetricsInt(fm)
    return ceil(wide + figure + between + first + side).toInt()
  }

  override fun draw(
    canvas: Canvas, text: CharSequence?, start: Int, end: Int, x: Float, top: Int, y: Int, bottom: Int,
    given: Paint
  ) {
    val alpha = fade?.alpha ?: 1f
    val size = base.paint.textSize
    val middle = y - size * 0.35f
    val tall = size * 1.6f
    box.set(x, middle - tall / 2, x + wide + figure + between + first + side, middle + tall / 2)
    ground.color = style.colors.raised.faded(alpha)
    canvas.drawRoundRect(box, tall / 2, tall / 2, ground)
    var at = x + first
    if (figure > 0) {
      moon.draw(
        canvas, at + figure / 2, middle, figure / 2,
        MoonPainter.angle(span.progress ?: 0f), span.progress ?: 0f, alpha = alpha,
        tone = if (span.tone == Tone.PLAIN) 0 else style.colors.of(span.tone),
        broken = span.tone == Tone.BROKEN
      )
      at += figure + between
    }
    paint.color = fade?.tint(style.colors.text) ?: style.colors.text
    canvas.drawText(title, 0, title.length, at, y.toFloat(), paint)
  }
}

fun plain(spans: List<Span>): String = buildString {
  for (span in spans) {
    when (span) {
      is TextSpan -> append(span.text)
      is ChipSpan -> append(span.title)
    }
  }
}

fun length(spans: List<Span>): Int = spans.sumOf { it.length }

/** The text of the spans as it is laid out: a chip is one character. */
fun raw(spans: List<Span>): String = buildString {
  for (span in spans) {
    when (span) {
      is TextSpan -> append(span.text)
      is ChipSpan -> append('\uFFFC')
    }
  }
}

/** How many characters at the beginning look the same in both. */
fun common(old: List<Span>, new: List<Span>): Int {
  var sum = 0
  for (i in 0 until minOf(old.size, new.size)) {
    val a = old[i]
    val b = new[i]
    if (a == b) {
      sum += a.length
      continue
    }
    if (a is TextSpan && b is TextSpan && a.sameStyle(b)) {
      sum += a.text.commonPrefixWith(b.text).length
    }
    return sum
  }
  return sum
}

/**
 * A text that grows at its end. Lines that can not change any more are never laid out
 * again: only the last few are, so the hundredth line of an answer costs what the first did.
 * That holds because lines are filled greedily, one after the other.
 */
class GrowingText(
  private val style: Style,
  private val base: TextStyle,
  private val width: Int,
  private val moon: MoonPainter,
  private val wrap: Boolean = true,
  private val align: Layout.Alignment = Layout.Alignment.ALIGN_NORMAL
) {
  /** `lines` of the layout count; what comes after them stands in the next piece. */
  private class Piece(
    val start: Int, val layout: StaticLayout, val lines: Int, val top: Int,
    val codes: List<RectF>, val links: List<RectF>
  ) {
    val widest = (0 until lines).maxOfOrNull { layout.getLineWidth(it) } ?: 0f
  }

  private val pieces = ArrayList<Piece>()
  private val fades = ArrayList<Fade>()
  private var spans: List<Span> = emptyList()
  private var shown = 0
  private var rtl: Boolean? = null

  var height = 0
    private set

  /** The widest line. */
  var used = 0f
    private set

  val lineHeight get() = base.lineHeight
  val fading get() = fades.isNotEmpty()

  /** Where the first line stands, for whatever is drawn beside it. */
  val firstBaseline get() = pieces.firstOrNull()?.layout?.getLineBaseline(0) ?: 0

  /** `limit` characters are shown; `fade` = when the new ones among them came, null = at once. */
  fun set(next: List<Span>, limit: Int = Int.MAX_VALUE, fade: Long? = null) {
    val total = minOf(limit, length(next))
    val same = minOf(common(spans, next), shown, total)
    if (same == shown && total == shown && pieces.isNotEmpty()) {
      spans = next
      return
    }
    while (pieces.size > 1 && pieces.last().start > same) pieces.removeAt(pieces.size - 1)
    val from = pieces.lastOrNull()?.start ?: 0
    val top = pieces.lastOrNull()?.top ?: 0
    val old = pieces.lastOrNull()?.layout?.text as? Spanned
    if (pieces.isNotEmpty()) pieces.removeAt(pieces.size - 1)

    val text = build(next, from, total)
    if (old != null) {
      // Words still on their way in go on where they were.
      for (span in old.getSpans(0, old.length, Fade::class.java)) {
        if (span !in fades) continue
        val a = old.getSpanStart(span)
        val b = minOf(old.getSpanEnd(span), same - from)
        if (b > a) mark(text, span, a, b)
      }
    }
    if (fade != null && total > same) {
      val word = Fade(fade, style.colors.accent)
      word.step(fade)
      fades.add(word)
      mark(text, word, (same - from).coerceAtLeast(0), total - from)
    }
    spans = next
    shown = total
    if (rtl == null && text.any(Character::isLetter)) {
      rtl = TextDirectionHeuristics.FIRSTSTRONG_LTR.isRtl(text, 0, text.length)
    }
    add(text, from, top)
    measure()
  }

  private fun mark(text: SpannableStringBuilder, fade: Fade, from: Int, to: Int) {
    text.setSpan(fade, from, to, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
    for (chip in text.getSpans(from, to, Chip::class.java)) chip.fade = fade
  }

  private fun add(first: CharSequence, start: Int, y: Int) {
    var text = first
    var from = start
    var top = y
    while (true) {
      val layout = lay(text)
      val lines = layout.lineCount
      // While it grows, keep a few lines open; a finished long text is one piece until then.
      if (lines <= OPEN + STEP || layout.getLineStart(lines - OPEN) == 0) {
        pieces.add(Piece(from, layout, lines, top, marks(layout, lines) { it.code }, marks(layout, lines) { it.link }))
        return
      }
      val keep = lines - OPEN
      val cut = layout.getLineStart(keep)
      pieces.add(Piece(from, layout, keep, top, marks(layout, keep) { it.code }, marks(layout, keep) { it.link }))
      top += layout.getLineTop(keep)
      from += cut
      text = SpannableStringBuilder(text, cut, text.length)
    }
  }

  private fun lay(text: CharSequence): StaticLayout {
    val builder = StaticLayout.Builder.obtain(text, 0, text.length, base.paint, if (wrap) width else ENDLESS)
      .setIncludePad(false)
      .setAlignment(align)
      .setBreakStrategy(LineBreaker.BREAK_STRATEGY_SIMPLE)
      .setHyphenationFrequency(Layout.HYPHENATION_FREQUENCY_NONE)
      .setTextDirection(
        if (rtl == true) TextDirectionHeuristics.RTL else TextDirectionHeuristics.LTR
      )
    if (Build.VERSION.SDK_INT >= 28) builder.setUseLineSpacingFromFallbacks(false)
    return builder.build()
  }

  private fun measure() {
    val last = pieces.last()
    height = last.top + last.layout.getLineTop(last.lines)
    used = pieces.maxOf { it.widest }
  }

  private fun build(from: List<Span>, start: Int, end: Int): SpannableStringBuilder {
    val out = SpannableStringBuilder()
    var at = 0
    for (span in from) {
      val a = maxOf(start, at)
      val b = minOf(end, at + span.length)
      if (b > a) {
        val o = out.length
        when (span) {
          is TextSpan -> {
            out.append(span.text, a - at, b - at)
            if (span.bold || span.italic || span.code || span.strike || span.href != null) {
              out.setSpan(Face(style, span, base), o, out.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
          }
          is ChipSpan -> {
            out.append('\uFFFC')
            out.setSpan(Chip(style, span, base, width, moon), o, o + 1, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
          }
        }
      }
      at += span.length
      if (at >= end) break
    }
    out.setSpan(Lines(base.lineHeight), 0, out.length, Spanned.SPAN_INCLUSIVE_INCLUSIVE)
    return out
  }

  /** Where such text stands, line by line: the grounds of inline code, the lines under links. */
  private fun marks(layout: StaticLayout, lines: Int, which: (Face) -> Boolean): List<RectF> {
    val text = layout.text as Spanned
    if (text.getSpans(0, text.length, Face::class.java).none(which)) return emptyList()
    val out = ArrayList<RectF>()
    val end = layout.getLineEnd(lines - 1)
    var at = 0
    while (at < end) {
      val next = text.nextSpanTransition(at, text.length, Face::class.java)
      val face = text.getSpans(at, next, Face::class.java).firstOrNull()
      if (face != null && which(face)) {
        val a = layout.getLineForOffset(at)
        val b = layout.getLineForOffset(minOf(next, end) - 1)
        for (line in a..minOf(b, lines - 1)) {
          val s = maxOf(at, layout.getLineStart(line))
          val e = minOf(next, layout.getLineVisibleEnd(line))
          if (e <= s) continue
          val x1 = layout.getPrimaryHorizontal(s)
          val x2 = if (e >= layout.getLineVisibleEnd(line)) layout.getLineRight(line) else layout.getPrimaryHorizontal(e)
          val y = layout.getLineBaseline(line) - base.paint.textSize * 0.34f
          val half = base.paint.textSize * 0.66f
          val pad = base.paint.textSize * 0.16f
          out.add(RectF(minOf(x1, x2) - pad, y - half, maxOf(x1, x2) + pad, y + half))
        }
      }
      at = next
    }
    return out
  }

  /** true: words are still coming in, draw again in the next frame. */
  fun draw(canvas: Canvas, x: Float, y: Float, now: Long, ground: Paint): Boolean {
    fades.removeAll { !it.step(now) }
    for (piece in pieces) {
      val bottom = piece.layout.getLineTop(piece.lines)
      canvas.save()
      canvas.translate(x, y + piece.top)
      if (canvas.isOutside(0f, 0f, 1f.coerceAtLeast(used), bottom.toFloat())) {
        canvas.restore()
        continue
      }
      if (piece.codes.isNotEmpty()) {
        ground.color = style.colors.surface
        val r = base.paint.textSize * 0.3f
        for (box in piece.codes) canvas.drawRoundRect(box, r, r, ground)
      }
      if (piece.links.isNotEmpty()) {
        ground.color = style.colors.muted.faded(0.6f)
        val pad = base.paint.textSize * 0.16f
        for (box in piece.links) {
          val under = box.bottom - base.paint.textSize * 0.1f
          canvas.drawRect(box.left + pad, under, box.right - pad, under + style.hairline, ground)
        }
      }
      if (piece.lines < piece.layout.lineCount) {
        canvas.clipRect(-base.paint.textSize, 0f, piece.layout.width + base.paint.textSize, bottom.toFloat())
      }
      piece.layout.draw(canvas)
      canvas.restore()
    }
    return fades.isNotEmpty()
  }

  /** The link at a place, if there is one. */
  fun link(x: Float, y: Float): String? {
    val piece = pieces.lastOrNull { y >= it.top } ?: return null
    val inside = (y - piece.top).toInt()
    if (inside > piece.layout.getLineTop(piece.lines)) return null
    val line = piece.layout.getLineForVertical(inside)
    if (x < piece.layout.getLineLeft(line) - base.paint.textSize ||
      x > piece.layout.getLineRight(line) + base.paint.textSize
    ) return null
    val at = piece.start + piece.layout.getOffsetForHorizontal(line, x)
    // The offset is the nearest gap between characters: look at both sides of it.
    val before = href(at - 1)
    val after = href(at)
    if (before == null || after == null) return before ?: after
    val edge = piece.layout.getPrimaryHorizontal(at - piece.start)
    return if (x < edge) before else after
  }

  private fun href(offset: Int): String? {
    if (offset < 0) return null
    var at = 0
    for (span in spans) {
      at += span.length
      if (offset < at) {
        return when (span) {
          is TextSpan -> span.href
          is ChipSpan -> span.href
        }
      }
    }
    return null
  }

  companion object {
    private const val OPEN = 3
    private const val STEP = 9
    private const val ENDLESS = 1 shl 20
  }
}

/** Text without spans, for everything that is not an answer. */
fun words(text: String): List<Span> = if (text.isEmpty()) emptyList() else listOf(TextSpan(text))
