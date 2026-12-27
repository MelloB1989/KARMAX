package expo.modules.karmaxchat

import android.annotation.SuppressLint
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.RectF
import android.view.View
import android.view.ViewGroup
import android.widget.HorizontalScrollView
import android.widget.TextView
import androidx.core.view.ViewCompat
import kotlin.math.max

/** What goes along with the next message: small, in one row that scrolls. */
@SuppressLint("ViewConstructor")
class TrayView(private val stage: Stage, private val events: Events) : HorizontalScrollView(stage.context) {
  interface Events {
    fun open(file: ChatFile)
    fun remove(file: ChatFile)
    fun retry(file: ChatFile)
  }

  private val style = stage.style
  private val shelf = Shelf()
  private val tiles = LinkedHashMap<String, Tile>()

  init {
    isHorizontalScrollBarEnabled = false
    clipToPadding = false
    addView(shelf)
  }

  fun set(files: List<FieldFile>) {
    val more = files.any { it.file.id !in tiles }
    val gone = tiles.keys - files.map { it.file.id }.toSet()
    for (id in gone) shelf.removeView(tiles.remove(id))
    for (file in files) {
      tiles.getOrPut(file.file.id) { Tile(file).also { shelf.addView(it) } }.set(file)
    }
    if (more) post { if (motionAllowed()) smoothScrollTo(shelf.width, 0) else scrollTo(shelf.width, 0) }
  }

  /** Lays the tiles side by side. */
  private inner class Shelf : ViewGroup(stage.context) {
    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
      val free = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
      var width = 0
      var height = 0
      for (i in 0 until childCount) {
        val tile = getChildAt(i)
        tile.measure(free, free)
        width += tile.measuredWidth
        height = max(height, tile.measuredHeight)
      }
      setMeasuredDimension(width, height)
    }

    override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
      var x = 0
      for (i in 0 until childCount) {
        val tile = getChildAt(i)
        tile.layout(x, 0, x + tile.measuredWidth, tile.measuredHeight)
        x += tile.measuredWidth
      }
    }
  }

  private inner class Tile(private var one: FieldFile) : ViewGroup(stage.context) {
    private val face = Face()
    private val away = Away()
    private val note: TextView = stage.label("", style.fact, style.colors.broken).apply {
      maxLines = 2
      ellipsize = android.text.TextUtils.TruncateAt.END
      importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
    }
    private val thumb = Thumb(stage, one.file) { face.postInvalidateOnAnimation() }

    init {
      addView(face)
      addView(away)
      addView(note)
    }

    fun set(next: FieldFile) {
      one = next
      thumb.file = next.file
      val failed = next.state == Upload.FAILED
      note.text = next.note ?: ""
      note.visibility = if (failed && !next.note.isNullOrEmpty()) View.VISIBLE else View.GONE
      face.contentDescription = stage.words.named(if (failed) "retryFile" else "openFile", next.file)
      ViewCompat.setStateDescription(
        face,
        when (next.state) {
          Upload.FAILED -> next.note ?: stage.words["failed"]
          Upload.READY -> stage.words["uploaded"]
          else -> stage.words["uploading"]
        }
      )
      away.contentDescription = stage.words.named("removeFile", next.file)
      face.invalidate()
      requestLayout()
    }

    private val side = max(style.px(72f), cardHeight(style).toInt())
    private val wide get() = if (one.file.picture) side else max(side, style.px(184f))

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
      val free = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
      face.measure(exactly(wide), exactly(side))
      away.measure(exactly(style.target), exactly(style.target))
      var width = wide
      var height = side
      if (note.visibility == View.VISIBLE) {
        note.measure(MeasureSpec.makeMeasureSpec(style.px(184f), MeasureSpec.AT_MOST), free)
        width = max(width, note.measuredWidth)
        height += style.px(4f) + note.measuredHeight
      }
      setMeasuredDimension(width + style.px(8f), height)
    }

    override fun onLayout(changed: Boolean, l: Int, t: Int, r: Int, b: Int) {
      face.layout(0, 0, wide, side)
      // The target reaches further than the cross, into the tile.
      away.layout(wide - style.target, 0, wide, style.target)
      if (note.visibility == View.VISIBLE) {
        val y = side + style.px(4f)
        note.layout(0, y, note.measuredWidth, y + note.measuredHeight)
      }
    }

    private inner class Face : View(stage.context) {
      private val box = RectF()
      private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

      init {
        accessibilityDelegate = AsButton
        setOnClickListener { if (one.state == Upload.FAILED) events.retry(one.file) else events.open(one.file) }
      }

      override fun onDraw(canvas: Canvas) {
        val radius = style.dp(14f)
        val failed = one.state == Upload.FAILED
        val busy = one.state == Upload.WAITING || one.state == Upload.UPLOADING
        box.set(0f, 0f, width.toFloat(), height.toFloat())
        thumb.draw(canvas, box, radius, style.colors.text, one.file.uri, failed || busy)
        if (!failed && !busy) return
        val r = style.dp(11f)
        // On a picture in its middle and on a veil, on a card where the sign of a document stands.
        val x = if (one.file.picture) box.centerX() else box.left + style.dp(12f) + r * 0.76f
        val y = box.centerY()
        val ink = if (one.file.picture) Color.WHITE else style.colors.text
        if (one.file.picture) {
          paint.style = Paint.Style.FILL
          paint.color = Color.BLACK.faded(0.45f)
          canvas.drawRoundRect(box, radius, radius, paint)
        }
        if (failed) {
          again(canvas, x, y, r * 0.8f, ink)
          val edge = style.dp(1.5f)
          line(paint, style.colors.broken, edge)
          box.inset(edge / 2, edge / 2)
          canvas.drawRoundRect(box, radius - edge / 2, radius - edge / 2, paint)
        } else {
          line(paint, ink.faded(0.3f), style.dp(2.5f))
          canvas.drawCircle(x, y, r, paint)
          line(paint, ink, style.dp(2.5f))
          box.set(x - r, y - r, x + r, y + r)
          canvas.drawArc(box, -90f, 360f * one.progress.coerceIn(0.03f, 1f), false, paint)
        }
        paint.style = Paint.Style.FILL
      }

      /** An arrow that goes round. */
      private fun again(canvas: Canvas, x: Float, y: Float, r: Float, ink: Int) {
        line(paint, ink, style.dp(2f))
        box.set(x - r, y - r, x + r, y + r)
        canvas.drawArc(box, -40f, 290f, false, paint)
        val s = r * 0.55f
        val ex = x + r * 0.77f
        val ey = y - r * 0.64f
        canvas.drawLine(ex, ey, ex, ey - s, paint)
        canvas.drawLine(ex, ey, ex - s, ey, paint)
        box.set(0f, 0f, width.toFloat(), height.toFloat())
      }
    }

    private inner class Away : View(stage.context) {
      private val paint = Paint(Paint.ANTI_ALIAS_FLAG)

      init {
        accessibilityDelegate = AsButton
        setOnClickListener { events.remove(one.file) }
      }

      override fun onDraw(canvas: Canvas) {
        val r = style.dp(10f)
        val x = width - r - style.dp(5f)
        val y = r + style.dp(5f)
        paint.style = Paint.Style.FILL
        paint.color = style.colors.text
        canvas.drawCircle(x, y, r, paint)
        val s = r * 0.36f
        line(paint, style.colors.background, style.dp(1.5f))
        canvas.drawLine(x - s, y - s, x + s, y + s, paint)
        canvas.drawLine(x - s, y + s, x + s, y - s, paint)
      }
    }
  }
}
