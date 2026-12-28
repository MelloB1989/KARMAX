import Foundation

/// What floats over the page keeps clear of the buttons in it: it stands above them, not on them.
enum Clear {
  /// The top of a thing that has its place at `top`. `buttons`: from where to where some stand.
  static func top(_ top: Double, height: Double, gap: Double, buttons: [ClosedRange<Double>]) -> Double {
    buttons.sorted { $0.upperBound > $1.upperBound }.reduce(top) { now, at in
      now < at.upperBound && now + height > at.lowerBound ? at.lowerBound - gap - height : now
    }
  }
}
