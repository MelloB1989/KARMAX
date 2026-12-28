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
      moon = map.map("moon")["picture"] as? String,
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
    fun several(name: String) = (map[name] as? List<*>)?.map { color(it as? String ?: "") }
      ?.ifEmpty { null } ?: listOf(of(name))
    val stages = moon.maps("stages").map { stage ->
      fun of(name: String) = color(stage[name] as? String ?: "")
      MoonStage(stage.number("at", 0f), of("shine"), of("limb"), of("halo"))
    }
    return Colors(
      of("background"), of("surface"), of("raised"), of("glass"), of("text"), of("muted"), of("line"),
      of("accent"), of("onAccent"), of("live"), several("mine"), of("onMine"), of("waiting"), of("broken"), of("done"),
      of("added"), of("onAdded"), several("aurora"),
      MoonColors(moon("night"), moon("light"), moon("relief"), moon.number("veil", 0f).coerceIn(0f, 1f), stages)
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
    draft = map["draft"] as? String,
    attach = map.maps("attach").map { AttachOption(it["id"] as? String ?: "", it["label"] as? String ?: "") },
    files = map.maps("files").map {
      FieldFile(
        ChatFile(
          it["id"] as? String ?: "", it["name"] as? String ?: "", (it["size"] as? Number)?.toDouble(),
          it["type"] as? String, (it["uri"] as? String)?.ifEmpty { null }
        ),
        when (it["state"]) {
          "uploading" -> Upload.UPLOADING
          "ready" -> Upload.READY
          "failed" -> Upload.FAILED
          else -> Upload.WAITING
        },
        it.number("progress", 0f),
        it["note"] as? String
      )
    },
    choices = map.maps("choices").map { choice ->
      Choice(
        choice["id"] as? String ?: "",
        choice["label"] as? String ?: "",
        choice["value"] as? String,
        choice.maps("options").map {
          ChoiceOption(it["id"] as? String ?: "", it["label"] as? String ?: "", it["note"] as? String)
        }
      )
    }
  )

  fun starters(list: List<Map<String, String>>) = list.map { Starter(it["text"] ?: "", it["send"]) }

  fun insets(map: Map<String, Double>) =
    Insets(map["top"]?.toFloat() ?: 0f, map["bottom"]?.toFloat() ?: 0f)

  @Suppress("UNCHECKED_CAST")
  private fun Map<String, Any?>.map(name: String) = this[name] as? Map<String, Any?> ?: emptyMap()

  @Suppress("UNCHECKED_CAST")
  private fun Map<String, Any?>.maps(name: String) =
    (this[name] as? List<*>)?.filterIsInstance<Map<*, *>>()?.map { it as Map<String, Any?> } ?: emptyList()

  private fun Map<String, Any?>.number(name: String, usual: Float) = (this[name] as? Number)?.toFloat() ?: usual
}
