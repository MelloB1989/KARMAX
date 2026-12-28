import Metal
import QuartzCore

/// What the living moon is told for one frame. The order of the fields is the
/// order in the shader.
struct MoonFrame {
  var night: SIMD4<Float>
  var shine: SIMD4<Float>
  var light: SIMD4<Float>
  var limb: SIMD4<Float>
  var relief: SIMD4<Float>
  var halo: SIMD4<Float>
  /// The colour of the tone; the last value is how much of it there is.
  var tone: SIMD4<Float>
  /// phase, side of the light (1 right, -1 left), brightness, relief (0 or 1)
  var state: SIMD4<Float>
  /// figure (0 moon, 1 orb), half the side in radii, one pixel in radii, time
  var shape: SIMD4<Float>
  /// The ring: its radius, its opacity. Then half the width of the terminator under a picture, as a phase.
  var ring: SIMD4<Float>
  /// The picture: how much of it is seen (0 the computed moon, 1 the picture), how much
  /// of `relief` lies over the light, one point in radii, how many texels one pixel takes
  var surface: SIMD4<Float>
}

/// What the glow behind the large moon is told: its colours, the last value of
/// each being its strength. The vertex function reads `shape` as in MoonFrame.
struct AuroraFrame {
  var first: SIMD4<Float>
  var second: SIMD4<Float>
  var third: SIMD4<Float>
  var unused = (SIMD4<Float>.zero, SIMD4<Float>.zero, SIMD4<Float>.zero, SIMD4<Float>.zero, SIMD4<Float>.zero)
  var shape = SIMD4<Float>(0, 1, 0, 0)
  var end = (SIMD4<Float>.zero, SIMD4<Float>.zero)
}

/// The pipelines all moons share. The shader is compiled from its text when it is
/// first needed: a library file inside a static pod would have to be found again
/// in the app's bundle, and that goes wrong in every second build setup.
@MainActor
enum MoonShader {
  struct Pipelines {
    var moon: MTLRenderPipelineState
    var aurora: MTLRenderPipelineState?
  }

  static let device = MTLCreateSystemDefaultDevice()
  static let queue = device?.makeCommandQueue()
  /// For a moon without a picture: the shader always names a texture.
  static let blank = device?.makeTexture(
    descriptor: .texture2DDescriptor(pixelFormat: .r8Unorm, width: 1, height: 1, mipmapped: false))
  private static var pipelines: Pipelines?
  private static var waiting: [(Pipelines?) -> Void] = []
  private static var started = false
  private static var told = false

  static func whenReady(_ use: @escaping (Pipelines?) -> Void) {
    if let pipelines { return use(pipelines) }
    // Without a queue nothing would ever be drawn over the still moon.
    guard let device, queue != nil else {
      tell("there is no Metal here")
      return use(nil)
    }
    waiting.append(use)
    guard !started else { return }
    started = true
    device.makeLibrary(source: source, options: nil) { library, problem in
      func make(_ point: String) -> MTLRenderPipelineState? {
        guard let library else { return nil }
        let description = MTLRenderPipelineDescriptor()
        description.vertexFunction = library.makeFunction(name: "moon_corner")
        description.fragmentFunction = library.makeFunction(name: point)
        description.colorAttachments[0].pixelFormat = .bgra8Unorm
        return try? device.makeRenderPipelineState(descriptor: description)
      }
      let made = make("moon_point").map { Pipelines(moon: $0, aurora: make("aurora_point")) }
      DispatchQueue.main.async {
        pipelines = made
        started = made != nil
        if made == nil { tell(problem?.localizedDescription ?? "no pipeline") }
        let all = waiting
        waiting = []
        all.forEach { $0(made) }
      }
    }
  }

  /// Once: every moon asks.
  private static func tell(_ why: String) {
    guard !told else { return }
    told = true
    NSLog("[KarmaxChat] the moon stands still, its shader cannot be used: %@", why)
  }

