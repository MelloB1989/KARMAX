package expo.modules.karmaxchat

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RadialGradient
import android.graphics.RectF
import android.graphics.Shader
import android.graphics.SweepGradient
import android.os.Build
import android.os.SystemClock
import android.view.View
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.acos
import kotlin.math.ceil
import kotlin.math.cos
import kotlin.math.exp
import kotlin.math.roundToInt
import kotlin.math.sqrt
import kotlin.math.sin

/** Whether the reader's phone wants movement at all. */
fun motionAllowed(): Boolean = Build.VERSION.SDK_INT < 26 || ValueAnimator.areAnimatorsEnabled()

/**
 * Draws the moon. The angle says where the light stands: 0 a new moon, PI a full one, and
 * on round to a new one. The edge between light and night is soft, as it is on the real one:
 * the same shape eight times, each a little further, so that the sum is a smooth slope.
 */
class MoonPainter(
  private val colors: MoonColors,
  private val density: Float,
  /** Where the app's picture of the surface is: drawn as soon as it has been read. */
  private val picture: String? = null
) {
  private val fill = Paint(Paint.ANTI_ALIAS_FLAG)
  private val ring = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.STROKE }
  private val shape = Path()
  private val disc = RectF(-1f, -1f, 1f, 1f)
  private val ellipse = RectF()
  private val toned = HashMap<Long, Toned>()
  private val light = Paint(Paint.ANTI_ALIAS_FLAG or Paint.FILTER_BITMAP_FLAG)
  private var drawn = false
  private var since = 0L

  /** The picture is coming in over the computed moon: another frame is needed. */
  var fading = false
    private set

  /** How much of the picture is seen. One that comes late fades in; a still moon is drawn once. */
  private fun shareOf(there: Boolean, alive: Boolean): Float {
    if (!there) drawn = true
    val share = when {
      !there -> 0f
      !alive || !drawn -> 1f
      else -> {
        val now = SystemClock.uptimeMillis()
        if (since == 0L) since = now
        ((now - since) / 300f).coerceAtMost(1f)
      }
    }
    if (alive) fading = there && share < 1f
    return share
  }

  // Everything is drawn in a circle of radius 1 and scaled: one set of shaders for all sizes.
  private class Toned(
    val night: Shader, val face: Shader, val halo: Shader, val glow: Int,
    /** Under a picture: the glow from inside the disc on, the night, the sunlight. */
    val behind: Shader, val ground: Int, val sun: Int
  )

  private fun toned(tone: Int, progress: Float) = toned.getOrPut(
    (tone.toLong() shl 8) or (progress.coerceIn(0f, 1f) * 100).roundToInt().toLong()
  ) {
    if (toned.size > 40) toned.clear()
    val stage = colors.at(progress)
    val limb = if (tone == 0) stage.limb else tone or (0xFF shl 24)
    val halo = if (tone == 0) stage.halo or (0xFF shl 24) else limb
    Toned(
      RadialGradient(-0.3f, -0.15f, 1.35f, stage.shine, colors.night, Shader.TileMode.CLAMP),
      RadialGradient(
        0f, 0f, 1f,
        if (tone == 0) {
          intArrayOf(colors.light, colors.light, mix(colors.light, stage.limb, 0.35f), limb)
        } else {
          intArrayOf(colors.light, colors.light, mix(colors.light, stage.limb, 0.55f), limb)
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
      ),
      halo,
      RadialGradient(
        0f, 0f, HALO,
        intArrayOf(
          halo.faded(0.26f), halo.faded(0.26f), halo.faded(0.10f), halo.faded(0.025f), halo.faded(0f)
        ),
        floatArrayOf(0f, 0.84f / HALO, 1.2f / HALO, 1.6f / HALO, 1f),
        Shader.TileMode.CLAMP
      ),
      mix(colors.night, stage.shine, 0.2f),
      mix(mix(colors.light, stage.limb, 0.45f), colors.relief, colors.veil)
    )
  }

  /** `pulse` 0..1 is the one ring at the end of an answer; `tone` the colour of the rim, 0 = none. */
  fun draw(
    canvas: Canvas,
    x: Float,
    y: Float,
    radius: Float,
    angle: Float,
    /** Says the colours; the phase is `angle`, which also turns. */
    progress: Float,
    bright: Float = 0f,
    alpha: Float = 1f,
    tone: Int = 0,
    pulse: Float = -1f,
    /** `tone` is said by a ring with two gaps: a sign and not only a colour. */
    broken: Boolean = false,
    alive: Boolean = false
  ) {
    val small = !alive && radius * 2 < 28 * density
    val large = radius * 2 >= 56 * density
    val tint = toned(if (!alive) 0 else tone, progress)
    val surface = MoonSurface.at(picture)
    val share = shareOf(surface != null, alive)
    canvas.save()
    canvas.translate(x, y)
    canvas.scale(radius, radius)
    if (bright > 0.01f) {
      val glow = 255 * bright.coerceAtMost(1f) * alpha
      canvas.save()
      canvas.scale(0.92f + 0.12f * bright, 0.92f + 0.12f * bright)
      if (share < 1f) {
        fill.shader = tint.halo
        fill.alpha = (glow * (1 - share)).roundToInt()
        canvas.drawCircle(0f, 0f, HALO, fill)
      }
      if (share > 0f) {
        fill.shader = tint.behind
        fill.alpha = (glow * share).roundToInt()
        canvas.drawCircle(0f, 0f, HALO, fill)
      }
      canvas.restore()
    }
    if (pulse in 0f..1f) {
      // Fast at first, then slower and slower.
      val out = 1 - (1 - pulse) * (1 - pulse) * (1 - pulse)
      ring.color = tint.glow.faded(0.5f * (1 - out) * alpha)
      ring.strokeWidth = density / radius
      canvas.drawCircle(0f, 0f, 1f + 0.7f * out, ring)
    }
    val turn = (2 * PI).toFloat()
    val at = ((angle % turn) + turn) % turn
    if (share < 1f) computed(canvas, tint, at, alpha, small, large)
    if (surface != null) {
      val seen = share * alpha
      if (seen < 1f) canvas.saveLayerAlpha(-1.1f, -1.1f, 1.1f, 1.1f, (255 * seen).roundToInt()) else canvas.save()
      pictured(canvas, surface, tint, at, round = !alive && radius * 2 <= 28 * density)
      if (alive && tone != 0) {
        ring.color = tone or (0xFF shl 24)
        ring.strokeWidth = 1.5f * density / radius
        canvas.drawCircle(0f, 0f, 1f - ring.strokeWidth / 2, ring)
      }
      canvas.restore()
    }
    if (broken && tone != 0) {
      ring.color = tone.faded(alpha)
      ring.strokeWidth = 1.5f * density / radius
      val r = 1f + ring.strokeWidth * 1.3f
      canvas.drawArc(-r, -r, r, r, -20f, 130f, false, ring)
      canvas.drawArc(-r, -r, r, r, 160f, 130f, false, ring)
    } else if (!alive && tone != 0) {
      ring.color = tone.faded(alpha)
      ring.strokeWidth = 1.5f * density / radius
      canvas.drawCircle(0f, 0f, 1f + ring.strokeWidth, ring)
    }
    canvas.restore()
  }

  /**
   * The app's picture, lit: its light on the ground of the night, and the shadow over it in
   * that same colour. The night takes 86 % of the light, the rest is the earth's.
   */
  private fun pictured(canvas: Canvas, surface: MoonSurface, tint: Toned, at: Float, round: Boolean) {
    fill.shader = null
    fill.color = tint.ground or (0xFF shl 24)
    canvas.drawCircle(0f, 0f, 1f, fill)
    light.color = tint.sun or (0xFF shl 24)
    canvas.drawBitmap(surface.light, null, disc, light)
    val equator = cos(at)
    // The thinnest line of shadow is none: a full moon is full.
    if ((1 + equator) / 2 < 0.004f) return
    if (round) {
      light.color = tint.ground or (0xFF shl 24)
      canvas.drawBitmap(night((1 - equator) / 2), null, disc, light)
      return
    }
    // While it waxes the shadow lies on the left.
    if (at <= PI) canvas.scale(-1f, 1f)
    val slope = SLOPE * (10 * (1 - abs(equator))).coerceAtMost(1f)
    for (i in 1..STEPS) {
      lit((slope * (2f * (i - 1) / (STEPS - 1) - 1f) - equator).coerceIn(-1f, 1f))
      fill.alpha = (255 * (1 - (1 - shade(i)) / (1 - shade(i - 1)))).roundToInt()
      canvas.drawPath(shape, fill)
    }
  }

  private val nights = HashMap<Int, Bitmap>()

  /** The shadow of a small still moon: a ball's, where the light falls off softly on the day's side. */
  private fun night(phase: Float): Bitmap = nights.getOrPut((phase * 50).roundToInt()) {
    val side = 84
    val away = 1 - 2 * phase
    val across = sqrt((1 - away * away).coerceAtLeast(0f))
    val wide = 0.3f * (0.25f + 2 * phase).coerceAtMost(1f) + 0.48f * (phase - 0.5f).coerceAtLeast(0f)
    val points = IntArray(side * side) { i ->
      val x = (i % side + 0.5f) * 2 / side - 1
      val y = (i / side + 0.5f) * 2 / side - 1
      val r = sqrt(x * x + y * y)
      val fall = x * across - sqrt((1 - r * r).coerceAtLeast(0f)) * away
      val t = if (phase < 0.004f) 0f else ((fall + 0.02f) / (wide + 0.02f)).coerceIn(0f, 1f)
      val cover = ((1 - r) * side / 2 + 0.5f).coerceIn(0f, 1f)
      (255 * 0.86f * (1 - t * t * (3 - 2 * t)) * cover).roundToInt() shl 24
    }
    Bitmap.createBitmap(points, side, side, Bitmap.Config.ARGB_8888).extractAlpha()
  }

  private fun computed(canvas: Canvas, tint: Toned, at: Float, alpha: Float, small: Boolean, large: Boolean) {
    fill.shader = tint.night
    fill.alpha = (255 * alpha).roundToInt()
    canvas.drawCircle(0f, 0f, 1f, fill)
    canvas.save()
    // Past the full moon the light leaves on the other side: the same shapes, mirrored.
    if (at > PI) canvas.scale(-1f, 1f)
    val equator = cos(at)
    // It shrinks near new and full, so that a new moon is dark and a full one has no edge.
    val slope = SLOPE * (10 * (1 - abs(equator))).coerceAtMost(1f)
    fill.shader = tint.face
    val steps = if (small) 2 else if (large) 20 else 8
    for (i in 1..steps) {
      val off = if (small) slope * (i - 1.5f) else slope * (2f * (i - 1) / (steps - 1) - 1f)
      val edge = (equator + off).coerceIn(-1f, 1f)
      if (edge > 0.995f) continue
      lit(edge)
      fill.alpha = (255 * alpha * share(i, steps)).roundToInt()
      canvas.drawPath(shape, fill)
    }
    if (large) {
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
  }

  private val seas = SEAS.map {
    RadialGradient(
      0f, 0f, 1f,
      intArrayOf(colors.relief.faded(0.09f), colors.relief.faded(0.055f), colors.relief.faded(0f)),
      floatArrayOf(0f, 0.55f, 1f),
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
    private const val STEPS = 8

    /** How much of a picture's light is gone under the first n of the shadow's shapes. */
    private fun shade(n: Int) = (n / STEPS.toFloat()).let { 0.86f * it * it * (3 - 2 * it) }

    /** x, y, half width, half height. */
    private val SEAS = arrayOf(
      floatArrayOf(-0.34f, -0.30f, 0.52f, 0.44f),
      floatArrayOf(0.28f, -0.12f, 0.42f, 0.50f),
      floatArrayOf(-0.10f, 0.46f, 0.50f, 0.26f)
    )

    /** How strong the i-th of n shapes is, laid over the ones before, for the sum to be a smoothstep. */
    private fun share(i: Int, n: Int): Float {
      fun sum(k: Int) = (k / n.toFloat()).let { it * it * (3 - 2 * it) }
      return if (i == n) 1f else (sum(i) - sum(i - 1)) / (1 - sum(i - 1))
    }

    /** Where the light stands when this much of the disc is lit. */
    fun angle(progress: Float) = acos(1 - 2 * progress.coerceIn(0f, 1f))
  }
}

/** A sphere for whoever is not the moon: the light wanders over it instead of a phase. */
class OrbPainter(private val colors: MoonColors, density: Float) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG)
  private val moon = MoonPainter(colors, density)
  private var progress = -1f
  private var body: Shader? = null
  private val place = Matrix()

  fun draw(
    canvas: Canvas, x: Float, y: Float, radius: Float,
    angle: Float, progress: Float, bright: Float, alpha: Float, tone: Int, pulse: Float
  ) {
    // The moon's halo and rim, with nothing lit, then the ball on it.
    moon.draw(canvas, x, y, radius, 0f, progress, bright, alpha, tone, pulse, alive = true)
    if (body == null || this.progress != progress) {
      this.progress = progress
      val stage = colors.at(progress)
      body = RadialGradient(
        0f, 0f, 1f,
        intArrayOf(colors.light, stage.limb, stage.shine, colors.night),
        floatArrayOf(0f, 0.38f, 0.78f, 1f),
        Shader.TileMode.CLAMP
      )
    }
    val reach = 0.36f * radius
    place.setScale(radius * (1.35f + 0.25f * bright), radius * (1.35f + 0.25f * bright))
    place.postTranslate(x + sin(angle) * reach, y - cos(angle) * reach)
    body?.setLocalMatrix(place)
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

  /** 0..1, how much of the waiting colour. */
  var rim = 0f
    private set

  /** 0..1 while the ring of a finished answer goes out, else below 0. */
  var pulse = -1f
    private set

  private var state = Presence.State.IDLE
  private var home = 0f
  private var rest = 0f
  private var speed = 0f
  private var flash = 0f
  private var clock = 0f
  private var last = 0L
  private var fresh = true

  /** Nothing hurries: the next frame may come later. */
  var calm = true
    private set

  val still get() = !motionAllowed() || (calm && state != Presence.State.IDLE)

  fun set(presence: Presence) {
    val was = state
    val before = home
    state = presence.state
    home = MoonPainter.angle(
      if (state == Presence.State.AWAY) 0f else if (presence.orb) 1f else presence.progress
    )
    if (fresh) {
      fresh = false
      angle = home
      rest = home
      bright = glow()
      rim = if (state == Presence.State.ASKING) 1f else 0f
      return
    }
    if (was == state && before == home) return
    clock = 0f
    val goal = if (state == Presence.State.WRITING) MoonPainter.angle(WRITING) else home
    // It only ever goes on, never back.
    rest = goal + TURN * ceil((angle - goal - 0.2f) / TURN)
    if (state == Presence.State.IDLE && motionAllowed() &&
      (was == Presence.State.WRITING || was == Presence.State.THINKING)
    ) {
      flash = 1f
      pulse = 0f
    }
  }

  /** A word appeared. */
  fun kick() {
    if (state == Presence.State.WRITING) flash = (flash + 0.5f).coerceAtMost(1f)
  }

  private fun glow() = when (state) {
    Presence.State.IDLE -> 0.42f
    Presence.State.THINKING -> 0.6f
    Presence.State.WRITING -> 0.62f
    Presence.State.ASKING -> 0.5f
    Presence.State.AWAY -> 0f
  }

  fun step(now: Long) {
    val asking = if (state == Presence.State.ASKING) 1f else 0f
    val ground = glow()
    if (!motionAllowed()) {
      angle = when (state) {
        Presence.State.THINKING -> MoonPainter.angle(0.5f)
        Presence.State.WRITING -> MoonPainter.angle(0.8f)
        else -> home
      }
      speed = 0f
      pulse = -1f
      bright = ground
      rim = asking
      calm = true
      last = now
      return
    }
    val dt = if (last == 0L) 0.016f else ((now - last) / 1000f).coerceIn(0f, 0.12f)
    last = now
    clock += dt

    if (state == Presence.State.THINKING) {
      speed += (TURN / 3f - speed) * (dt * 5f).coerceAtMost(1f)
      angle += speed * dt
    } else {
      // In small steps, so that a late frame does not shoot over.
      var left = dt
      while (left > 0f) {
        val h = left.coerceAtMost(0.016f)
        speed += ((rest + drift() - angle) * 22f - speed * 9.4f) * h
        angle += speed * h
        left -= h
      }
    }
    flash *= exp(-dt * 3.2f)
    val glow = if (state == Presence.State.AWAY) 0f else ground + (1 - ground) * flash
    bright += (glow - bright) * (dt * 9f).coerceAtMost(1f)
    if (pulse >= 0f) {
      pulse += dt / 0.9f
      if (pulse > 1f) pulse = -1f
    }
    rim += (asking - rim) * (1 - exp(-dt * 7f))
    calm = state != Presence.State.THINKING && state != Presence.State.WRITING && pulse < 0f &&
      abs(rest + drift() - angle) < 0.05f && abs(speed) < 0.1f && abs(bright - ground) < 0.02f &&
      abs(rim - asking) < 0.02f
  }

  /** 5.2 s towards the full moon, 5.2 s back. */
  private fun drift() =
    if (state == Presence.State.IDLE) 0.04f + 0.09f * sin(clock * PI.toFloat() / 5.2f) else 0f

  companion object {
    private const val TURN = (2 * PI).toFloat()
    private const val WRITING = 0.72f
  }
}

/** The figure alone, as large as its view allows, with room for the halo. */
class FigureView(context: Context) : View(context) {
  private var moon: MoonPainter? = null
  private var orb: OrbPainter? = null
  private var colors: Colors? = null
  private var picture: String? = null
  private var presence = Presence(Presence.State.IDLE, false, 0f, null)
  var motion = MoonMotion()
  private var radius = 0f

  init {
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
  }

  private var turned = 0L
  private var sweep: Shader? = null
  private val track = Paint(Paint.ANTI_ALIAS_FLAG).apply {
    style = Paint.Style.STROKE
    strokeCap = Paint.Cap.ROUND
  }

  /** Once around it: something new has begun. */
  fun orbit() {
    if (!motionAllowed()) return
    turned = SystemClock.uptimeMillis()
    invalidate()
  }

  private fun orbit(canvas: Canvas, x: Float, y: Float) {
    if (turned == 0L) return
    val t = (SystemClock.uptimeMillis() - turned) / 500f
    val colors = colors
    if (t >= 1f || colors == null) {
      turned = 0L
      return
    }
    val shader = sweep ?: SweepGradient(
      0f, 0f,
      intArrayOf(colors.aurora.first().faded(0f)) + colors.aurora.toIntArray() + colors.aurora.last().faded(0f),
      floatArrayOf(0f, 0.3f, 0.6f, 0.92f, 1f)
    ).also { sweep = it }
    val dp = resources.displayMetrics.density
    track.shader = shader
    track.strokeWidth = 2 * dp
    track.alpha = (255 * sin(PI * t).toFloat().coerceIn(0f, 1f)).roundToInt()
    canvas.save()
    canvas.translate(x, y)
    canvas.rotate(-90f + 370f * Spring.getInterpolation(t))
    canvas.drawCircle(0f, 0f, radius + 5 * dp, track)
    canvas.restore()
    postInvalidateOnAnimation()
  }

  fun set(style: Style, presence: Presence, diameter: Float) {
    radius = style.dp(diameter) / 2f
    if (colors != style.colors || picture != style.theme.moon) {
      colors = style.colors
      picture = style.theme.moon
      sweep = null
      moon = MoonPainter(style.colors.moon, style.dp(1f), style.theme.moon)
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
      orb?.draw(canvas, x, y, radius, motion.angle, presence.progress, motion.bright, 1f, tone, motion.pulse)
    } else {
      moon?.draw(canvas, x, y, radius, motion.angle, presence.progress, motion.bright, 1f, tone, motion.pulse, alive = true)
    }
    orbit(canvas, x, y)
    when {
      !presence.orb && moon?.fading == true -> postInvalidateOnAnimation()
      motion.still -> Unit
      // At rest the light moves less than a pixel in a tenth of a second.
      motion.calm -> postInvalidateDelayed(if (radius > 60) 50 else 100)
      else -> postInvalidateOnAnimation()
    }
  }
}
