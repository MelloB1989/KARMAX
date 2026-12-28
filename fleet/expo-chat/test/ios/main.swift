import Foundation
var failures = 0
func check(_ ok: Bool, _ what: String) { if !ok { failures += 1; print("FAIL", what) } }
// One letter is a row. A: writes, a: is written, o: another one; N: a new answer that writes, n: another new one;
// m: a message of one's own, M: a new one.
func rows(_ s: String) -> [Waiting] {
  s.map { Waiting(writes: "AN".contains($0), isNew: "nNM".contains($0), isMine: "mM".contains($0)) }
}
for (line, want) in [
  ("", 0), ("onn", 3), ("oAn", 2), ("oAnn", 2), ("oan", 3), ("Aon", 2), ("Ano", 3), ("AnM", 3), ("AMn", 2), ("ANn", 1),
  ("aNn", 2), ("nN", 2), ("A", 1), ("nNnn", 2),
] {
  let count = Waiting.standing(rows(line))
  check(count == want, "\(line): \(count) stand, not \(want)")
}
// A row that comes in above one's own message, below words that still come out, ends the writing.
for (line, want) in [
  ("Anm", true), ("AnM", true), ("Aonm", true), ("Anmn", true), ("ANm", true), ("Am", false), ("AM", false), ("Nm", false),
  ("Aom", false), ("Amn", false), ("An", false), ("anm", false), ("nAm", false), ("anNm", false), ("", false),
] {
  check(Waiting.pushes(rows(line)) == want, "\(line): the writing \(want ? "ends" : "goes on")")
}

func text(_ s: String) -> Block { .text([Span(text: s)]) }

// steady stream, irregular lumps
let words = (0..<4000).map { ["moon", "light", "a", "tide,", "harbour", "slowly"][$0 % 6] }
var blocks: [Block] = []
var r = Reveal()
var i = 0, para = "", last = "", regress = 0, maxLag = 0, steps = 0
let t0 = Date()
while !r.finished && steps < 200_000 {
  steps += 1
  if steps % 7 == 0, i < words.count {
    for _ in 0..<min(9, words.count - i) { para += (para.isEmpty ? "" : " ") + words[i]; i += 1 }
    let from = blocks.count
    var tail = [text(para)]
    if para.count > 500 { blocks.append(text(para)); para = ""; }
    if i >= words.count, para.isEmpty == false { tail = [text(para)] }
    r.patch(from: from, blocks: tail, done: i >= words.count)
  }
  r.advance(1.0 / 60)
  let v = r.visible.plain
  if steps % 50 == 0 {
    if !v.hasPrefix(last) { regress += 1 }
    last = v
    maxLag = max(maxLag, r.blocks.plain.count - v.count)
  }
}
check(r.finished, "stream finishes"); check(regress == 0, "never takes back \(regress)")
check(r.visible.plain.split(whereSeparator: \.isWhitespace).count == 4000, "all words")
print("steps", steps, "max lag chars", maxLag, "ms/step", Date().timeIntervalSince(t0) * 1000 / Double(steps))

// each kind walks from nothing to whole
let kinds: [Block] = [
  .heading(level: 1, spans: [Span(text: "Two words")]), text("x"), text(""), .rule,
  .list([ListItem(spans: [Span(text: "one two")], depth: 0, marker: "•"), ListItem(spans: [], depth: 0, marker: "•"), ListItem(spans: [Span(text: "three")], depth: 1, marker: "•")]),
  .code(language: "ts", text: "let a = 1\n\nlet b"), .quote([text("a b"), text("c")]),
  .table(align: [], head: [[Span(text: "h")]], rows: [[[Span(text: "1")]], [[Span(text: "2")]]]),
  .text([Span(text: "see "), Span(text: "T", chip: .init(title: "Ticket", progress: 0.4)), Span(text: " now 日本")]),
]
var q = Reveal(blocks: kinds, done: true)
var n = 0
while !q.finished && n < 5000 { q.advance(1.0 / 60); n += 1 }
check(q.finished && q.visible == kinds, "kinds finish \(q.index) \(q.shown)")
for b in kinds { var at = 0, k = 0; while let e = b.wordEnd(after: at) { if e <= at { check(false, "stuck \(b)"); break }; at = e; k += 1; _ = b.prefix(at) }; if !b.isAtomic { check(at == b.length, "end \(b) \(at) \(b.length)") } }
// half a word is held
var h = Reveal(); h.patch(from: 0, blocks: [text("on Tues")], done: false)
for _ in 0..<6 { h.advance(1.0 / 60) }
check(h.visible.plain == "on", "holds: \(h.visible.plain)")
// text becomes a list
h.patch(from: 0, blocks: [.list([ListItem(spans: [Span(text: "on Tuesday")], depth: 0, marker: "•")])], done: true)
for _ in 0..<60 { h.advance(1.0 / 60) }
check(h.finished, "kind change")

