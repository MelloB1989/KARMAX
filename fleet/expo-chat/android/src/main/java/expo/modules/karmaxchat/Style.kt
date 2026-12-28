package expo.modules.karmaxchat

import android.content.Context
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.os.Build
import android.text.TextPaint
import android.util.TypedValue
import kotlin.math.roundToInt

data class MoonStage(val at: Float, val shine: Int, val limb: Int, val halo: Int)

data class MoonColors(
  val night: Int,
  val light: Int,
  val relief: Int,
  /** Under a picture only: how much of `relief` lies over the light. */
  val veil: Float,
  val stages: List<MoonStage>
) {
  /** What stands between two stages is mixed; outside the nearest one holds. */
  fun at(progress: Float): MoonStage {
    val after = stages.indexOfFirst { it.at >= progress }
    if (after < 0) return stages.lastOrNull() ?: MoonStage(0f, night, light, light)
    if (after == 0) return stages[0]
    val a = stages[after - 1]
    val b = stages[after]
    val t = if (b.at > a.at) (progress - a.at) / (b.at - a.at) else 1f
    return MoonStage(progress, mix(a.shine, b.shine, t), mix(a.limb, b.limb, t), mix(a.halo, b.halo, t))
  }
}

data class Colors(
  val background: Int,
  val surface: Int,
  val raised: Int,
  val glass: Int,
  val text: Int,
  val muted: Int,
  val line: Int,
  val accent: Int,
  val onAccent: Int,
  val live: Int,
  /** From the upper left to the lower right. */
  val mine: List<Int>,
  val onMine: Int,
  val waiting: Int,
  val broken: Int,
  val done: Int,
  val added: Int,
  val onAdded: Int,
  val aurora: List<Int>,
  val moon: MoonColors
) {
  fun of(tone: Tone) = when (tone) {
    Tone.PLAIN -> muted
    Tone.WAITING -> waiting
    Tone.BROKEN -> broken
  }
}

/** The theme as it came: plain values, points and font names. */
data class Theme(
  val scheme: String,
  val light: Colors,
  val dark: Colors,
  /** Where the picture of the moon's surface is, if the app gave one. */
  val moon: String?,
  val fonts: Map<String, String>,
  val display: Float,
  val title: Float,
  val heading: Float,
  val body: Float,
  val fact: Float,
  val mono: Float,
  val tight: Float,
  val leading: Float,
  val bubble: Float,
  val card: Float,
  val field: Float,
  val code: Float,
  val gutter: Float,
  val itemGap: Float,
  val blockGap: Float
)

enum class Weight { REGULAR, MEDIUM, SEMIBOLD, ITALIC, DISPLAY, MONO }

/** One way to set text: a paint and the height of its lines. */
class TextStyle(val paint: TextPaint, val lineHeight: Int)

/**
 * The theme for this phone, now: pixels, the reader's text size, light or dark. Made anew
 * when one of these changes; whoever keeps a layout compares the instance.
 */
