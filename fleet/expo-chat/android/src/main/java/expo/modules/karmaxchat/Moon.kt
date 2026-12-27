package expo.modules.karmaxchat

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RadialGradient
import android.graphics.RectF
import android.graphics.Shader
import android.os.Build
import android.os.SystemClock
import android.view.View
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.cos
import kotlin.math.exp
import kotlin.math.roundToInt
import kotlin.math.sin

/** Whether the reader's phone wants movement at all. */
fun motionAllowed(): Boolean = Build.VERSION.SDK_INT < 26 || ValueAnimator.areAnimatorsEnabled()

/**
 * Draws the moon. The angle says where the light stands: 0 a new moon, PI a full one, and
 * on round to a new one. The edge between light and night is soft, as it is on the real one:
 * the same shape eight times, each a little further, so that the sum is a smooth slope.
 */
class MoonPainter(private val colors: MoonColors, private val density: Float) {
  private val fill = Paint(Paint.ANTI_ALIAS_FLAG)
  private val ring = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.STROKE }
  private val shape = Path()
  private val disc = RectF(-1f, -1f, 1f, 1f)
  private val ellipse = RectF()
  private val toned = HashMap<Int, Toned>(3)

  // Everything is drawn in a circle of radius 1 and scaled: one set of shaders for all sizes.
  private val night = RadialGradient(
    -0.3f, -0.16f, 1.35f, colors.shine, colors.night, Shader.TileMode.CLAMP
  )

  private class Toned(val face: Shader, val halo: Shader)

  private fun toned(tone: Int) = toned.getOrPut(tone) {
    val limb = if (tone == 0) colors.limb else tone or (0xFF shl 24)
    val halo = if (tone == 0) colors.halo or (0xFF shl 24) else limb
    Toned(
      RadialGradient(
        0f, 0f, 1f,
        if (tone == 0) {
          intArrayOf(colors.light, colors.light, mix(colors.light, colors.limb, 0.35f), limb)
        } else {
          intArrayOf(colors.light, colors.light, mix(colors.light, colors.limb, 0.45f), limb)
        },
        floatArrayOf(0f, 0.35f, if (tone == 0) 0.8f else 0.88f, 1f),
        Shader.TileMode.CLAMP
      ),
      RadialGradient(
        0f, 0f, HALO,
        intArrayOf(
          halo.faded(0.26f), halo.faded(0.26f), halo.faded(0.10f), halo.faded(0.025f), halo.faded(0f)
        ),
        floatArrayOf(0f, 1f / HALO, 1.2f / HALO, 1.6f / HALO, 1f),
        Shader.TileMode.CLAMP
      )
    )
  }

  /** `pulse` 0..1 is the one ring at the end of an answer; `tone` the colour of the rim, 0 = none. */
  fun draw(
    canvas: Canvas,
    x: Float,
    y: Float,
    radius: Float,
    angle: Float,
    bright: Float = 0f,
    alpha: Float = 1f,
    tone: Int = 0,
    pulse: Float = -1f
  ) {
    val small = radius * 2 < 28 * density
    val tint = toned(if (small) 0 else tone)
    canvas.save()
    canvas.translate(x, y)
    canvas.scale(radius, radius)
    if (bright > 0.01f) {
      fill.shader = tint.halo
      fill.alpha = (255 * bright.coerceAtMost(1f) * alpha).roundToInt()
      canvas.drawCircle(0f, 0f, HALO, fill)
    }
    if (pulse in 0f..1f) {
      ring.color = colors.halo.faded(0.5f * (1 - pulse) * alpha)
      ring.strokeWidth = 1.5f * density / radius
      canvas.drawCircle(0f, 0f, 1f + 0.7f * pulse, ring)
    }
    fill.shader = night
    fill.alpha = (255 * alpha).roundToInt()
    canvas.drawCircle(0f, 0f, 1f, fill)

    val turn = (2 * PI).toFloat()
    val at = ((angle % turn) + turn) % turn
    canvas.save()
    // Past the full moon the light leaves on the other side: the same shapes, mirrored.
    if (at > PI) canvas.scale(-1f, 1f)
    val equator = cos(at)
    val slope = SLOPE * abs(sin(at))
    fill.shader = tint.face
    val steps = if (small) 2 else 8
    for (i in 1..steps) {
      val off = if (small) slope * (i - 1.5f) else slope * (2f * (i - 1) / (steps - 1) - 1f)
      val edge = (equator + off).coerceIn(-1f, 1f)
      if (edge > 0.995f) continue
      lit(edge)
      fill.alpha = (255 * alpha * share(i, steps)).roundToInt()
      canvas.drawPath(shape, fill)
    }
    if (radius * 2 >= 56 * density) {
      lit(equator.coerceIn(-1f, 1f))
      canvas.clipPath(shape)
      if (at > PI) canvas.scale(-1f, 1f)
      for (i in SEAS.indices) {
        val sea = SEAS[i]
        fill.shader = seas[i]
        fill.alpha = (255 * alpha * (1 - equator) / 2).roundToInt()
        canvas.save()
        canvas.translate(sea[0], sea[1])
        canvas.scale(sea[2], sea[3])
        canvas.drawCircle(0f, 0f, 1f, fill)
        canvas.restore()
      }
    }
    canvas.restore()
    if (small && tone != 0) {
      ring.color = tone.faded(alpha)
      ring.strokeWidth = 1.5f * density / radius
      canvas.drawCircle(0f, 0f, 1f + ring.strokeWidth, ring)
    }
    canvas.restore()
  }

  private val seas = SEAS.map {
    RadialGradient(
      0f, 0f, 1f,
      intArrayOf(colors.relief.faded(0.09f), colors.relief.faded(0.07f), colors.relief.faded(0f)),
      floatArrayOf(0f, 0.5f, 1f),
      Shader.TileMode.CLAMP
    )
  }

  /** From pole to pole along the limb and back along the edge of the light, `edge` at the equator. */
  private fun lit(edge: Float) {
    shape.rewind()
    shape.arcTo(disc, -90f, 180f, true)
    val w = abs(edge)
    ellipse.set(-w, -1f, w, 1f)
    shape.arcTo(ellipse, 90f, if (edge > 0) -180f else 180f, false)
    shape.close()
  }

  companion object {
    const val HALO = 2f
    private const val SLOPE = 0.1f

    /** x, y, half width, half height. */
    private val SEAS = arrayOf(
      floatArrayOf(-0.28f, -0.30f, 0.42f, 0.34f),
      floatArrayOf(0.34f, -0.08f, 0.34f, 0.40f),
      floatArrayOf(-0.12f, 0.44f, 0.40f, 0.24f)
    )

    /** How strong the i-th of n shapes is, laid over the ones before, for the sum to be a smoothstep. */
    private fun share(i: Int, n: Int): Float {
      fun sum(k: Int) = (k / n.toFloat()).let { it * it * (3 - 2 * it) }
      return if (i == n) 1f else (sum(i) - sum(i - 1)) / (1 - sum(i - 1))
    }

    /** Where the light stands for a progress of 0..1. */
    fun angle(progress: Float) = (PI * progress.coerceIn(0f, 1f)).toFloat()
  }
}

