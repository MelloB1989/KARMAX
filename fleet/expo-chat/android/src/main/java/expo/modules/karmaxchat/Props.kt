package expo.modules.karmaxchat

/*
 * The plain maps that React sends, as what the chat works with. Numbers arrive as Double.
 */
object Props {
  fun theme(map: Map<String, Any?>): Theme {
    val size = map.map("size")
    val leading = map.map("leading")
    val radius = map.map("radius")
    val space = map.map("space")
    return Theme(
      scheme = map["scheme"] as? String ?: "system",
      light = colors(map.map("light")),
      dark = colors(map.map("dark")),
      fonts = map.map("font").mapNotNull { (name, font) -> (font as? String)?.let { name to it } }.toMap(),
      display = size.number("display", 34f),
      title = size.number("title", 24f),
      heading = size.number("heading", 19f),
      body = size.number("body", 16f),
      fact = size.number("fact", 13f),
      mono = size.number("mono", 14f),
      tight = leading.number("tight", 1.15f),
      leading = leading.number("body", 1.5f),
      bubble = radius.number("bubble", 22f),
      card = radius.number("card", 24f),
      field = radius.number("field", 26f),
      code = radius.number("code", 16f),
      gutter = space.number("gutter", 20f),
      itemGap = space.number("item", 24f),
      blockGap = space.number("block", 14f)
    )
  }

  private fun colors(map: Map<String, Any?>): Colors {
    fun of(name: String) = color(map[name] as? String ?: "")
    val moon = map.map("moon")
    fun moon(name: String) = color(moon[name] as? String ?: "")
    return Colors(
      of("background"), of("surface"), of("raised"), of("glass"), of("text"), of("muted"), of("line"),
      of("accent"), of("onAccent"), of("mine"), of("onMine"), of("waiting"), of("broken"), of("done"),
      of("added"), of("onAdded"),
      MoonColors(moon("night"), moon("shine"), moon("light"), moon("limb"), moon("relief"), moon("halo"))
    )
  }

  fun presence(map: Map<String, Any?>) = Presence(
    when (map["state"]) {
      "thinking" -> Presence.State.THINKING
      "writing" -> Presence.State.WRITING
      "asking" -> Presence.State.ASKING
      "away" -> Presence.State.AWAY
      else -> Presence.State.IDLE
    },
    map["figure"] == "orb",
    map.number("progress", 0f),
    map["label"] as? String
  )

  fun composer(map: Map<String, Any?>) = Composer(
    placeholder = map["placeholder"] as? String ?: "",
    enabled = map["enabled"] as? Boolean ?: true,
    canStop = map["canStop"] as? Boolean ?: false,
    canAttach = map["canAttach"] as? Boolean ?: false,
    note = (map["note"] as? String)?.ifEmpty { null },
    max = (map["max"] as? Number)?.toInt(),
    draft = map["draft"] as? String
  )

  fun starters(list: List<Map<String, String>>) = list.map { Starter(it["text"] ?: "", it["send"]) }

  fun insets(map: Map<String, Double>) =
    Insets(map["top"]?.toFloat() ?: 0f, map["bottom"]?.toFloat() ?: 0f)

  @Suppress("UNCHECKED_CAST")
  private fun Map<String, Any?>.map(name: String) = this[name] as? Map<String, Any?> ?: emptyMap()

  private fun Map<String, Any?>.number(name: String, usual: Float) = (this[name] as? Number)?.toFloat() ?: usual
}
