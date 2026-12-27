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
  /// The last value is how strong the halo may get.
  var halo: SIMD4<Float>
  /// The colour of the rim; the last value is how much of it there is.
  var rim: SIMD4<Float>
  /// phase, time, glow, detail
  var state: SIMD4<Float>
  /// figure (0 moon, 1 orb), half the side in radii, one pixel in radii, sweep
  var shape: SIMD4<Float>
}

/// The pipeline all moons share. The shader is compiled from its text when it is
/// first needed: a library file inside a static pod would have to be found again
/// in the app's bundle, and that goes wrong in every second build setup.
@MainActor
enum MoonShader {
  static let device = MTLCreateSystemDefaultDevice()
  static let queue = device?.makeCommandQueue()
  private static var pipeline: MTLRenderPipelineState?
  private static var waiting: [(MTLRenderPipelineState?) -> Void] = []
  private static var started = false

  static func whenReady(_ use: @escaping (MTLRenderPipelineState?) -> Void) {
    if let pipeline { return use(pipeline) }
    guard let device else { return use(nil) }
    waiting.append(use)
    guard !started else { return }
    started = true
    device.makeLibrary(source: source, options: nil) { library, _ in
      let made: MTLRenderPipelineState? = library.flatMap { library in
        let description = MTLRenderPipelineDescriptor()
        description.vertexFunction = library.makeFunction(name: "moon_corner")
        description.fragmentFunction = library.makeFunction(name: "moon_point")
        description.colorAttachments[0].pixelFormat = .bgra8Unorm
        return try? device.makeRenderPipelineState(descriptor: description)
      }
      DispatchQueue.main.async {
        pipeline = made
        started = made != nil
        let all = waiting
        waiting = []
        all.forEach { $0(made) }
      }
    }
  }

  private static let source = """
  #include <metal_stdlib>
  using namespace metal;

  struct Frame { float4 night, shine, light, limb, relief, halo, rim, state, shape; };
  struct Corner { float4 position [[position]]; float2 at; };

  vertex Corner moon_corner(uint i [[vertex_id]], constant Frame &f [[buffer(0)]]) {
    float2 p = float2(i == 1 ? 3.0 : -1.0, i == 2 ? 3.0 : -1.0);
    Corner c;
    c.position = float4(p, 0, 1);
    c.at = p * f.shape.y;
    return c;
  }

  static float hash(float3 p) {
    p = fract(p * float3(0.1031, 0.1030, 0.0973) + 0.137);
    p += dot(p, p.yzx + 33.33);
    return fract((p.x + p.y) * p.z);
  }

  static float noise(float3 p) {
    float3 i = floor(p), f = p - i;
    f = f * f * (3 - 2 * f);
    float a = mix(hash(i), hash(i + float3(1, 0, 0)), f.x);
    float b = mix(hash(i + float3(0, 1, 0)), hash(i + float3(1, 1, 0)), f.x);
    float c = mix(hash(i + float3(0, 0, 1)), hash(i + float3(1, 0, 1)), f.x);
    float d = mix(hash(i + float3(0, 1, 1)), hash(i + float3(1, 1, 1)), f.x);
    return mix(mix(a, b, f.y), mix(c, d, f.y), f.z);
  }

  static float ground(float3 p) {
    float3 w = p;
    w.x += 0.55 * (noise(p * 2.6 + float3(9.2, 1.3, 4.7)) - 0.5);
    w.y += 0.55 * (noise(p * 2.6 + float3(2.9, 7.1, 6.3)) - 0.5);
    float seas = noise(w * 1.7 + float3(3.1, 1.7, 5.2)) * 0.60 + noise(w * 4.3 + float3(8.3, 2.8, 0.4)) * 0.40;
    float grain = noise(p * 11) * 0.6 + noise(p * 23) * 0.4;
    return clamp(0.82 * smoothstep(0.42, 0.68, seas) + 0.30 * (grain - 0.5), 0.0, 1.0);
  }

  fragment float4 moon_point(Corner in [[stage_in]], constant Frame &f [[buffer(0)]]) {
    float2 q = in.at;
    float phase = f.state.x, time = f.state.y, glow = f.state.z, detail = f.state.w;
    float edge = f.shape.z * 1.4;
    float r = length(q);

    // Light in the air around it: only what the lit side gives off.
    float away = max(r - 1, 0.0);
    float reach = max(f.shape.y - 1, 0.001);
    float air = exp(-away * 5.5) * smoothstep(reach, reach * 0.35, away);
    float side = 0.55 + 0.45 * clamp(q.x * sin((1 - phase) * M_PI_F) + phase, 0.0, 1.0);
    float halo = air * side * (0.05 + 0.40 * glow) * (0.25 + 0.75 * phase);
    float4 out = float4(f.halo.rgb, 1) * halo * f.halo.a;

    // The rim says that it waits or that something broke; the light stays as it is.
    float band = 1 - smoothstep(edge * 0.8 + 0.035, edge * 1.6 + 0.045, abs(r - 1.13));
    out = mix(out, float4(f.rim.rgb, 1), band * f.rim.a);

    float cover = 1 - smoothstep(1 - edge, 1 + edge * 0.2, r);
    if (cover <= 0) return out;
    float z = sqrt(max(1 - r * r, 0.0));
    float3 p = float3(q, z);
    float4 ball;
    if (f.shape.x < 0.5) {
      float turn = (1 - phase) * M_PI_F + f.shape.w;
      float tilt = 0.349 + 0.05 * sin(time * 0.23);
      float3 sun = float3(sin(turn) * cos(tilt), sin(turn) * sin(tilt), cos(turn));
      float facing = dot(p, sun);
      float soft = 0.10 + 0.10 * detail;
      float lit = smoothstep(-soft * 0.35, soft * 1.9, facing) * (0.80 + 0.20 * max(facing, 0.0));
      // The ground turns by a few degrees and back: it is a ball, not a disc.
      float sway = 0.10 * sin(time * 0.31);
      float3 g = float3(p.x * cos(sway) + p.z * sin(sway), p.y, p.z * cos(sway) - p.x * sin(sway));
      float sea = ground(g) * detail;
      float edgeward = pow(1 - z, 1.6);
      float3 day = mix(mix(f.light.rgb, f.relief.rgb, sea), f.limb.rgb, edgeward * 0.8);
      day = mix(day, f.light.rgb, 0.35 * glow);
      float3 dim = mix(f.night.rgb, f.shine.rgb, clamp(0.25 + 0.75 * edgeward - 0.2 * sea + 0.5 * glow, 0.0, 1.0));
      ball = float4(mix(dim, day, lit), 1);
    } else {
      float3 w = p * 1.3 + float3(0.10, 0.17, 0.07) * time;
      float cloud = noise(w + 1.6 * noise(w * 1.4 + 4.0));
      float veil = smoothstep(0.25, 0.75, cloud);
      float limb = pow(1 - z, 2.2);
      float body = mix(0.22 + 0.25 * phase, 0.95, veil * (0.55 + 0.45 * glow));
      ball = float4(mix(f.night.rgb, f.light.rgb, clamp(body * (0.55 + 0.45 * z) + limb * 0.5, 0.0, 1.0)), 1);
    }
    return mix(out, ball, cover);
  }
  """
}