/** A sphere for whoever is not the moon: the light wanders over it instead of a phase. */
class OrbPainter(colors: MoonColors, density: Float) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val moon = MoonPainter(colors, density)
  private val body = RadialGradient(
    0f, 0f, 1f,
    intArrayOf(colors.light, colors.limb, colors.shine, colors.night),
    floatArrayOf(0f, 0.38f, 0.78f, 1f),
    Shader.TileMode.CLAMP
  )
  private val place = Matrix()

  fun draw(
    canvas: Canvas, x: Float, y: Float, radius: Float,
    angle: Float, bright: Float, alpha: Float, tone: Int, pulse: Float
  ) {
    // The moon's halo and rim, with nothing lit, then the ball on it.
    moon.draw(canvas, x, y, radius, 0f, bright, alpha, tone, pulse)
    val reach = 0.36f * radius
    place.setScale(radius * (1.35f + 0.25f * bright), radius * (1.35f + 0.25f * bright))
    place.postTranslate(x + sin(angle) * reach, y - cos(angle) * reach)
    body.setLocalMatrix(place)
    paint.shader = body
    paint.alpha = (255 * alpha).roundToInt()
    canvas.drawCircle(x, y, radius, paint)
  }
}

data class Presence(
  val state: State,
  val orb: Boolean,
  val progress: Float,
  val label: String?
) {
  enum class State { IDLE, THINKING, WRITING, ASKING, AWAY }
}

/** The life of the figure: where its light is going, and how strong it is at the moment. */
class MoonMotion {
  var angle = 0f
    private set
  var bright = 0f
    private set
  var alpha = 1f
    private set

  /** 0..1, how much of the waiting colour. */
  var rim = 0f
    private set

  /** 0..1 while the ring of a finished answer goes out, else below 0. */
  var pulse = -1f
    private set

  private var state = Presence.State.IDLE
  private var rest = 0f
  private var speed = 0f
  private var clock = 0f
  private var drift = 0f
  private var last = 0L
  private var fresh = true

  /** Nothing hurries: the next frame may come later. */
  var calm = true
    private set

  val still get() = !motionAllowed() || (calm && state != Presence.State.IDLE)

  fun set(presence: Presence) {
    val next = if (presence.state == Presence.State.AWAY) 0f else MoonPainter.angle(presence.progress)
    val was = state
    state = presence.state
    if (fresh) {
      fresh = false
      rest = next
      angle = next
      rim = if (state == Presence.State.ASKING) 1f else 0f
      alpha = if (state == Presence.State.AWAY) FAR else 1f
      return
    }
    if (was == Presence.State.THINKING && state != Presence.State.THINKING) {
      // On in the same direction until the rest is reached, never back.
      rest = next
      while (rest < angle + 0.3f) rest += TURN
    } else if (state != Presence.State.THINKING) {
      rest = angle + nearest(next - angle)
    }
    if (state == Presence.State.IDLE && motionAllowed() &&
      (was == Presence.State.WRITING || was == Presence.State.THINKING)
    ) {
      pulse = 0f
    }
  }