class Style(
  context: Context,
  val theme: Theme,
  font: (name: String) -> Typeface?
) {
  private val metrics = context.resources.displayMetrics
  val dark = when (theme.scheme) {
    "dark" -> true
    "light" -> false
    else ->
      context.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK ==
        Configuration.UI_MODE_NIGHT_YES
  }
  val colors = if (dark) theme.dark else theme.light

  /** How much larger than usual the reader wants body text. */
  val scale = sp(theme.body) / dp(theme.body)

  val gutter = px(theme.gutter)
  val itemGap = px(theme.itemGap)
  val blockGap = px(theme.blockGap)
  val hairline = px(1f).coerceAtLeast(1)
  val target = px(48f)

  private val faces = Weight.entries.associateWith { face(it, font) }

  val body = text(Weight.REGULAR, theme.body, theme.leading, colors.text)
  val medium = text(Weight.MEDIUM, theme.body, theme.leading, colors.text)
  val mine = text(Weight.REGULAR, theme.body, SHORT, colors.onMine)
  val field = text(Weight.REGULAR, theme.body, SHORT, colors.text)
  val card = text(Weight.REGULAR, theme.body, 1.45f, colors.text)
  val quiet = text(Weight.REGULAR, theme.body, theme.leading, colors.muted)
  val fact = text(Weight.REGULAR, theme.fact, FACT, colors.muted, figures = true)
  val factMedium = text(Weight.MEDIUM, theme.fact, FACT, colors.muted, figures = true)
  val mono = text(Weight.MONO, theme.mono, 1.55f, colors.text)
  val monoFact = text(Weight.MONO, theme.mono, FACT, colors.muted)
  val greeting = text(Weight.DISPLAY, theme.display, theme.tight, colors.text, tracking = -0.04f)
  val headings = listOf(
    text(Weight.SEMIBOLD, theme.title, 1.3f, colors.text, tracking = -0.02f),
    text(Weight.SEMIBOLD, theme.heading, 1.3f, colors.text, tracking = -0.012f),
    text(Weight.SEMIBOLD, theme.body, 1.35f, colors.text, tracking = -0.012f)
  )

  /** Size of inline code beside body text. */
  val monoRatio = theme.mono / theme.body

  fun typeface(weight: Weight): Typeface = faces.getValue(weight)

  /** Whether italic has to be made by leaning the upright font. */
  val leaning = theme.fonts["italic"] == null && theme.fonts["regular"] != null

  fun dp(value: Float) = value * metrics.density
  fun px(value: Float) = dp(value).roundToInt()

  /** Goes through the system: from Android 14 on large sizes grow less than small ones. */
  fun sp(value: Float) = TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_SP, value, metrics)

  fun text(
    weight: Weight,
    size: Float,
    leading: Float,
    color: Int,
    tracking: Float = 0f,
    figures: Boolean = false
  ): TextStyle {
    val paint = TextPaint(Paint.ANTI_ALIAS_FLAG or Paint.SUBPIXEL_TEXT_FLAG)
    paint.typeface = faces.getValue(weight)
    paint.textSize = sp(size)
    paint.color = color
    paint.letterSpacing = tracking
    if (figures) paint.fontFeatureSettings = "tnum"
    return TextStyle(paint, (paint.textSize * leading).roundToInt())
  }

  private fun face(weight: Weight, font: (String) -> Typeface?): Typeface {
    val name = theme.fonts[weight.name.lowercase()]
    if (name != null) font(name)?.let { return it }
    return when (weight) {
      Weight.REGULAR -> Typeface.DEFAULT
      Weight.MEDIUM -> system(500)
      Weight.SEMIBOLD -> system(600)
      Weight.DISPLAY -> system(500)
      Weight.ITALIC ->
        theme.fonts["regular"]?.let(font) ?: Typeface.create(Typeface.DEFAULT, Typeface.ITALIC)
      Weight.MONO -> Typeface.MONOSPACE
    }
  }

  private fun system(weight: Int): Typeface =
    if (Build.VERSION.SDK_INT >= 28) {
      Typeface.create(Typeface.DEFAULT, weight, false)
    } else if (weight >= 600) {
      Typeface.DEFAULT_BOLD
    } else {
      Typeface.create("sans-serif-medium", Typeface.NORMAL)
    }

  companion object {
    private const val FACT = 1.4f
    private const val SHORT = 1.4f
  }
}

/** The ground of what the reader wrote: one gradient, stretched over whatever box it gets. */
class MineGround(colors: Colors) {
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG or Paint.DITHER_FLAG)
  private val shader = android.graphics.LinearGradient(
    0f, 0f, 1f, 1f, colors.mine.first(), colors.mine.last(), android.graphics.Shader.TileMode.CLAMP
  )
  private val place = android.graphics.Matrix()

  fun draw(canvas: android.graphics.Canvas, box: android.graphics.RectF, radius: Float, alpha: Float = 1f) {
    place.setScale(box.width(), box.height())
    place.postTranslate(box.left, box.top)
    shader.setLocalMatrix(place)
    paint.shader = shader
    paint.alpha = (255 * alpha).roundToInt()
    canvas.drawRoundRect(box, radius, radius, paint)
  }
}

/** `#RRGGBB` or `#RRGGBBAA`: Android would read the second as alpha first. */
fun color(text: String): Int {
  val hex = text.removePrefix("#")
  val value = hex.toLongOrNull(16) ?: return Color.MAGENTA
  return when (hex.length) {
    6 -> (0xFF000000L or value).toInt()
    8 -> ((value shr 8) or ((value and 0xFF) shl 24)).toInt()
    else -> Color.MAGENTA
  }
}

fun Int.faded(alpha: Float): Int =
  (this and 0xFFFFFF) or ((Color.alpha(this) * alpha.coerceIn(0f, 1f)).roundToInt() shl 24)

fun mix(from: Int, to: Int, t: Float): Int {
  val k = t.coerceIn(0f, 1f)
  fun part(a: Int, b: Int) = (a + (b - a) * k).roundToInt()
  return Color.argb(
    part(Color.alpha(from), Color.alpha(to)),
    part(Color.red(from), Color.red(to)),
    part(Color.green(from), Color.green(to)),
    part(Color.blue(from), Color.blue(to))
  )
}

fun lerp(a: Float, b: Float, t: Float) = a + (b - a) * t
