import MetalKit
import UIKit

/// The one glow: behind the large moon of an empty chat. A still picture, drawn
/// once for each size and theme.
@MainActor
final class AuroraView: UIView {
  private let metal = CAMetalLayer()
  private var pipeline: MTLRenderPipelineState?
  private var colours: [MoonLook.Tint] = []
  private var drawn = CGSize.zero

  override init(frame: CGRect) {
    super.init(frame: frame)
    isUserInteractionEnabled = false
    isAccessibilityElement = false
    metal.isOpaque = false
    metal.pixelFormat = .bgra8Unorm
    metal.framebufferOnly = true
    metal.device = MoonShader.device
    layer.addSublayer(metal)
    MoonShader.whenReady { [weak self] made in
      self?.pipeline = made?.aurora
      self?.setNeedsLayout()
    }
  }

  required init?(coder: NSCoder) { nil }

  func apply(_ style: Style) {
    guard colours != style.aurora else { return }
    colours = style.aurora
    drawn = .zero
    setNeedsLayout()
  }

  override func didMoveToWindow() {
    super.didMoveToWindow()
    drawn = .zero
    setNeedsLayout()
  }

  override func layoutSubviews() {
    super.layoutSubviews()
    CATransaction.begin()
    CATransaction.setDisableActions(true)
    metal.frame = bounds
    metal.contentsScale = UIScreen.main.scale
    CATransaction.commit()
    draw()
  }

  private func draw() {
    let scale = metal.contentsScale
    let size = CGSize(width: (bounds.width * scale).rounded(), height: (bounds.height * scale).rounded())
    guard colours.count >= 3, let pipeline, window != nil, size.width >= 1, size.height >= 1, size != drawn,
      UIApplication.shared.applicationState != .background
    else { return }
    metal.drawableSize = size
    guard let drawable = metal.nextDrawable(), let buffer = MoonShader.queue?.makeCommandBuffer() else { return }
    let pass = MTLRenderPassDescriptor()
    pass.colorAttachments[0].texture = drawable.texture
    pass.colorAttachments[0].loadAction = .clear
    pass.colorAttachments[0].clearColor = MTLClearColor(red: 0, green: 0, blue: 0, alpha: 0)
    pass.colorAttachments[0].storeAction = .store
    guard let encoder = buffer.makeRenderCommandEncoder(descriptor: pass) else { return }
    // Where all three meet they are 22 % together, and never more.
    func four(_ t: MoonLook.Tint) -> SIMD4<Float> { SIMD4(Float(t.r), Float(t.g), Float(t.b), 0.145) }
    var frame = AuroraFrame(first: four(colours[0]), second: four(colours[1]), third: four(colours[2]))
    encoder.setRenderPipelineState(pipeline)
    encoder.setVertexBytes(&frame, length: MemoryLayout<AuroraFrame>.stride, index: 0)
    encoder.setFragmentBytes(&frame, length: MemoryLayout<AuroraFrame>.stride, index: 0)
    encoder.drawPrimitives(type: .triangle, vertexStart: 0, vertexCount: 3)
    encoder.endEncoding()
    buffer.present(drawable)
    buffer.commit()
    drawn = size
  }
}