let j = Reader.parse(#"{"kind":"answer","id":"a","done":true,"blocks":[{"type":"list","ordered":true,"items":[{"spans":[{"text":"x"}],"depth":0,"marker":"1."},{"spans":[{"text":"y"}],"depth":1,"marker":"•"}]}]}"#) as! JSON
if case .answer(let b, let d, _)? = Reader.item(j)?.content { check(d, "done"); check(b.plain == "1. x\n  • y", b.plain) } else { check(false, "answer") }
check(Reader.item(["kind": "new", "id": "b"]) == nil, "unknown left out")
// Whose words they are is said, and never guessed from the name above them.
func theirs(_ more: JSON) -> Bool? {
  let said: JSON = ["kind": "mine", "id": "m", "text": "Hello", "state": "waiting"]
  guard case .mine(_, _, _, _, let theirs)? = Reader.item(said.merging(more) { $1 })?.content else { return nil }
  return theirs
}
check(theirs(["theirs": true, "author": "Ravi"]) == true, "another person's words")
check(theirs(["theirs": true]) == true, "another person's words without a name above")
check(theirs(["author": "Ravi"]) == false, "a name alone moves nothing")
check(theirs([:]) == false, "one's own words")
check(Reader.item(["kind": "mine", "id": "m", "theirs": true]) != Reader.item(["kind": "mine", "id": "m"]), "another side is another item")
let ch = Choice.read([["id": "m", "label": "Model", "value": "a", "options": [["id": "a", "label": "First"]]], ["id": "e", "label": "Effort", "value": "h", "options": [["id": "h", "label": "high", "note": "n"]]], ["id": "x", "label": "X", "options": []]] as [Any])
check(Choice.summary(ch) == "First, high" && ch.count == 2, "choices"); check(Choice.read(nil).isEmpty, "no choices")
do { let f = Fold(lines: 10)
  check(f.head("one", units: 99) == ("one", true), "short is whole"); check(f.head("", units: 9).whole, "empty")
  let rows = Array(repeating: "x", count: 5000).joined(separator: "\n"), h = f.head(rows, units: 9999)
  check(!h.whole && h.text.split(separator: "\n").count == 15, "fifteen lines")
  let fam = String(repeating: "👩‍👩‍👧‍👦", count: 40)
  for u in 1..<200 { let h = f.head(fam, units: u); check(!h.whole && h.text.allSatisfy { $0 == "👩‍👩‍👧‍👦" } && h.text.utf8.count <= u, "letters \(u)") }
  check(f.head("a\r\nb", units: 2).text == "a", "crlf"); check(!f.cuts(13) && f.cuts(14) && !Fold(lines: 0).cuts(99), "cuts")
  let big = String(repeating: "a line of a log with some words in it\n", count: 6000); let t = Date(); for _ in 0..<1000 { _ = f.head(big, units: 1300) }
  print("head of 220 kB, µs:", Date().timeIntervalSince(t) * 1000) }
do {
  func files(_ s: String) -> [ChatFile] { s.map { ChatFile(id: "x", name: "a", size: 1, type: $0 == "p" ? "image/png" : "text/plain", uri: nil) } }
  for line in (try! String(contentsOfFile: CommandLine.arguments[1], encoding: .utf8)).split(separator: "\n") {
    let p = line.split(separator: "|", omittingEmptySubsequences: false).map(String.init)
    let b = FilesBox(files(p[0]), room: Double(p[1])!, card: 56)
    let mine = ([b.width, b.height] + b.frames.flatMap { [$0.x, $0.y, $0.width, $0.height] })
    let theirs = p[2].split(separator: ",").map { Double($0)! }
    check(mine.count == theirs.count && zip(mine, theirs).allSatisfy { abs($0 - $1) < 0.01 }, "files \(line) \(mine)")
  }
  let w: JSON = ["bytes": "{n} bytes", "kilobytes": "{n} KB", "megabytes": "{n} MB"]
  let said = [0, 999, 1000, 999_499, 999_500, 1_440_000, 9_960_000, 50_000_000].map { Reader.size($0, w) }
  check(said == ["0 bytes", "999 bytes", "1 KB", "999 KB", "1 MB", "1.4 MB", "10 MB", "50 MB"], "sizes \(said)")
  check(Reader.size(nil, w) == "", "no size")
}
// A picture for the moon: its light on the night, 86 % of it gone in the shadow, the terminator as without one.
do {
  let look = MoonLook(
    night: .init(r: 0, g: 0, b: 0.2), shine: .init(r: 0, g: 0, b: 0.7), light: .init(r: 1, g: 1, b: 1),
    limb: .init(r: 0, g: 1, b: 1), relief: .init(r: 0, g: 0, b: 0), veil: 0.5)
  func near(_ a: Double, _ b: Double) -> Bool { abs(a - b) < 0.005 }
  // The left half gives back all the light, the right one 60 % of it.
  let map = MoonMap(side: 64, light: (0..<64 * 64).map { $0 % 64 < 32 ? 255 : 153 })
  func at(_ x: Double, _ y: Double, _ phase: Double) -> (Double, Double, Double, Double) {
    MoonMath.colour(x: x, y: y, phase: phase, pixel: 0.02, soft: false, look: look, map: map)
  }
  check(near(look.ground.b, 0.3) && near(look.sun.r, 0.275) && near(look.sun.g, 0.5), "ground and sunlight")
  check(near(at(-0.5, 0, 1).0, 0.275) && near(at(0.5, 0, 1).0, 0.6 * 0.275), "full: the light of the picture")
  check(near(at(-0.5, 0, 0).0, 0.14 * 0.275) && near(at(0.5, 0, 0).0, 0.14 * 0.6 * 0.275), "new: the earth's light")
  check(near(at(-0.5, 0, 0.5).0, 0.14 * 0.275) && near(at(0.5, 0, 0.5).0, 0.6 * 0.275), "half: lit from the right")
  check(near(at(-0.0001, 0.3, 0.5).0, 0.57 * 0.8 * 0.275), "half: the middle of the terminator")
  check(at(0.8, 0.8, 1).3 == 0, "nothing outside of the disc")
  let without = MoonMath.pixels(size: 48, phase: 0.62, soft: true, look: look)
  let with = MoonMath.pixels(size: 48, phase: 0.62, soft: true, look: look, map: map)
  let same = stride(from: 3, to: without.count, by: 4).allSatisfy { without[$0] == with[$0] }
  check(same && without != with, "the same disc, another surface")
}
// The button that leads to the end stands above the buttons of a card, not on them.
do {
  func top(_ buttons: [ClosedRange<Double>]) -> Double { Clear.top(500, height: 40, gap: 14, buttons: buttons) }
  check(top([]) == 500 && top([100...150]) == 500 && top([540...590]) == 500, "nothing in its place")
  check(top([510...560]) == 456, "above the buttons")
  check(top([480...501]) == 426, "also when they only touch it")
  check(top([430...480, 510...560]) == 376, "and above those of the card before, when there is no room between")
  check(top([510...560, 300...350]) == 456, "the order does not matter, nor one further up")
}

// Another width: the same words are at the top of the window again.
do {
  let (narrow, wide) = ([0.0, 200, 1000], [0.0, 150, 550])
  let reads = Held(line: 600, tops: narrow, height: 1400)
  check(reads.part == 1 && reads.line(tops: wide, height: 750) == 350, "half of the second part")
  check(reads.line(tops: narrow, height: 1400) == 600, "and back")
  check(Held(line: 1000, tops: narrow, height: 1400).line(tops: wide, height: 750) == 550, "where a part begins")
  check(Held(line: 1400, tops: narrow, height: 1400).line(tops: wide, height: 750) == 750, "the end")
  check(Held(line: -30, tops: narrow, height: 1400).line(tops: wide, height: 750) == -30, "a row that begins lower down")
  check(Held(line: 40, tops: [0], height: 80).line(tops: [0], height: 60) == 30, "a row of one part")
  check(Held(line: 0, tops: [0], height: 0).line(tops: [0], height: 0) == 0, "a row without a height")
}
print(failures == 0 ? "ok" : "\(failures) failures")
exit(failures == 0 ? 0 : 1)
