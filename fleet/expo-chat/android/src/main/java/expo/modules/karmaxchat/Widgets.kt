package expo.modules.karmaxchat

import android.content.res.ColorStateList
import android.graphics.drawable.Drawable
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable

fun rounded(color: Int, radius: Float): GradientDrawable = GradientDrawable().apply {
  setColor(color)
  cornerRadius = radius
}

/** A ground that answers to the finger, in the colour of the text on it. */
fun ripple(style: Style, color: Int, radius: Float, ink: Int = style.colors.text): Drawable = RippleDrawable(
  ColorStateList.valueOf(ink.faded(0.10f)),
  if (color == 0) null else rounded(color, radius),
  rounded(-1, radius)
)
