package expo.modules.karmaxchat

import android.animation.TimeInterpolator
import android.graphics.Canvas
import android.graphics.DashPathEffect
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PathMeasure
import android.graphics.RectF
import android.os.SystemClock
import android.text.TextPaint
import android.text.TextUtils
import kotlin.math.cos
import kotlin.math.exp
import kotlin.math.sin
import kotlin.math.sqrt

/** A spring with damping ratio 0.82 that has settled when the time is over. */
object Spring : TimeInterpolator {
  private const val RATIO = 0.82f
  private const val SETTLE = 5.6f
  private val wave = SETTLE / RATIO * sqrt(1 - RATIO * RATIO)
  private val end = raw(1f)

  private fun raw(t: Float) = 1 - exp(-SETTLE * t) * (cos(wave * t) + SETTLE / wave * sin(wave * t))

  override fun getInterpolation(t: Float): Float = when {
    t <= 0f -> 0f
    t >= 1f -> 1f
    else -> raw(t) / end
  }
}

/** Where a movement stands that began `after` ms after `since` and takes `time` ms. */
fun spring(since: Long, now: Long, after: Int, time: Int): Float =
  if (since == 0L || !motionAllowed()) 1f else Spring.getInterpolation((now - since - after) / time.toFloat())

/** The same without a spring, for light and colour. */
fun part(since: Long, now: Long, after: Int, time: Int): Float =
  if (since == 0L || !motionAllowed()) 1f else ((now - since - after) / time.toFloat()).coerceIn(0f, 1f)

/** One line of words that rolls when it says something else. */
class Roll {
  private var old: String? = null
  private var since = 0L

  var text = ""
    private set

  fun set(next: String, animate: Boolean) {
    if (next == text) return
    old = if (animate && motionAllowed()) text else null
    since = SystemClock.uptimeMillis()
    text = next
  }

  /** true: not over yet. */
  fun draw(canvas: Canvas, paint: TextPaint, x: Float, baseline: Float, line: Float, room: Float): Boolean {
    val ink = paint.color
    val before = old
    val age = (SystemClock.uptimeMillis() - since).toFloat()
    if (before != null && age < OUT) {
      val t = age / OUT
      paint.color = ink.faded(1 - t)
      canvas.drawText(cut(before, paint, room), x, baseline - 0.7f * line * t * t, paint)
    }
    val t = if (before == null) 1f else Spring.getInterpolation(age / IN)
    paint.color = ink.faded(t)
    canvas.drawText(cut(text, paint, room), x, baseline + 0.8f * line * (1 - t), paint)
    paint.color = ink
    if (age >= IN) old = null
    return old != null
  }

  /** What stands behind the words waits until the old ones are gone: where, and how visible. */
  fun behind(paint: TextPaint, room: Float): Pair<Float, Float> {
    val age = (SystemClock.uptimeMillis() - since).toFloat()
    val before = old
    if (before == null || age >= IN) return paint.measureText(cut(text, paint, room)) to 1f
    if (age < OUT) return paint.measureText(cut(before, paint, room)) to (1 - age / 100f).coerceAtLeast(0f)
    return paint.measureText(cut(text, paint, room)) to ((age - OUT) / (IN - OUT)).coerceIn(0f, 1f)
  }

  fun cut(words: String, paint: TextPaint, room: Float) =
    TextUtils.ellipsize(words, paint, room, TextUtils.TruncateAt.END).toString()

  private companion object {
    const val OUT = 200f
    const val IN = 340f
  }
}

/** A tick that is written, not shown. */
class TickMark {
  private val path = Path()
  private val measure = PathMeasure()

  fun draw(canvas: Canvas, box: RectF, paint: Paint, amount: Float) {
    if (amount <= 0f) return
    tick(path, box)
    if (amount < 1f) {
      measure.setPath(path, false)
      val length = measure.length
      paint.pathEffect = DashPathEffect(floatArrayOf(length * amount, length), 0f)
    }
    canvas.drawPath(path, paint)
    paint.pathEffect = null
  }
}