  /** A piece of text arrived. */
  fun kick() {
    bright = (bright + 0.3f).coerceAtMost(1f)
  }

  fun step(now: Long) {
    val asking = if (state == Presence.State.ASKING) 1f else 0f
    val near = if (state == Presence.State.AWAY) FAR else 1f
    if (!motionAllowed()) {
      angle = rest
      speed = 0f
      drift = 0f
      pulse = -1f
      bright = if (state == Presence.State.THINKING || state == Presence.State.WRITING) 0.6f else 0f
      rim = asking
      alpha = near
      calm = true
      last = now
      return
    }
    val dt = if (last == 0L) 0.016f else ((now - last) / 1000f).coerceIn(0f, 0.1f)
    last = now
    clock += dt

    if (state == Presence.State.THINKING) {
      speed += (TURN / 3f - speed) * (1 - exp(-dt * 5f))
      angle += speed * dt
    } else {
      // Critically damped, in small steps so that a late frame does not shoot over.
      var left = dt
      while (left > 0f) {
        val h = left.coerceAtMost(0.008f)
        speed += (STIFF * (rest - angle) - 2 * DAMP * speed) * h
        angle += speed * h
        left -= h
      }
    }
    // 5.2 s towards the full moon, 5.2 s back.
    val sway = if (state == Presence.State.IDLE) 0.04f - 0.09f * cos(clock * PI.toFloat() / 5.2f) else 0f
    drift += (sway - drift) * (1 - exp(-dt * 2f))

    val ground = when (state) {
      Presence.State.THINKING -> 0.35f
      Presence.State.WRITING -> 0.4f
      else -> 0f
    }
    bright += (ground - bright) * (1 - exp(-dt * 2.4f))
    if (pulse >= 0f) {
      pulse += dt / 0.9f
      if (pulse > 1f) pulse = -1f
    }
    rim += (asking - rim) * (1 - exp(-dt * 7f))
    alpha += (near - alpha) * (1 - exp(-dt * 5f))
    calm = state != Presence.State.THINKING && state != Presence.State.WRITING && pulse < 0f &&
      abs(rest - angle) < 0.01f && abs(speed) < 0.02f && bright < 0.02f &&
      abs(rim - asking) < 0.02f && abs(alpha - near) < 0.02f
  }

  /** What is to be drawn: the rest and the slow drift around it. */
  val shown get() = angle + drift

  private fun nearest(delta: Float): Float {
    var d = delta % TURN
    if (d > PI) d -= TURN
    if (d < -PI) d += TURN
    return d
  }

  companion object {
    private const val TURN = (2 * PI).toFloat()
    private const val DAMP = 5f
    private const val STIFF = DAMP * DAMP
    private const val FAR = 0.7f
  }
}

/** The figure alone, as large as its view allows, with room for the halo. */
class FigureView(context: Context) : View(context) {
  private var moon: MoonPainter? = null
  private var orb: OrbPainter? = null
  private var colors: Colors? = null
  private var presence = Presence(Presence.State.IDLE, false, 0f, null)
  var motion = MoonMotion()
  private var radius = 0f

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  fun set(style: Style, presence: Presence, diameter: Float) {
    radius = style.dp(diameter) / 2f
    if (colors != style.colors) {
      colors = style.colors
      moon = MoonPainter(style.colors.moon, style.dp(1f))
      orb = OrbPainter(style.colors.moon, style.dp(1f))
    }
    this.presence = presence
    motion.set(presence)
    requestLayout()
    invalidate()
  }

  override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
    val size = ceil(radius * 2 * MoonPainter.HALO).toInt()
    setMeasuredDimension(size, size)
  }

  override fun onDraw(canvas: Canvas) {
    motion.step(SystemClock.uptimeMillis())
    // Only the full colour or none: a tone is a set of shaders.
    val tone = if (motion.rim > 0.5f) (colors ?: return).waiting else 0
    val x = width / 2f
    val y = height / 2f
    if (presence.orb) {
      orb?.draw(canvas, x, y, radius, motion.shown, motion.bright, motion.alpha, tone, motion.pulse)
    } else {
      moon?.draw(canvas, x, y, radius, motion.shown, motion.bright, motion.alpha, tone, motion.pulse)
    }
    when {
      motion.still -> Unit
      // At rest the light moves less than a pixel in a tenth of a second.
      motion.calm -> postInvalidateDelayed(if (radius > 60) 50 else 100)
      else -> postInvalidateOnAnimation()
    }
  }
}