  private static let source = """
  #include <metal_stdlib>
  using namespace metal;

  struct Frame { float4 night, shine, light, limb, relief, halo, tone, state, shape, ring, surface; };
  struct Corner { float4 position [[position]]; float2 at; };

  vertex Corner moon_corner(uint i [[vertex_id]], constant Frame &f [[buffer(0)]]) {
    float2 p = float2(i == 1 ? 3.0 : -1.0, i == 2 ? 3.0 : -1.0);
    Corner c;
    c.position = float4(p, 0, 1);
    c.at = float2(p.x, -p.y) * f.shape.y;
    return c;
  }

  static float moon_hash(float3 p) {
    p = fract(p * float3(0.1031, 0.1030, 0.0973) + 0.137);
    p += dot(p, p.yzx + 33.33);
    return fract((p.x + p.y) * p.z);
  }

  static float moon_noise(float3 p) {
    float3 i = floor(p), f = p - i;
    f = f * f * (3 - 2 * f);
    float a = mix(moon_hash(i), moon_hash(i + float3(1, 0, 0)), f.x);
    float b = mix(moon_hash(i + float3(0, 1, 0)), moon_hash(i + float3(1, 1, 0)), f.x);
    float c = mix(moon_hash(i + float3(0, 0, 1)), moon_hash(i + float3(1, 0, 1)), f.x);
    float d = mix(moon_hash(i + float3(0, 1, 1)), moon_hash(i + float3(1, 1, 1)), f.x);
    return mix(mix(a, b, f.y), mix(c, d, f.y), f.z);
  }

  static float spot(float2 q, float2 middle, float2 radii) {
    float d = length((q - middle) / radii);
    return d < 0.55 ? mix(0.09, 0.055, d / 0.55) : mix(0.055, 0.0, min((d - 0.55) / 0.45, 1.0));
  }

  static float glow_at(float r) {
    if (r < 1.2) return mix(0.26, 0.10, max(r - 1.0, 0.0) / 0.2);
    if (r < 1.6) return mix(0.10, 0.025, (r - 1.2) / 0.4);
    return mix(0.025, 0.0, min((r - 1.6) / 0.4, 1.0));
  }

  // Under a picture the glow falls off from inside the disc on.
  static float glow_behind(float r) {
    return r < 1.2 ? mix(0.26, 0.10, max(r - 0.84, 0.0) / 0.36) : glow_at(r);
  }

  fragment float4 moon_point(Corner in [[stage_in]], constant Frame &f [[buffer(0)]],
                             texture2d<float> picture [[texture(0)]]) {
    float2 q = in.at;
    float phase = f.state.x, bright = f.state.z, pixel = f.shape.z;
    float r = length(q);
    float3 air = mix(f.halo.rgb, f.tone.rgb, f.tone.a);

    float share = f.surface.x, away = r / (0.92 + 0.12 * bright);
    float4 out = float4(air, 1) * mix(glow_at(away), glow_behind(away), share) * bright;
    float line = clamp(1.0 - abs(r - f.ring.x) / pixel, 0.0, 1.0) * f.ring.y;
    out = mix(out, float4(air, 1), line);

    float cover = clamp((1 - r) / pixel + 0.5, 0.0, 1.0);
    if (cover <= 0) return out;

    float deep = min(length(q - float2(-0.3, -0.15)) / 1.35, 1.0);
    float3 night = mix(f.shine.rgb, f.night.rgb, deep);
    float rim = r < 0.8 ? 0.35 * max(r - 0.35, 0.0) / 0.45 : 0.35 + 0.65 * min((r - 0.8) / 0.2, 1.0);
    float3 day = mix(f.light.rgb, f.limb.rgb, rim);
    day = mix(day, f.tone.rgb, smoothstep(0.88, 1.0, r) * f.tone.a);

    float3 ball;
    if (f.shape.x < 0.5) {
      float half_ = sqrt(max(1 - q.y * q.y, 0.0001));
      float reached = (1 - clamp(q.x * f.state.y / half_, -1.0, 1.0)) / 2;
      float shift = max(0.05 * min(1.0, min(phase, 1 - phase) * 20), pixel * 0.25 / half_);
      float lit = 1 - smoothstep(phase - shift, phase + shift, reached);
      lit = phase < 0.004 ? 0.0 : phase > 0.996 ? 1.0 : lit;
      ball = mix(night, day, lit);
      if (f.state.w > 0.5) {
        ball = mix(ball, f.relief.rgb, spot(q, float2(-0.34, -0.30), float2(0.52, 0.44)));
        ball = mix(ball, f.relief.rgb, spot(q, float2(0.28, -0.12), float2(0.42, 0.50)));
        ball = mix(ball, f.relief.rgb, spot(q, float2(-0.10, 0.46), float2(0.50, 0.26)));
      }
      if (share > 0) {
        // The picture says how much light comes from each point. The night takes 86 % of
        // it: the rest is the earth's.
        constexpr sampler smooth_(filter::linear, mip_filter::linear, address::clamp_to_edge);
        float given = picture.sample(smooth_, (q + 1) / 2, level(max(log2(f.surface.w), 0.0))).r;
        float3 ground = mix(f.night.rgb, f.shine.rgb, 0.2);
        float3 sun = mix(mix(f.light.rgb, f.limb.rgb, 0.45), f.relief.rgb, f.surface.y);
        float wide = max(min(f.ring.z, min(phase, 1 - phase)), pixel * 0.25 / half_);
        float day_ = 1 - smoothstep(phase - wide, phase + wide, reached);
        day_ = phase < 0.004 ? 0.0 : phase > 0.996 ? 1.0 : day_;
        float3 seen = mix(ground, sun, given * (1 - 0.86 * (1 - day_)));
        // A tone is a line of 1.5 pt inside the edge.
        float point = f.surface.z;
        float edge = clamp((0.75 * point - abs(r - 1 + 0.75 * point)) / pixel + 0.5, 0.0, 1.0);
        ball = mix(ball, mix(seen, f.tone.rgb, edge * f.tone.a), share);
      }
    } else {
      float z = sqrt(max(1 - r * r, 0.0));
      float3 w = float3(q, z) * 1.3 + float3(0.10, 0.17, 0.07) * f.shape.w;
      float veil = smoothstep(0.25, 0.75, moon_noise(w + 1.6 * moon_noise(w * 1.4 + 4.0)));
      ball = mix(mix(f.limb.rgb, night, 0.35), day, veil * (0.6 + 0.4 * bright));
    }
    // A trace of grain keeps the wide gradients from showing steps.
    ball += (moon_hash(float3(in.position.xy, 1.0)) - 0.5) / 255.0;
    return mix(out, float4(ball, 1), cover);
  }

  static float veil_at(float2 q, float2 middle, float2 radii) {
    float2 d = (q - middle) / radii;
    float t = max(1 - dot(d, d), 0.0);
    return t * t;
  }

  static float4 over(float4 below, float3 colour, float a) { return below * (1 - a) + float4(colour, 1) * a; }

  // In parts of the area, from the upper left. The last value of each colour is
  // its strength.
  fragment float4 aurora_point(Corner in [[stage_in]], constant Frame &f [[buffer(0)]]) {
    float2 q = (in.at + 1) / 2;
    float4 out = float4(0);
    out = over(out, f.light.rgb, veil_at(q, float2(0.80, 0.54), float2(0.46, 0.36)) * f.light.a);
    out = over(out, f.shine.rgb, veil_at(q, float2(0.56, 0.34), float2(0.56, 0.32)) * f.shine.a);
    out = over(out, f.night.rgb, veil_at(q, float2(0.24, 0.46), float2(0.52, 0.38)) * f.night.a);
    if (out.a < 0.002) return float4(0);
    // Such a faint light has few steps: grain hides where one ends.
    return clamp(out + (moon_hash(float3(in.position.xy, 2.0)) - 0.5) / 255.0, 0.0, 1.0);
  }
  """
}
